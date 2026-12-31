package ptz

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeCam is an HTTP ONVIF endpoint that records request bodies.
type fakeCam struct {
	mu     sync.Mutex
	bodies map[string]string // SOAP action -> last body
	srv    *httptest.Server
	fail   string // action to answer with a fault
}

const statusResp = `<?xml version="1.0" encoding="UTF-8"?>
<env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope" xmlns:tt="http://www.onvif.org/ver10/schema" xmlns:tptz="http://www.onvif.org/ver20/ptz/wsdl">
<env:Body><tptz:GetStatusResponse><tptz:PTZStatus>
<tt:Position><tt:PanTilt x="-0.779000" y="0.904000" space="http://www.onvif.org/ver10/tptz/PanTiltSpaces/PositionGenericSpace"/>
<tt:Zoom x="0.000000" space="http://www.onvif.org/ver10/tptz/ZoomSpaces/PositionGenericSpace"/></tt:Position>
<tt:MoveStatus><tt:PanTilt>IDLE</tt:PanTilt><tt:Zoom>IDLE</tt:Zoom></tt:MoveStatus>
<tt:UtcTime>2026-12-30T20:00:00Z</tt:UtcTime></tptz:PTZStatus></tptz:GetStatusResponse></env:Body></env:Envelope>`

func newFakeCam(t *testing.T) *fakeCam {
	fc := &fakeCam{bodies: map[string]string{}}
	fc.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ct := r.Header.Get("Content-Type")
		i := strings.Index(ct, `action="`)
		action := ""
		if i >= 0 {
			action = strings.TrimSuffix(ct[i+len(`action="`):], `"`)
			action = action[strings.LastIndex(action, "/")+1:]
		}
		b, _ := io.ReadAll(r.Body)
		fc.mu.Lock()
		fc.bodies[action] = string(b)
		fail := fc.fail == action
		fc.mu.Unlock()
		w.Header().Set("Content-Type", "application/soap+xml")
		if fail {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `<env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope"><env:Body><env:Fault><env:Code><env:Value>env:Sender</env:Value><env:Subcode><env:Value>ter:InvalidArgVal</env:Value></env:Subcode></env:Code><env:Reason><env:Text xml:lang="en">Position out of bounds</env:Text></env:Reason></env:Fault></env:Body></env:Envelope>`)
			return
		}
		switch action {
		case "GetCapabilities":
			io.WriteString(w, `<env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope" xmlns:tds="http://www.onvif.org/ver10/device/wsdl" xmlns:tt="http://www.onvif.org/ver10/schema"><env:Body><tds:GetCapabilitiesResponse><tds:Capabilities>
<tt:Media><tt:XAddr>http://10.0.0.99/onvif/media_service</tt:XAddr></tt:Media>
<tt:PTZ><tt:XAddr>http://10.0.0.99/onvif/ptz_service</tt:XAddr></tt:PTZ>
</tds:Capabilities></tds:GetCapabilitiesResponse></env:Body></env:Envelope>`)
		case "GetProfiles":
			io.WriteString(w, `<env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope" xmlns:trt="http://www.onvif.org/ver10/media/wsdl"><env:Body><trt:GetProfilesResponse><trt:Profiles token="MediaProfile00000" fixed="true"/><trt:Profiles token="MediaProfile00001"/></trt:GetProfilesResponse></env:Body></env:Envelope>`)
		case "GetStatus":
			io.WriteString(w, statusResp)
		case "GetPresets":
			io.WriteString(w, `<env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope" xmlns:tptz="http://www.onvif.org/ver20/ptz/wsdl" xmlns:tt="http://www.onvif.org/ver10/schema"><env:Body><tptz:GetPresetsResponse>
<tptz:Preset token="1"><tt:Name>door</tt:Name><tt:PTZPosition><tt:PanTilt x="0.25" y="0.9"/></tt:PTZPosition></tptz:Preset>
<tptz:Preset token="2"><tt:Name>desk</tt:Name><tt:PTZPosition><tt:PanTilt x="-0.8" y="0.85"/></tt:PTZPosition></tptz:Preset>
</tptz:GetPresetsResponse></env:Body></env:Envelope>`)
		default:
			io.WriteString(w, `<env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope"><env:Body/></env:Envelope>`)
		}
	}))
	t.Cleanup(fc.srv.Close)
	return fc
}

