package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const refusedStatusBody = `{"code":"STATUS_WRITE_NOT_PERMITTED","error":"ACME-1 stays in_progress: only the issue architect's proven session can move it to testing."}`

// The product refuses the recorded daemon one kind of write today. Every other refusal still counts
// as a failed write, by which a parity step is set aside.
func TestReplayCountsOneKindOfRefusalApart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		actor   replayActor
		body    string
		status  int
		refused bool
	}{
		{"the daemon's move that only the architect's proven session may make", rpDaemon, refusedStatusBody, http.StatusForbidden, true},
		{"the same refusal of another session's move", rpSession, refusedStatusBody, http.StatusForbidden, false},
		{"another reason under the same code", rpDaemon,
			`{"code":"STATUS_WRITE_NOT_PERMITTED","error":"ACME-1 stays in_progress: a person moved it"}`, http.StatusForbidden, false},
		{"another code with the same words", rpDaemon,
			`{"code":"ACTOR_FORBIDDEN","error":"only the issue architect's proven session can move it to testing."}`, http.StatusForbidden, false},
		{"another status with the same body", rpDaemon, refusedStatusBody, http.StatusConflict, false},
		{"no JSON body", rpDaemon, "forbidden", http.StatusForbidden, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				_, _ = w.Write([]byte(`{"last_seq":25}`))
			}))
			defer srv.Close()
			p := rpPlan(t, rpOptions(), []string{
				rpIssueUpdate(41, tc.actor, map[string]any{"status": "testing"}),
			}, nil)
			if len(p.Actions) != 1 {
				t.Fatalf("the plan holds %d actions, want the one status change", len(p.Actions))
			}
			act := p.Actions[0]
			rr := &replayRun{setup: &replaySetup{plan: p, opt: rpOptions()}, futures: map[replayRef]*replayFuture{},
				ids:    map[[2]string]string{{idIssue, "ACME-1"}: "ACME-1"},
				writes: map[string]*replayWriteCount{act.Kind: {Planned: 1}}, skipped: map[string]int{}}
			recs := newCollector[reqRec](4)
			rr.do(context.Background(), srv.URL, "tok", act, time.Now(), recs)

			want, listed := replayWriteCount{Planned: 1, Sent: 1, Failed: 1}, []replayRefusedWrite{}
			if tc.refused {
				want = replayWriteCount{Planned: 1, Sent: 1, Refused: 1}
				listed = []replayRefusedWrite{{EventID: 41, OffsetS: 1}}
			}
			if got := *rr.writes[act.Kind]; got != want {
				t.Errorf("the write counts as %+v, want %+v", got, want)
			}
			if got := rr.record(nil, 1).Refused; !slices.Equal(got, listed) {
				t.Errorf("the record lists the refused writes %+v, want %+v", got, listed)
			}
			route := summarizeRequests(recs.snapshot(), 0, nil, 0, 1).Routes[`PATCH /api/v1/issues/{key} [`+act.Kind+`]`]
			timed := 1
			if tc.refused {
				timed = 0
			}
			if route.LatencyMs.N != timed || route.Refused != 1-timed || route.Failures != timed {
				t.Errorf("the route holds %d timed, %d refused and %d failed requests, want %d, %d and %d",
					route.LatencyMs.N, route.Refused, route.Failures, timed, 1-timed, timed)
			}
		})
	}
}

func refusedStep(t *testing.T, refused string, lines ...string) parityStep {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"summary.json": `{"replay":{"refused":` + refused + `}}`,
		"dispatch.log": strings.Join(lines, ""),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return parityStep{Dir: dir}
}

func refusedLine(ms int) string {
	return fmt.Sprintf(`time=2026-12-20T10:00:01.000Z level=INFO msg="dispatch: request" method=PATCH route=/api/v1/issues/{key} status=403 elapsed_ms=%d db_ms=1`+"\n", ms)
}

func TestRecipientsParityTimesNoRefusedWrite(t *testing.T) {
	patched := parityRequestLines("PATCH", "/api/v1/issues/{key}", 20, 300)
	family := routeKey{"PATCH", "/api/v1/issues/{key}"}
	l, err := readParityLatency(refusedStep(t, `[{"event_id":41,"offset_s":1},{"event_id":57,"offset_s":2}]`, patched, refusedLine(1), refusedLine(2)))
	if err != nil {
		t.Fatal(err)
	}
	if got := l.routes[family]; len(got.elapsed) != 20 || got.elapsed[0] != 10 || got.status[http.StatusForbidden] != 0 {
		t.Errorf("the family times %v with the statuses %v, want its 20 answered writes alone", got.elapsed, got.status)
	}
	for name, step := range map[string]parityStep{
		"a 403 that the step does not list": refusedStep(t, `[{"event_id":41,"offset_s":1}]`, patched, refusedLine(1), refusedLine(2)),
		"a listed refusal with no line":     refusedStep(t, `[{"event_id":41,"offset_s":1}]`, patched),
		"a step that lists none":            refusedStep(t, `null`, patched, refusedLine(1)),
	} {
		if _, err := readParityLatency(step); err == nil || !strings.Contains(err.Error(), "403") {
			t.Errorf("%s: error %v, want one that names the 403 lines", name, err)
		}
	}
}

func TestRecipientsParityFailsWhereTheRefusedWritesDiffer(t *testing.T) {
	refused := func(ids ...int64) []replayRefusedWrite {
		var out []replayRefusedWrite
		for _, id := range ids {
			out = append(out, replayRefusedWrite{EventID: id, OffsetS: float64(id)})
		}
		return out
	}
	head := parityPublished(201, 1, "comment.created", "c1", paritySession("ses-a"))
	head.Rows = parityRows(atCommit("session", "ses-a", "author"))
	in := parityPair(parityPublished(101, 1, "comment.created", "c1", paritySession("ses-a")), head)
	in.Base.Step.Refused, in.Head.Step.Refused = refused(41, 57), refused(41, 57)
	if r := compareParity(in); r.failed() || r.Refused != 2 || len(r.RefusedDiffer) != 0 {
		t.Fatalf("equal lists: failed %t with %d refused and %v differing, want a pass with 2", r.failed(), r.Refused, r.RefusedDiffer)
	}
	in.Head.Step.Refused = refused(41, 63)
	r := compareParity(in)
	if want := []string{"57 (base alone)", "63 (head alone)"}; !r.failed() || !slices.Equal(r.RefusedDiffer, want) {
		t.Fatalf("lists of one length that differ: failed %t, %v, want a failure that names %v", r.failed(), r.RefusedDiffer, want)
	}
	var text strings.Builder
	r.write(&text)
	if !strings.Contains(text.String(), "57 (base alone)") || !strings.Contains(text.String(), "FAIL") {
		t.Errorf("the report is\n%s\nwant it to fail and name event 57", text.String())
	}
}
