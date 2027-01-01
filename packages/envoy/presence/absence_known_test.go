package presence_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestAnAbsenceIsKnownOnlyWhileTheServiceWrites(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 27, 23, 30, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, row := range []struct {
		name   string
		record presence.ServiceRecord
		known  bool
	}{
		{"no record", presence.ServiceRecord{}, false},
		{"written now, since the live window", presence.ServiceRecord{StoredAt: now, Since: ago(300 * time.Second)}, true},
		{"written now, since a moment less", presence.ServiceRecord{StoredAt: now, Since: ago(300*time.Second - time.Nanosecond)}, false},
		{"last written 90 seconds ago", presence.ServiceRecord{StoredAt: ago(90 * time.Second), Since: ago(time.Hour)}, true},
		{"last written a moment longer ago", presence.ServiceRecord{StoredAt: ago(90*time.Second + time.Nanosecond), Since: ago(time.Hour)}, false},
		{"written 90 seconds ahead of the reader's clock", presence.ServiceRecord{StoredAt: ago(-90 * time.Second), Since: ago(time.Hour)}, true},
		{"written a moment further ahead", presence.ServiceRecord{StoredAt: ago(-90*time.Second - time.Nanosecond), Since: ago(time.Hour)}, false},
		{"the first record after a break", presence.ServiceRecord{StoredAt: ago(time.Second), Since: ago(time.Second)}, false},
	} {
		if known := row.record.AbsenceKnown(now); known != row.known {
			t.Errorf("%s: an absence is known: %t, want %t", row.name, known, row.known)
		}
	}
}