func (fc *fakeCam) host() string { return strings.TrimPrefix(fc.srv.URL, "http://") }

func (fc *fakeCam) body(action string) string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.bodies[action]
}

func dial(t *testing.T, fc *fakeCam, token string) *ONVIF {
	t.Helper()
	c, err := DialONVIF(context.Background(), fc.host(), "admin", "pw", token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDialFindsServicesAndProfile(t *testing.T) {
	fc := newFakeCam(t)
	c := dial(t, fc, "")
	if c.Token() != "MediaProfile00000" {
		t.Fatalf("token = %q", c.Token())
	}
	// The camera's self-reported IP is replaced by the address we dialled.
	if c.ptzURL != fc.srv.URL+"/onvif/ptz_service" {
		t.Fatalf("ptzURL = %q", c.ptzURL)
	}
	if c := dial(t, fc, "Other"); c.Token() != "Other" {
		t.Fatal("explicit token must be kept")
	}
}

func TestAbsoluteMoveBody(t *testing.T) {
	fc := newFakeCam(t)
	c := dial(t, fc, "MediaProfile00000")
	if err := c.AbsoluteMove(context.Background(), Pose{Pan: -0.5, Tilt: 0.9}, 1); err != nil {
		t.Fatal(err)
	}
	b := fc.body("AbsoluteMove")
	for _, want := range []string{
		`<tptz:ProfileToken>MediaProfile00000</tptz:ProfileToken>`,
		`<tt:PanTilt x="-0.500000" y="0.900000" space="` + panTiltPosSpace + `"/>`,
		`<tt:Zoom x="0.000000" space="` + zoomPosSpace + `"/>`,
		// Speed must carry space URIs: an empty <Speed> hangs the camera.
		`<tptz:Speed><tt:PanTilt x="1.000000" y="1.000000" space="` + panTiltSpeedSpace + `"/>`,
		`<tt:Zoom x="1.000000" space="` + zoomSpeedSpace + `"/></tptz:Speed>`,
		`xmlns:s="http://www.w3.org/2003/05/soap-envelope"`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("AbsoluteMove body missing %s\n%s", want, b)
		}
	}
}

func TestStatusParsing(t *testing.T) {
	fc := newFakeCam(t)
	c := dial(t, fc, "MediaProfile00000")
	s, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Pose != (Pose{Pan: -0.779, Tilt: 0.904}) || s.Moving {
		t.Fatalf("status = %+v", s)
	}
}

func TestPresetsAndGoto(t *testing.T) {
	fc := newFakeCam(t)
	c := dial(t, fc, "MediaProfile00000")
	ps, err := c.Presets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 || ps[0].Name != "door" || ps[1].Pose != (Pose{-0.8, 0.85}) {
		t.Fatalf("presets = %+v", ps)
	}
	if err := c.GotoPreset(context.Background(), "2", 1); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fc.body("GotoPreset"), `<tptz:PresetToken>2</tptz:PresetToken>`) {
		t.Fatal(fc.body("GotoPreset"))
	}
}

func TestStopAndContinuousBodies(t *testing.T) {
	fc := newFakeCam(t)
	c := dial(t, fc, "Tok&<")
	_ = c.Stop(context.Background())
	if !strings.Contains(fc.body("Stop"), `<tptz:ProfileToken>Tok&amp;&lt;</tptz:ProfileToken>`) {
		t.Fatalf("token not escaped: %s", fc.body("Stop"))
	}
	_ = c.ContinuousMove(context.Background(), 0.5, -0.25)
	if !strings.Contains(fc.body("ContinuousMove"), `x="0.500000" y="-0.250000" space="`+panTiltVelSpace+`"`) {
		t.Fatal(fc.body("ContinuousMove"))
	}
}

func TestFaultIsReported(t *testing.T) {
	fc := newFakeCam(t)
	c := dial(t, fc, "MediaProfile00000")
	fc.fail = "AbsoluteMove"
	err := c.AbsoluteMove(context.Background(), Pose{}, 1)
	if err == nil || !strings.Contains(err.Error(), "Position out of bounds") {
		t.Fatalf("err = %v", err)
	}
}

func TestDialRejectsBadHost(t *testing.T) {
	if _, err := DialONVIF(context.Background(), "nohostport", "u", "p", ""); err == nil {
		t.Fatal("expected error")
	}
}
