package session

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/lonecr"
)

func TestTargetReadDiagnosticKeepsItsRequest(t *testing.T) {
	t.Parallel()
	registry := followingRegistry(t)
	const clean = "registry-target"
	if err := registry.Put(clean, SessionEntry{MachineID: "target-machine", Title: "target title"}); err != nil {
		t.Fatal(err)
	}
	for _, reader := range []struct {
		name string
		read func(context.Context, string) (SessionEntry, error)
	}{
		{"direct", registry.Refresh},
		{"leader", registry.RefreshFromLeader},
	} {
		t.Run(reader.name, func(t *testing.T) {
			for _, form := range []struct {
				name, id, shown string
			}{
				{"ordinary", clean, clean},
				{"lf", "registry-alpha\nbeta", "registry-alpha\nbeta"},
				{"crlf", "registry-alpha\r\nbeta", "registry-alpha\r\nbeta"},
				{"literal backslash r", `registry-alpha\rbeta`, `registry-alpha\rbeta`},
				{"leading", "\rregistry-alpha-beta", lonecr.LoneCRWords},
				{"interior", "registry-alpha\rbeta", lonecr.LoneCRWords},
				{"trailing", "registry-alpha-beta\r", lonecr.LoneCRWords},
				{"mixed", "registry-alpha\r\nbeta\rgamma", lonecr.LoneCRWords},
			} {
				t.Run(form.name, func(t *testing.T) {
					ended, cancel := context.WithCancel(t.Context())
					cancel()
					got, err := reader.read(ended, form.id)
					if !errors.Is(err, context.Canceled) || err.Error() != "read session "+form.shown+" from the bucket: context canceled" {
						t.Fatal("bounded registry read lost cancellation or did not protect its diagnostic identifier")
					}
					if got.SessionID != "" {
						t.Fatal("an unanswered registry read returned a registration")
					}
				})
			}
			if got, err := reader.read(t.Context(), clean); err != nil || got.SessionID != clean || got.Title != "target title" {
				t.Fatal("diagnostic preparation changed the registry lookup or its record")
			}
			if _, err := reader.read(t.Context(), "registry-alpha\rbeta"); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatal("a refused registry key no longer maps to not found")
			}
		})
	}
}
