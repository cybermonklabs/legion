package harnessdrop

import "testing"

func TestTheFaultCountsEachScheduledSessionsDeliveryButControl(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session, data string
		want                bool
	}{
		{"an agent message", "load-session-00000001", `{"source":"agent","payload_summary":"Load workload"}`, true},
		{"a GitHub event", "load-session-00000001", `{"source":"github","payload_summary":"push to example/load"}`, true},
		{"a frame that is no JSON", "load-session-00000001", "\x00\xffnot JSON", true},
		{"JSON that is no envelope", "load-session-00000001", `[1,2]`, true},
		{"an empty frame", "load-session-00000001", "", true},
		{"a control text", "load-session-00000001", `{"payload_summary":"load event 7 (envoyload-control): the role path"}`, false},
		{"a control identity in a frame that is no envelope", "load-session-00000001", `{"event_id":7,"dedupe_key":"envoyload-control-drive-7"}`, false},
		{"a control text in an encoded payload", "load-session-00000001", `{"payload":"{\"body\":\"envoyload-control\"}"}`, false},
		{"the probe's session", "probe-a", `{"payload_summary":"Load workload"}`, false},
		{"an event's own session", "load-event-00000001", `{"payload_summary":"Load workload"}`, false},
	} {
		if got := Droppable(row.session, Control([]byte(row.data))); got != row.want {
			t.Errorf("%s to %s is counted: %t, want %t", row.name, row.session, got, row.want)
		}
	}
}
