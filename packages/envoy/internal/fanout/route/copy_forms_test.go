package route

import "testing"

func TestTwoSendsOfOneTextToOneSessionHaveTwoIDs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		send func(w *world, key string) Message
	}{
		{"Dispatch mail by its event id", func(w *world, key string) Message {
			return w.message(dispatchA, envelope(dispatchA, "source", "dispatch", "event_id", key))
		}},
		{"session mail by its message id", func(w *world, key string) Message {
			m := w.message(agentA, envelope(agentA, "sender", map[string]string{"session_id": "ses_b"}))
			m.Header = map[string][]string{"Nats-Msg-Id": {key}}
			return m
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a")
			ids := make(map[string]string)
			for _, key := range []string{"m:steer", "m:steer:2", "m:steer"} {
				v := w.apply(row.send(w, key))
				if len(v.Copies) != 1 {
					t.Fatalf("%s, %s: %d copies, want one", row.name, key, len(v.Copies))
				}
				id := v.Copies[0].MessageID
				if before, again := ids[key]; again && before != id {
					t.Errorf("%s: %s has the ids %s and %s, want one", row.name, key, before, id)
				}
				ids[key] = id
			}
			if ids["m:steer"] == ids["m:steer:2"] {
				t.Errorf("%s: m:steer and m:steer:2 share the id %s, want two", row.name, ids["m:steer"])
			}
		})
	}
}
