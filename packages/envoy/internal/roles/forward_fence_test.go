package roles_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
)

func TestForwardStoredTooLate(t *testing.T) {
	resolved := time.Unix(1_800_000_000, 0)
	const window = 2 * time.Second
	for _, row := range []struct {
		name     string
		resolved time.Time
		stored   time.Time
		window   time.Duration
		tooLate  bool
	}{
		{"stored at once", resolved, resolved, window, false},
		{"stored inside the fence", resolved, resolved.Add(roles.ForwardFenceAge - time.Second), window, false},
		{"stored past the fence, inside the window", resolved, resolved.Add(roles.ForwardFenceAge + window - time.Millisecond), window, false},
		{"stored at the fence and the window", resolved, resolved.Add(roles.ForwardFenceAge + window), window, true},
		{"stored long after", resolved, resolved.Add(2 * roles.ForwardFenceAge), window, true},
		{"a zero resolution is never too late", time.Time{}, resolved.Add(72 * time.Hour), window, false},
		{"a zero window is the fence itself", resolved, resolved.Add(roles.ForwardFenceAge), 0, true},
		{"stored before its resolution", resolved, resolved.Add(-time.Hour), window, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := roles.ForwardStoredTooLate(row.resolved, row.stored, row.window); got != row.tooLate {
				t.Errorf("ForwardStoredTooLate(%s, %s, %s) = %t, want %t",
					row.resolved.UTC().Format(time.RFC3339), row.stored.UTC().Format(time.RFC3339), row.window, got, row.tooLate)
			}
		})
	}
}

func TestAForwardTooOldToStartIsNotYetTooLateToStore(t *testing.T) {
	resolved := time.Unix(1_800_000_000, 0)
	at := resolved.Add(roles.ForwardFenceAge)
	if !roles.ResolutionTooOld(resolved, at) {
		t.Fatalf("a resolution %s old is not too old to start a forward on", roles.ForwardFenceAge)
	}
	if roles.ForwardStoredTooLate(resolved, at, time.Second) {
		t.Fatalf("a forward stored at the fence, inside a 1s window, is too late; want the window to count")
	}
}
