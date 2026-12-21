package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/lonecr"
)

func TestInterestDiagnosticProtectsDecodedIdentity(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, value, shown string
	}{
		{"ordinary", "interest-alpha-beta", "interest-alpha-beta"},
		{"lf", "interest-alpha\nbeta", "interest-alpha\nbeta"},
		{"crlf", "interest-alpha\r\nbeta", "interest-alpha\r\nbeta"},
		{"literal backslash r", `interest-alpha\rbeta`, `interest-alpha\rbeta`},
		{"leading", "\rinterest-alpha-beta", lonecr.LoneCRWords},
		{"interior", "interest-alpha\rbeta", lonecr.LoneCRWords},
		{"trailing", "interest-alpha-beta\r", lonecr.LoneCRWords},
		{"mixed", "interest-alpha\r\nbeta\rgamma", lonecr.LoneCRWords},
	} {
		for _, field := range []string{"session", "machine"} {
			t.Run(form.name+"/"+field, func(t *testing.T) {
				const key = "interest-key"
				item := Interest{SessionID: key, MachineID: "machine-key", UpdatedAt: 1}
				var want string
				if field == "session" {
					item.SessionID = form.value
					want = fmt.Sprintf("%s: stored under %s, it names session %q", ErrInterestUnbound, key, form.shown)
				} else {
					item.Stopped, item.MachineID = true, form.value
					want = fmt.Sprintf("%s: stored under %s, it is marked stopped but names machine %q", ErrInterestUnbound, key, form.shown)
				}
				raw, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				before := bytes.Clone(raw)
				got, err := boundInterest(key, raw)
				if !errors.Is(err, ErrInterestUnbound) {
					t.Fatal("malformed identity lost ErrInterestUnbound")
				}
				if err.Error() != want {
					t.Fatal("diagnostic did not preserve the safe text or protect the whole decoded identity")
				}
				if got.SessionID != "" || got.MachineID != "" {
					t.Fatal("an unbound interest was returned as a usable identity")
				}
				if !bytes.Equal(raw, before) {
					t.Fatal("diagnostic rendering changed the stored record")
				}
			})
		}
	}
	t.Run("valid record", func(t *testing.T) {
		item := Interest{SessionID: "interest-key", MachineID: "machine-key", UpdatedAt: 1}
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		got, err := boundInterest(item.SessionID, raw)
		if err != nil || got.SessionID != item.SessionID || got.MachineID != item.MachineID || got.UpdatedAt != item.UpdatedAt {
			t.Fatal("a valid interest no longer reads unchanged")
		}
	})
}

func TestTargetReadDiagnosticKeepsItsRequest(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	registry := openRegistry(t, conn)
	const clean = "interest-target"
	if _, err := registry.Upsert(Interest{SessionID: clean, MachineID: "target-machine", Dir: "target-dir"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, form := range []struct {
		name, id, shown string
	}{
		{"ordinary", clean, clean},
		{"lf", "interest-alpha\nbeta", "interest-alpha\nbeta"},
		{"crlf", "interest-alpha\r\nbeta", "interest-alpha\r\nbeta"},
		{"literal backslash r", `interest-alpha\rbeta`, `interest-alpha\rbeta`},
		{"leading", "\rinterest-alpha-beta", lonecr.LoneCRWords},
		{"interior", "interest-alpha\rbeta", lonecr.LoneCRWords},
		{"trailing", "interest-alpha-beta\r", lonecr.LoneCRWords},
		{"mixed", "interest-alpha\r\nbeta\rgamma", lonecr.LoneCRWords},
	} {
		t.Run(form.name, func(t *testing.T) {
			ended, cancel := context.WithCancel(t.Context())
			cancel()
			got, _, err := registry.RefreshAt(ended, form.id)
			if !errors.Is(err, context.Canceled) || err.Error() != "read "+form.shown+"'s interest record: context canceled" {
				t.Fatal("bounded interest read lost cancellation or did not protect its diagnostic identifier")
			}
			if got.SessionID != "" {
				t.Fatal("an unanswered interest read returned a record")
			}
		})
	}
	if got, _, err := registry.RefreshAt(t.Context(), clean); err != nil || got.SessionID != clean || got.Dir != "target-dir" {
		t.Fatal("diagnostic preparation changed the interest lookup or its record")
	}
	if _, _, err := registry.RefreshAt(t.Context(), "interest-alpha\rbeta"); !errors.Is(err, bus.ErrRefused) {
		t.Fatal("a refused interest key lost its refusal identity")
	}
}
