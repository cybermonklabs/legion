package roles_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/lonecr"
	"github.com/sjawhar/envoy/internal/session"
)

func TestTargetReadDiagnosticKeepsItsRequest(t *testing.T) {
	holders, _, sessions, _ := bucketsRig(t)
	const clean = "holder-target"
	if err := sessions.Put(clean, session.SessionEntry{MachineID: "target-machine", Title: "target title"}); err != nil {
		t.Fatal(err)
	}
	for _, form := range []struct {
		name, id, shown string
	}{
		{"ordinary", clean, clean},
		{"lf", "holder-alpha\nbeta", "holder-alpha\nbeta"},
		{"crlf", "holder-alpha\r\nbeta", "holder-alpha\r\nbeta"},
		{"literal backslash r", `holder-alpha\rbeta`, `holder-alpha\rbeta`},
		{"leading", "\rholder-alpha-beta", lonecr.LoneCRWords},
		{"interior", "holder-alpha\rbeta", lonecr.LoneCRWords},
		{"trailing", "holder-alpha-beta\r", lonecr.LoneCRWords},
		{"mixed", "holder-alpha\r\nbeta\rgamma", lonecr.LoneCRWords},
	} {
		t.Run(form.name, func(t *testing.T) {
			ended, cancel := context.WithCancel(t.Context())
			cancel()
			got, err := holders.Holder(ended, form.id)
			if !errors.Is(err, context.Canceled) || err.Error() != "read session "+form.shown+": context canceled" {
				t.Fatal("bounded holder read lost cancellation or did not protect its diagnostic identifier")
			}
			if got.SessionID != "" {
				t.Fatal("an unanswered holder read returned a registration")
			}
		})
	}
	if got, err := holders.Holder(t.Context(), clean); err != nil || got.SessionID != clean || got.Title != "target title" {
		t.Fatal("diagnostic preparation changed the holder lookup or its record")
	}
	if _, err := holders.Holder(t.Context(), "holder-alpha\rbeta"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatal("a refused holder key no longer maps to not found")
	}
}
