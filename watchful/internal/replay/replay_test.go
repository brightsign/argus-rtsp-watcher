package replay

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"watchful/internal/policy"
	"watchful/internal/ptz"
)

func TestReplayFollowsGazer(t *testing.T) {
	prof, _ := ptz.LoadProfile("amcrest-ip4m-1041b")
	var in bytes.Buffer
	t0 := int64(1_767_225_600_000)
	for i := 0; i < 100; i++ {
		ts := t0 + int64(i)*100
		gaze := ""
		if i >= 10 {
			gaze = `,"gaze":{"detected":1,"time":1.0,"face_bbox":[0,0,0,0]}`
		}
		fmt.Fprintf(&in, `bs/argus/ptz/analytics {"schema":"analytics/v7.1","det_ts":%d,"frame_w":1280,"frame_h":720,"tracks":[`+
			`{"id":4,"bbox":[200,200,300,600],"score":0.9},{"id":9,"bbox":[800,200,900,600],"score":0.9%s}]}`+"\n", ts, gaze)
		fmt.Fprintf(&in, "bs/argus/ptz/light {\"state\":\"LIGHT\"}\n")
	}
	in.WriteString("garbage line\n")
	var out bytes.Buffer
	sum, err := Run(&in, &out, policy.Default(), prof, prof.Home)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Messages != 100 || sum.Events["acquiring"] == 0 {
		t.Fatalf("summary %+v\n%s", sum, out.String())
	}
	if !strings.Contains(out.String(), "(argus 9)") {
		t.Fatalf("never followed the person looking at the display:\n%s", out.String())
	}
}
