package wconfig

import "testing"

func TestReadsShippedPTZExample(t *testing.T) {
	cams, err := Load("../../../examples/config-ptz.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(cams) != 1 || cams[0].ID != "ptz" || !cams[0].Feedback || cams[0].PeriodMS != 200 {
		t.Fatalf("cams %+v", cams)
	}
	if cams[0].PTZ.Profile != "amcrest-ip4m-1041b" {
		t.Fatalf("profile %q", cams[0].PTZ.Profile)
	}
}
