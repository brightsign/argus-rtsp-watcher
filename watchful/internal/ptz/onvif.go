package ptz

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/icholy/digest"
)

// ONVIF generic coordinate spaces. AbsoluteMove must name them: an empty
// <Speed> element hangs the Amcrest.
const (
	panTiltPosSpace   = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/PositionGenericSpace"
	zoomPosSpace      = "http://www.onvif.org/ver10/tptz/ZoomSpaces/PositionGenericSpace"
	panTiltSpeedSpace = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/GenericSpeedSpace"
	zoomSpeedSpace    = "http://www.onvif.org/ver10/tptz/ZoomSpaces/ZoomGenericSpeedSpace"
	panTiltVelSpace   = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/VelocityGenericSpace"

	nsPTZ    = "http://www.onvif.org/ver20/ptz/wsdl"
	nsMedia  = "http://www.onvif.org/ver10/media/wsdl"
	nsDevice = "http://www.onvif.org/ver10/device/wsdl"
)

// ONVIF is a minimal ONVIF PTZ client over SOAP 1.2 with HTTP Digest auth
// (the Amcrest does not accept WS-Security UsernameToken).
type ONVIF struct {
	host     string // host:port as configured
	token    string // media profile token
	ptzURL   string
	mediaURL string
	hc       *http.Client
	zoom     float64 // last zoom seen, preserved across moves
}

// DialONVIF connects to a camera: it finds the PTZ and media services and,
// when token is empty, uses the first media profile.
func DialONVIF(ctx context.Context, host, user, pass, token string) (*ONVIF, error) {
	if _, _, err := net.SplitHostPort(host); err != nil {
		return nil, fmt.Errorf("onvif: %q is not host:port", host)
	}
	c := &ONVIF{
		host:  host,
		token: token,
		hc: &http.Client{
			// AbsoluteMove on the Amcrest holds the response until the move
			// finishes; a full sweep at low speed takes ~40 s.
			Timeout:   60 * time.Second,
			Transport: &digest.Transport{Username: user, Password: pass},
		},
		ptzURL:   "http://" + host + "/onvif/ptz_service",
		mediaURL: "http://" + host + "/onvif/media_service",
	}
	if err := c.discover(ctx); err != nil {
		return nil, err
	}
	if c.token == "" {
		tok, err := c.firstProfile(ctx)
		if err != nil {
			return nil, err
		}
		c.token = tok
	}
	return c, nil
}

// discover asks the device service where PTZ and media live. Only the path is
// taken from the answer: cameras often report an address that is not the one
// we reached them on.
func (c *ONVIF) discover(ctx context.Context) error {
	var resp struct {
		PTZ   string `xml:"Body>GetCapabilitiesResponse>Capabilities>PTZ>XAddr"`
		Media string `xml:"Body>GetCapabilitiesResponse>Capabilities>Media>XAddr"`
	}
	body := `<tds:GetCapabilities xmlns:tds="` + nsDevice + `"><tds:Category>All</tds:Category></tds:GetCapabilities>`
	if err := c.call(ctx, "http://"+c.host+"/onvif/device_service", nsDevice+"/GetCapabilities", body, &resp); err != nil {
		return fmt.Errorf("onvif GetCapabilities: %w", err)
	}
	if resp.PTZ == "" {
		return errors.New("onvif: camera reports no PTZ service")
	}
	c.ptzURL = c.rebase(resp.PTZ)
	if resp.Media != "" {
		c.mediaURL = c.rebase(resp.Media)
	}
	return nil
}

func (c *ONVIF) rebase(xaddr string) string {
	u, err := url.Parse(strings.TrimSpace(xaddr))
	if err != nil || u.Path == "" {
		return "http://" + c.host + "/onvif/ptz_service"
	}
	return "http://" + c.host + u.Path
}

func (c *ONVIF) firstProfile(ctx context.Context) (string, error) {
	var resp struct {
		Profiles []struct {
			Token string `xml:"token,attr"`
		} `xml:"Body>GetProfilesResponse>Profiles"`
	}
	if err := c.call(ctx, c.mediaURL, nsMedia+"/GetProfiles", `<trt:GetProfiles xmlns:trt="`+nsMedia+`"/>`, &resp); err != nil {
		return "", fmt.Errorf("onvif GetProfiles: %w", err)
	}
	if len(resp.Profiles) == 0 || resp.Profiles[0].Token == "" {
		return "", errors.New("onvif: camera has no media profiles")
	}
	return resp.Profiles[0].Token, nil
}

// Token returns the media profile token in use.
func (c *ONVIF) Token() string { return c.token }

func f(v float64) string { return fmt.Sprintf("%.6f", v) }

func (c *ONVIF) AbsoluteMove(ctx context.Context, to Pose, speed float64) error {
	body := `<tptz:AbsoluteMove xmlns:tptz="` + nsPTZ + `">` +
		`<tptz:ProfileToken>` + xmlEscape(c.token) + `</tptz:ProfileToken>` +
		`<tptz:Position>` +
		`<tt:PanTilt x="` + f(to.Pan) + `" y="` + f(to.Tilt) + `" space="` + panTiltPosSpace + `"/>` +
		`<tt:Zoom x="` + f(c.zoom) + `" space="` + zoomPosSpace + `"/>` +
		`</tptz:Position>` +
		`<tptz:Speed>` +
		`<tt:PanTilt x="` + f(speed) + `" y="` + f(speed) + `" space="` + panTiltSpeedSpace + `"/>` +
		`<tt:Zoom x="` + f(speed) + `" space="` + zoomSpeedSpace + `"/>` +
		`</tptz:Speed>` +
		`</tptz:AbsoluteMove>`
	return c.call(ctx, c.ptzURL, nsPTZ+"/AbsoluteMove", body, nil)
}

