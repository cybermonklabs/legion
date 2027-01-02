package legionagents_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/legionagents"
)

func TestEachRecordThatDoesNotDecodeIsAMalformedRecord(t *testing.T) {
	for _, record := range []struct{ name, value string }{
		{"bytes that are not JSON", "not a registry record"},
		{"JSON that is not a record", `{"session_id":7,"answering":"yes"}`},
	} {
		t.Run(record.name, func(t *testing.T) {
			r := openRegistry(t)
			c := ctx(t)
			malformed := []string{"session.ses-bad", "issue.INFRA-449.ses-bad", "role.legion-infra-infra-448-tester.ses-bad", "project.infra"}
			for _, key := range malformed {
				if _, err := r.raw.Put(key, []byte(record.value)); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}
			bad := agent("infra", "INFRA-448", "tester", "ses-bad", "2026-10-26T04:00:00Z")
			if _, err := r.store.Put(c, bad); !errors.Is(err, legionagents.ErrMalformedRecord) || !strings.Contains(err.Error(), "legion agent ses-bad") {
				t.Errorf("Put = %v, want ErrMalformedRecord naming legion agent ses-bad", err)
			}
			_, err := r.store.PutAll(c, []legionagents.Entry{bad})
			var partial *legionagents.PartialWriteError
			if !errors.As(err, &partial) || partial.Written != 0 || !errors.Is(err, legionagents.ErrMalformedRecord) || !strings.Contains(err.Error(), "legion agent ses-bad") {
				t.Errorf("PutAll = %v, want a *PartialWriteError that wrote none, wrapping ErrMalformedRecord naming legion agent ses-bad", err)
			}
			held := r.contents(t)
			for _, key := range malformed {
				if held[key] != record.value {
					t.Errorf("%s holds %q after the calls, want %q, untouched", key, held[key], record.value)
				}
			}
		})
	}
}
