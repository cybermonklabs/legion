package listenerwire

import (
	"strings"
	"testing"
	"time"
)

func TestReadWakeTrustRecord(t *testing.T) {
	t.Parallel()
	const base = `{"project":"DEMO","stream":"ENVOY_NOTIFICATIONS","envoy_stream_id":"same-stream","last_sequence":0,"private":true`
	const observation = `,"supersedes":{"generation":1,"boundary_seq":9,"observed_last_seq":0,"read_at":"2000-01-01T00:00:00Z","reason":"stream-rollback"}`
	for _, row := range []struct {
		name   string
		extra  string
		accept int64
	}{
		{"legacy", "", 1},
		{"explicit-1", `,"record_generation":1`, 1},
		{"rollback-to-empty-stream", `,"record_generation":2` + observation, 2},
		{"null-generation", `,"record_generation":null`, 0},
		{"noninteger-generation", `,"record_generation":1.5`, 0},
		{"zero-generation", `,"record_generation":0`, 0},
		{"generation-1-cannot-supersede", observation, 0},
		{"later-generation-needs-observation", `,"record_generation":2`, 0},
		{"skipped-generation", `,"record_generation":3` + observation, 0},
		{"no-rollback", `,"record_generation":2` + strings.Replace(observation, `"boundary_seq":9`, `"boundary_seq":0`, 1), 0},
		{"different-tail", `,"record_generation":2` + strings.Replace(observation, `"observed_last_seq":0`, `"observed_last_seq":1`, 1), 0},
		{"absent-zero-tail", `,"record_generation":2` + strings.Replace(observation, `"observed_last_seq":0,`, "", 1), 0},
		{"unrecognized-reason", `,"record_generation":2` + strings.Replace(observation, `"stream-rollback"`, `"recapture"`, 1), 0},
		{"unknown-field", `,"record_generation":2` + strings.Replace(observation, `"boundary_seq":9`, `"boundary_seq":9,"extra":true`, 1), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := ReadWakeTrustRecord(strings.NewReader(base + row.extra + `}`))
			if row.accept == 0 {
				if err == nil {
					t.Fatalf("invalid rollback record was accepted: %+v", got)
				}
				return
			}
			if err != nil || got.RecordGeneration != row.accept || got.Project != "DEMO" || !got.Private || got.Sequence != 0 {
				t.Fatalf("wake trust record = %+v, %v; want generation %d of DEMO", got, err, row.accept)
			}
			if row.accept == 1 && got.Supersedes != nil {
				t.Fatalf("initial record has a rollback observation: %+v", got.Supersedes)
			}
			if row.accept == 2 && (got.Supersedes == nil || got.Supersedes.Generation != 1 ||
				got.Supersedes.BoundarySeq != 9 || got.Supersedes.ObservedLastSeq != 0 ||
				got.Supersedes.Reason != "stream-rollback" ||
				!got.Supersedes.ReadAt.Equal(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))) {
				t.Fatalf("decoded the wrong rollback observation: %+v", got.Supersedes)
			}
		})
	}
}
