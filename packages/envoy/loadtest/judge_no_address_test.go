package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func noAddressLine(at time.Time, path, agent string) string {
	return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=GET route=unmatched path=%s caller_kind=anonymous caller="" host=h:8766 address=192.0.2.1 peer=192.0.2.1 user_agent=%q status=404 elapsed_ms=1 bytes=120 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0`,
		at.Format(time.RFC3339Nano), path, agent)
}

func TestARequestWithoutARouteFailsTheRunUnlessItIsSentOnPurpose(t *testing.T) {
	t.Parallel()
	in, before := winStart.Add(time.Minute), winStart.Add(-time.Minute)
	onPurpose := noAddressLine(in, "/api/{name}/{name}", "loadtest-no-address/1")
	old := noAddressLine(in, "/api/v1/dropped/PLANTED-7", mixWindowAgent(testMarkerNonce))
	other := noAddressLine(in, "/api/{name}/{name}", "loadtest-no-addresses/1")
	for _, c := range []struct {
		name                        string
		lines                       []string
		onPurpose, others, replayed int
	}{
		{"neither", nil, 0, 0, 0},
		{"those sent on purpose", []string{onPurpose, onPurpose}, 2, 0, 0},
		{"an old address that the load program sends", []string{old}, 0, 1, 1},
		{"one of each", []string{onPurpose, old}, 1, 1, 1},
		{"another client's, whose name only begins the same way", []string{other}, 0, 1, 0},
		{"both before the window", []string{noAddressLine(before, "/api/{name}/{name}", "loadtest-no-address/1"), noAddressLine(before, "/api/v1/dropped/PLANTED-7", "x")}, 0, 0, 0},
	} {
		dir := stepWithPodLines(t, map[string][]string{"final-metrics-pod.log": c.lines})
		readAssembledInput(t, dir)
		rep, md, code := judgeStep(t, dir)
		ungatedValue(t, rep.Measures, measureLoadNoAddressOnPurpose, float64(c.onPurpose))
		m, state := measureByID(t, rep.Measures, measureLoadWithoutRoute), measurePass
		if c.others > 0 {
			state = measureFail
		}
		if !m.Gated || m.State != state || m.Value == nil || *m.Value != float64(c.others) {
			t.Errorf("%s: %s is %+v, want a gated %s at %d", c.name, measureLoadWithoutRoute, m, state, c.others)
		}
		if said := fmt.Sprintf("the load program sent %d of them", c.replayed); strings.Contains(m.Reason, said) != (c.others > 0) {
			t.Errorf("%s: the line says %q, want %q only where it fails", c.name, m.Reason, said)
		}
		if _, failed := reportExit(rep.Measures); (code == exitFailed && slices.Contains(failed, measureLoadWithoutRoute)) != (c.others > 0) {
			t.Errorf("%s: the judge exits %d naming %q", c.name, code, failed)
		}
		if strings.Contains(md, "PLANTED-7") {
			t.Errorf("%s: the report holds a path of a request", c.name)
		}
	}
}

func TestAStepWithoutTheRequestLinesCountsNoAddress(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	if err := os.Remove(filepath.Join(dir, "final-metrics-pod.log")); err != nil {
		t.Fatal(err)
	}
	readAssembledInput(t, dir)
	unread, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	older := unread
	older.NoAddress = nil
	for name, in := range map[string]judgeInput{"the step holds no pod's log": unread, "does not hold the requests that no route matched": older} {
		for _, id := range []string{measureLoadNoAddressOnPurpose, measureLoadWithoutRoute} {
			if m := measureByID(t, runJudgeMeasures(in), id); m.State != measureUnmeasured || m.Gated || m.Value != nil || m.Reason == "" {
				t.Errorf("%s: %s is %+v, want it unmeasured with the reason", name, id, m)
			}
		}
	}
}
