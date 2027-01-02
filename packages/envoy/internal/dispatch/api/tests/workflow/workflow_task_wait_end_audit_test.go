//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type taskWaitAudit struct {
	taskWaitFactsRig
	logged *apitest.LogBuffer
}

func newTaskWaitAudit(t *testing.T) taskWaitAudit {
	t.Helper()
	audit := taskWaitAudit{taskWaitFactsRig: newTaskWaitFactsRig(t), logged: &apitest.LogBuffer{}}
	api.ServerDepsForTest(audit.Served).Logger = slog.New(slog.NewJSONHandler(audit.logged, nil))
	return audit
}

func (a taskWaitAudit) reasonOf(id string) string { return "a reason only the wait " + id + " holds" }

func (a taskWaitAudit) declare(t *testing.T, id string) map[string]any {
	t.Helper()
	return answeredTaskWait(t, "declare the wait "+id, a.Call(t, http.MethodPut, "/workflow/waits/"+id, a.Daemon,
		json.RawMessage(`{"task_wait":{`+a.proof+`,"waiting_on":"`+a.reasonOf(id)+`","wake_at":"2026-12-28T08:00:00Z"}}`)))
}

func (a taskWaitAudit) end(t *testing.T, id, reason string) map[string]any {
	t.Helper()
	return answeredTaskWait(t, "end the wait "+id+" with "+reason, a.taskWaitFactsRig.end(t, id, `,"end_reason":"`+reason+`"`))
}

func (a taskWaitAudit) lines(t *testing.T, message, wait string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.SplitSeq(a.logged.String(), "\n") {
		var event map[string]any
		if json.Unmarshal([]byte(line), &event) != nil || event["msg"] != message || event["wait"] != wait {
			continue
		}
		if strings.Contains(line, "a reason only the wait") {
			t.Errorf("a log line holds a wait's reason: %s", line)
		}
		found = append(found, event)
	}
	return found
}

func sameInstant(t *testing.T, logged, stored any) bool {
	t.Helper()
	at := func(value any) time.Time {
		text, _ := value.(string)
		parsed, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			t.Errorf("%v is no time: %v", value, err)
		}
		return parsed
	}
	return at(logged).Equal(at(stored))
}

func (a taskWaitAudit) requireOneEnd(t *testing.T, id string, stored map[string]any, replacedBy string) {
	t.Helper()
	declared, ended := a.lines(t, "a native task wait was recorded", id), a.lines(t, "a native task wait ended", id)
	if len(declared) != 1 || len(ended) != 1 {
		t.Fatalf("the wait %s has %d declaration lines and %d end lines, want one of each: %s", id, len(declared), len(ended), a.logged)
	}
	line, reason := ended[0], stored["end_reason"]
	if reason == nil {
		reason = ""
	}
	if line["issue"] != a.Issue.Key || line["attempt"] != stored["attempt"] || line["launch"] != stored["launch"] ||
		line["owner"] != stored["session"] || line["end_reason"] != reason || !sameInstant(t, line["ended_at"], stored["ended_at"]) {
		t.Errorf("the end line %v does not name the wait %s of %s as it is stored: %v", line, id, a.Issue.Key, stored)
	}
	if line["owner"] != declared[0]["owner"] || line["actor"] == nil || line["actor"] == "" ||
		line["actor"] != declared[0]["actor"] || line["actor_kind"] != declared[0]["actor_kind"] {
		t.Errorf("the end line %v does not name the owner and the actor of the declaration %v", line, declared[0])
	}
	if got, _ := line["replaced_by"].(string); got != replacedBy {
		t.Errorf("the end line %v names the replacing wait %q, want %q", line, got, replacedBy)
	}
}

func TestEachEndOfANativeTaskWaitIsLoggedOnceWithItsCause(t *testing.T) {
	t.Parallel()
	t.Run("the daemon's wait news ends it", func(t *testing.T) {
		t.Parallel()
		a := newTaskWaitAudit(t)
		id := uuid.NewString()
		a.declare(t, id)
		if ended := a.lines(t, "a native task wait ended", id); len(ended) != 0 {
			t.Fatalf("the declaration alone logged an end: %v", ended)
		}
		first := a.end(t, id, "interrupted")
		a.end(t, id, "interrupted")
		a.end(t, id, "deadline")
		if first["end_reason"] != "interrupted" {
			t.Fatalf("the wait news ended the wait as %v", first)
		}
		a.requireOneEnd(t, id, a.stored(t, id), "")
	})
	t.Run("its deadline ends it after Dispatch restarts", func(t *testing.T) {
		t.Parallel()
		a := newTaskWaitAudit(t)
		id := uuid.NewString()
		a.declare(t, id)
		restarted := testserver.NewRouteTourOnStore(t, a.Database)
		api.ServerDepsForTest(restarted.Served).Logger = slog.New(slog.NewJSONHandler(a.logged, nil))
		a.RouteTour = restarted
		restarted.BrokerSays(a.Daemon.Token, testserver.LiveDaemonTokenOf(a.Daemon.Broker.Jkt, core.LegionProjectOfForTest(a.Issue.Key)))
		first := a.end(t, id, "deadline")
		a.end(t, id, "deadline")
		if first["end_reason"] != "deadline" {
			t.Fatalf("the outbox ended the wait as %v", first)
		}
		a.requireOneEnd(t, id, a.stored(t, id), "")
	})
	t.Run("a later declaration of its launch ends it", func(t *testing.T) {
		t.Parallel()
		a := newTaskWaitAudit(t)
		old, next := uuid.NewString(), uuid.NewString()
		a.declare(t, old)
		a.declare(t, next)
		a.declare(t, next)
		a.declare(t, old)
		a.requireOneEnd(t, old, a.stored(t, old), next)
		if ended := a.lines(t, "a native task wait ended", next); len(ended) != 0 {
			t.Fatalf("the standing wait %s has end lines: %v", next, ended)
		}
		if declared := a.lines(t, "a native task wait was recorded", next); len(declared) != 1 {
			t.Fatalf("the later wait %s has %d declaration lines, want one", next, len(declared))
		}
	})
}
