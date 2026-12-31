package wconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParse(t *testing.T) {
	cams, err := Parse([]byte(`{"streams":[
	  {"id":"front","rtsp_url":"rtsp://a"},
	  {"id":"off","ptz":{"enabled":false}},
	  {"id":"ptz","rtsp_url":"rtsp://b","motion_input":{"settle_ms":200},"analytics_period_ms":200,
	   "ptz":{"enabled":true,"onvif":"192.168.4.163:80","user":"admin","password_file":"/p"}},
	  {"id":"ptz2","motion_input":false,"ptz":{"enabled":true,"onvif":"c:80","user":"u","password":"x","profile":"other"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cams) != 2 {
		t.Fatalf("cams = %+v", cams)
	}
	a, b := cams[0], cams[1]
	if a.ID != "ptz" || !a.Feedback || a.SettleMS != 200 || a.PeriodMS != 200 || a.PTZ.Profile != DefaultProfile {
		t.Fatalf("a = %+v", a)
	}
	if b.Feedback || b.SettleMS != 150 || b.PTZ.Profile != "other" {
		t.Fatalf("b = %+v", b)
	}
}

func TestParseRejectsIncompletePTZ(t *testing.T) {
	if _, err := Parse([]byte(`{"streams":[{"id":"p","ptz":{"enabled":true,"user":"u"}}]}`)); err == nil {
		t.Fatal("ptz without onvif accepted")
	}
	if _, err := Parse([]byte(`{`)); err == nil {
		t.Fatal("bad json accepted")
	}
}

func TestPassword(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "pass")
	os.WriteFile(f, []byte("s3cret\n"), 0o600)
	c := Camera{ID: "p", PTZ: PTZ{PasswordFile: f}}
	if pw, err := c.Password(); err != nil || pw != "s3cret" {
		t.Fatalf("%q %v", pw, err)
	}
	os.WriteFile(f, []byte("\n"), 0o600)
	if _, err := c.Password(); err == nil {
		t.Fatal("empty password file accepted")
	}
	c.PTZ = PTZ{Password: "inline"}
	if pw, _ := c.Password(); pw != "inline" {
		t.Fatal(pw)
	}
	c.PTZ = PTZ{}
	if _, err := c.Password(); err == nil {
		t.Fatal("no password accepted")
	}
}