func (c *ONVIF) ContinuousMove(ctx context.Context, panVel, tiltVel float64) error {
	body := `<tptz:ContinuousMove xmlns:tptz="` + nsPTZ + `">` +
		`<tptz:ProfileToken>` + xmlEscape(c.token) + `</tptz:ProfileToken>` +
		`<tptz:Velocity><tt:PanTilt x="` + f(panVel) + `" y="` + f(tiltVel) + `" space="` + panTiltVelSpace + `"/></tptz:Velocity>` +
		`</tptz:ContinuousMove>`
	return c.call(ctx, c.ptzURL, nsPTZ+"/ContinuousMove", body, nil)
}

func (c *ONVIF) Stop(ctx context.Context) error {
	body := `<tptz:Stop xmlns:tptz="` + nsPTZ + `">` +
		`<tptz:ProfileToken>` + xmlEscape(c.token) + `</tptz:ProfileToken>` +
		`<tptz:PanTilt>true</tptz:PanTilt><tptz:Zoom>true</tptz:Zoom>` +
		`</tptz:Stop>`
	return c.call(ctx, c.ptzURL, nsPTZ+"/Stop", body, nil)
}

// statusXML is parsed by hand: generic ONVIF libraries drop the x/y attributes.
type statusXML struct {
	PanTilt struct {
		X float64 `xml:"x,attr"`
		Y float64 `xml:"y,attr"`
	} `xml:"Body>GetStatusResponse>PTZStatus>Position>PanTilt"`
	Zoom struct {
		X float64 `xml:"x,attr"`
	} `xml:"Body>GetStatusResponse>PTZStatus>Position>Zoom"`
	Move string `xml:"Body>GetStatusResponse>PTZStatus>MoveStatus>PanTilt"`
}

func (c *ONVIF) Status(ctx context.Context) (Status, error) {
	var s statusXML
	body := `<tptz:GetStatus xmlns:tptz="` + nsPTZ + `"><tptz:ProfileToken>` + xmlEscape(c.token) + `</tptz:ProfileToken></tptz:GetStatus>`
	if err := c.call(ctx, c.ptzURL, nsPTZ+"/GetStatus", body, &s); err != nil {
		return Status{}, err
	}
	c.zoom = s.Zoom.X
	return Status{
		Pose:   Pose{Pan: s.PanTilt.X, Tilt: s.PanTilt.Y},
		Zoom:   s.Zoom.X,
		Moving: strings.EqualFold(strings.TrimSpace(s.Move), "MOVING"),
	}, nil
}

func (c *ONVIF) Presets(ctx context.Context) ([]Preset, error) {
	var resp struct {
		Presets []struct {
			Token   string `xml:"token,attr"`
			Name    string `xml:"Name"`
			PanTilt struct {
				X float64 `xml:"x,attr"`
				Y float64 `xml:"y,attr"`
			} `xml:"PTZPosition>PanTilt"`
		} `xml:"Body>GetPresetsResponse>Preset"`
	}
	body := `<tptz:GetPresets xmlns:tptz="` + nsPTZ + `"><tptz:ProfileToken>` + xmlEscape(c.token) + `</tptz:ProfileToken></tptz:GetPresets>`
	if err := c.call(ctx, c.ptzURL, nsPTZ+"/GetPresets", body, &resp); err != nil {
		return nil, err
	}
	out := make([]Preset, 0, len(resp.Presets))
	for _, p := range resp.Presets {
		out = append(out, Preset{Token: p.Token, Name: p.Name, Pose: Pose{Pan: p.PanTilt.X, Tilt: p.PanTilt.Y}})
	}
	return out, nil
}

func (c *ONVIF) GotoPreset(ctx context.Context, token string, speed float64) error {
	body := `<tptz:GotoPreset xmlns:tptz="` + nsPTZ + `">` +
		`<tptz:ProfileToken>` + xmlEscape(c.token) + `</tptz:ProfileToken>` +
		`<tptz:PresetToken>` + xmlEscape(token) + `</tptz:PresetToken>` +
		`<tptz:Speed><tt:PanTilt x="` + f(speed) + `" y="` + f(speed) + `" space="` + panTiltSpeedSpace + `"/></tptz:Speed>` +
		`</tptz:GotoPreset>`
	return c.call(ctx, c.ptzURL, nsPTZ+"/GotoPreset", body, nil)
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// envelope wraps a SOAP 1.2 body. tt is declared on the envelope so bodies
// can use it freely.
func envelope(body string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>` +
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:tt="http://www.onvif.org/ver10/schema">` +
		`<s:Body>` + body + `</s:Body></s:Envelope>`)
}

// Fault is a SOAP fault returned by the camera.
type Fault struct {
	HTTPStatus int
	Code       string
	Reason     string
}

func (e *Fault) Error() string {
	return fmt.Sprintf("onvif fault (http %d): %s %s", e.HTTPStatus, e.Code, e.Reason)
}

func (c *ONVIF) call(ctx context.Context, endpoint, action, body string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(envelope(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", `application/soap+xml; charset=utf-8; action="`+action+`"`)
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var fault struct {
			Code   string `xml:"Body>Fault>Code>Subcode>Value"`
			Reason string `xml:"Body>Fault>Reason>Text"`
		}
		_ = xml.Unmarshal(data, &fault)
		if fault.Reason == "" {
			fault.Reason = strings.TrimSpace(string(data[:min(len(data), 200)]))
		}
		return &Fault{HTTPStatus: resp.StatusCode, Code: fault.Code, Reason: fault.Reason}
	}
	if out == nil {
		return nil
	}
	if err := xml.Unmarshal(data, out); err != nil {
		return fmt.Errorf("onvif: parse response: %w", err)
	}
	return nil
}
