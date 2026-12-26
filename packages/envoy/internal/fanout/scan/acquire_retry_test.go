package scan_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
)

// One slot of an arm, its liveness read each second of a fake clock, where every attempt to
// acquire it stores its copy fence and fails, but the one at succeedAt, whose owner holds the
// slot until ownerUntil: the attempts come only at the seconds each row lists, and no hour holds
// more than 20 of them. A streak of failures waits 1, 2, 4 and 8 s, then 10 s until 120 s from
// its first failure, then 15 min; a slot another holder holds while its liveness is read, and the
// end of an owner of the replica's that held the slot for an hour, begin a new streak, whose fast
// phase runs only where the slot's last one began an hour or more before.
func TestAcquisitionRetryWaits(t *testing.T) {
	const slot = 3
	fast := []int{0, 1, 3, 7, 15, 25, 35, 45, 55, 65, 75, 85, 95, 105, 115, 125}
	for _, row := range []struct {
		name                       string
		until, heldFrom, heldUntil int
		succeedAt, ownerUntil      int
		want                       []int
	}{
		{
			name:  "three hours of failure",
			until: 3 * 3600,
			want:  append(slices.Clone(fast), 1025, 1925, 2825, 3725, 4625, 5525, 6425, 7325, 8225, 9125, 10025),
		},
		{
			name:  "another holder seen within the hour of the fast phase",
			until: 4000, heldFrom: 200, heldUntil: 300,
			want: append(slices.Clone(fast), 300, 1200, 2100, 3000, 3900),
		},
		{
			name:  "another holder seen an hour after the fast phase",
			until: 4000, heldFrom: 3700, heldUntil: 3800,
			want: append(slices.Clone(fast), 1025, 1925, 2825,
				3800, 3801, 3803, 3807, 3815, 3825, 3835, 3845, 3855, 3865, 3875, 3885, 3895, 3905, 3915, 3925),
		},
		{
			name:  "an owner of the replica held the slot for an hour",
			until: 4800, succeedAt: 1025, ownerUntil: 4625,
			want: append(slices.Clone(fast), 1025,
				4625, 4626, 4628, 4632, 4640, 4650, 4660, 4670, 4680, 4690, 4700, 4710, 4720, 4730, 4740, 4750),
		},
		{
			name:  "an owner of the replica held the slot for half an hour",
			until: 4000, succeedAt: 1025, ownerUntil: 2825,
			want: append(slices.Clone(fast), 1025, 2825, 3725),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			clk := clocktest.New(start)
			var retries scan.AcquisitionRetries
			var attempts []int
			var acquired time.Time
			owned := false
			for round := 0; round <= row.until; round++ {
				clk.Set(start.Add(time.Duration(round) * time.Second))
				now := clk.Now()
				if owned && round == row.ownerUntil {
					owned = false
					retries.OwnerEnded(slot, acquired, now)
				}
				if round >= row.heldFrom && round < row.heldUntil {
					retries.Reset(slot)
					continue
				}
				if owned || !retries.Due(slot, now) {
					continue
				}
				attempts = append(attempts, round)
				if row.succeedAt != 0 && round == row.succeedAt {
					owned, acquired = true, now
					continue
				}
				retries.Failed(slot, now)
			}
			if !slices.Equal(attempts, row.want) {
				t.Fatalf("the attempts came at %v s, want %v s", attempts, row.want)
			}
			for i, from := range attempts {
				in := 0
				for _, at := range attempts[i:] {
					if at < from+3600 {
						in++
					}
				}
				if in > 20 {
					t.Fatalf("the hour from %d s holds %d attempts, more than 20", from, in)
				}
			}
		})
	}
}
