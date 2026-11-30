package webhook

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

const (
	// verdictAppID is the verdict App's id as the handler takes it, and actionsAppID another
	// App's.
	verdictAppID = "5341240"
	actionsAppID = "15368"
)

// listenerCI posts check_run deliveries to a handler configured with a verdict App id, and
// answers what it recorded, what it published and what it logged.
type listenerCI struct {
	t      *testing.T
	pub    *mockPublisher
	rec    *mockRecorder
	logged *bytes.Buffer
	run    func(name, app string)
}

func newListenerCI(t *testing.T, verdictApp string) *listenerCI {
	t.Helper()
	ci := &listenerCI{t: t, pub: &mockPublisher{}, rec: &mockRecorder{}, logged: captureLog(t)}
	handler := GitHubHandler("s", "@legion", verdictApp, ci.pub, ci.rec, NewBodyBudget(DefaultBodyBudget, nil))
	deliveries := 0
	// run delivers one completed check run of name for sjawhar/legion#42, created by app.
	ci.run = func(name, app string) {
		t.Helper()
		deliveries++
		body := fmt.Appendf(nil, `{
			"action": "completed",
			"check_run": {"id": 987654321, "name": %q, "status": "completed", "conclusion": "success",
				"head_sha": "deadbeef", "app": {"id": %s}, "pull_requests": [{"number": 42}]},
			"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}
		}`, name, app)
		postDelivery(t, handler, "check_run", fmt.Sprintf("d-verdict-run-%d", deliveries), body, nil)
		if len(ci.pub.published) != 0 {
			t.Fatalf("a check run was published: %+v", ci.pub.published)
		}
	}
	return ci
}

// A run named legion-verdict, tester or architect is a verdict, which the listener takes only from
// the verdict App, and none while that App is unset; every other run is recorded from any App. The
// verdict App's own legion-verdict run is the daemon's output rather than a CI result, so it is
// left out of the record too, and so the listener's record holds no legion-verdict run at all.
// Each run left out is logged.
func TestLegionVerdictRunsNeverReachTheListenersRecord(t *testing.T) {
	for _, name := range []string{"tester", "architect"} {
		t.Run("the verdict App's "+name+" is recorded", func(t *testing.T) {
			ci := newListenerCI(t, verdictAppID)
			ci.run(name, verdictAppID)
			if len(ci.rec.calls) != 1 || ci.rec.calls[0].CheckName != name || ci.rec.calls[0].Conclusion != "success" {
				t.Fatalf("recorded %+v, want the one %s verdict", ci.rec.calls, name)
			}
		})
	}
	t.Run("the verdict App's legion-verdict is left out", func(t *testing.T) {
		ci := newListenerCI(t, verdictAppID)
		ci.run("legion-verdict", verdictAppID)
		if len(ci.rec.calls) != 0 {
			t.Fatalf("recorded %+v, want nothing", ci.rec.calls)
		}
		if !strings.Contains(ci.logged.String(), "ci: left out the verdict App's own legion-verdict run") {
			t.Fatalf("log %q names no run left out", ci.logged.String())
		}
	})
	for _, name := range []string{"legion-verdict", "tester"} {
		t.Run("another App's "+name+" is dropped", func(t *testing.T) {
			ci := newListenerCI(t, verdictAppID)
			ci.run(name, actionsAppID)
			if len(ci.rec.calls) != 0 {
				t.Fatalf("recorded %+v, want nothing", ci.rec.calls)
			}
			if want := fmt.Sprintf("WARN github ci verdict ignored: untrusted publisher check=%q app_id=%q expected_app_id=%q", name, actionsAppID, verdictAppID); !strings.Contains(ci.logged.String(), want) {
				t.Fatalf("log %q does not hold %q", ci.logged.String(), want)
			}
		})
	}
	for _, name := range []string{"legion-verdict", "tester"} {
		t.Run("no "+name+" is recorded while the verdict App is unset", func(t *testing.T) {
			ci := newListenerCI(t, "")
			ci.run(name, verdictAppID)
			if len(ci.rec.calls) != 0 {
				t.Fatalf("recorded %+v, want nothing without a verdict App id", ci.rec.calls)
			}
			if !strings.Contains(ci.logged.String(), "WARN github ci verdict dropped: ENVOY_VERDICT_APP_ID is not configured") {
				t.Fatalf("log %q names no dropped verdict", ci.logged.String())
			}
		})
	}
	t.Run("an ordinary check is recorded from another App", func(t *testing.T) {
		ci := newListenerCI(t, verdictAppID)
		ci.run("unit-tests", actionsAppID)
		if len(ci.rec.calls) != 1 || ci.rec.calls[0].CheckName != "unit-tests" {
			t.Fatalf("recorded %+v, want unit-tests", ci.rec.calls)
		}
	})
}
