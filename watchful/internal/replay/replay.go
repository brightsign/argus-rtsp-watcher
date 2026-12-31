// Package replay runs recorded analytics through ingest, the world model and
// the attention machine with the camera held still, printing who Watchful
// would have watched and why (`watchful validate-policy --replay`).
package replay

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strings"

	"watchful/internal/attend"
	"watchful/internal/ingest"
	"watchful/internal/policy"
	"watchful/internal/ptz"
	"watchful/internal/selector"
	"watchful/internal/world"
)

// Summary counts what happened in a replay.
type Summary struct {
	Messages, Skipped, Decisions int
	Events                       map[string]int
}

// Run reads messages, one per line: either bare JSON or "topic JSON" as
// printed by `mosquitto_sub -v`. Non-analytics lines are skipped.
func Run(r io.Reader, w io.Writer, pol *policy.Policy, prof *ptz.Profile, pose ptz.Pose) (Summary, error) {
	sum := Summary{Events: map[string]int{}}
	sel, err := selector.New(pol, nil, nil)
	if err != nil {
		return sum, err
	}
	mach := attend.New(pol, sel)
	wld := world.New(prof.Lens, world.Config{})
	poseA := prof.ToAngle(pose)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	last := ""
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if line[0] != '{' {
			i := bytes.IndexByte(line, ' ')
			if i < 0 || !strings.HasSuffix(string(line[:i]), "/analytics") {
				continue
			}
			line = bytes.TrimSpace(line[i+1:])
		}
		a, err := ingest.Parse(line)
		if err != nil {
			sum.Skipped++
			continue
		}
		sum.Messages++
		wld.Update(a, poseA)
		now := a.DetTime()
		d := mach.Update(now, wld)
		mach.NoteMove(now) // the camera never moves in a replay
		for _, e := range d.Events {
			sum.Events[e.Kind]++
			fmt.Fprintf(w, "%s  %-9s person %d: %s", now.Format("15:04:05.000"), e.Kind, e.Key, e.Reason)
			if e.Rule != "" {
				fmt.Fprintf(w, " [rule %s]", e.Rule)
			}
			fmt.Fprintln(w)
		}
		argus := 0
		if c := wld.Get(d.Target); c != nil {
			argus = c.ArgusID
		}
		key := fmt.Sprintf("%s|%d", d.State, d.Target)
		if key != last {
			sum.Decisions++
			fmt.Fprintf(w, "%s  state %-9s target %d (argus %d): %s\n", now.Format("15:04:05.000"), d.State, d.Target, argus, d.Reason)
			last = key
		}
	}
	return sum, sc.Err()
}
