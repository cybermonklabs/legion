package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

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
