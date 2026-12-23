package envoyload

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
)

// The margin ladder's added sources, over a draw of every source of a 10-minute step of the
// synthetic profile at ten times on 2 partitions, each reaching partition 0's contexts alone, keep
// the profile's family mix and recipient-count histogram: each routed family's share of the
// sources is its stored rate times its share of draws with recipients, over every such family's,
// within 0.02, and each family's share of each recipient count is the profile's among its draws
// with recipients, within 0.03, each source's recipients counted by the contexts the ledger gives
// it from the plan's registrations.
func TestTheMarginLaddersAddedSourcesKeepTheProfilesFamilyMixAndRecipientCounts(t *testing.T) {
	t.Parallel()
	const partitions, contextCap = 2, 4
	data, err := os.ReadFile("testdata/profiles-native-synthetic.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pf, err := LoadProfiles(data)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := ResolveProfile(pf, "synthetic-native", "10", nil)
	if err != nil {
		t.Fatal(err)
	}
	schedule, err := BuildSchedule(profile, 20903, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	schedule = nativeSchedule(schedule)
	plan, err := planNative(&schedule, contextCap, partitions)
	if err != nil {
		t.Fatal(err)
	}
	_, _, repositories := nativeMaxima([]EffectivePhase{{Profiles: []ResolvedProfile{profile}, Margin: &marginSpec{}}}, contextCap)
	ledger := newNativeLedger(map[string][]string{workloadProject: repositories})
	for sid, contexts := range plan.contexts {
		for k, c := range contexts {
			ledger.Registered(sid, fmt.Sprint(k), c.Projects, c.Follows, NativeRegistration{})
		}
	}
	l := newMarginLadder(marginLadderConfig{sources: sourceMaker{reach: nativeReach(ledger, partitions), subjects: plan.marginSubjects()}, partitions: partitions})
	routes := l.routes()
	if len(routes) < 1000 {
		t.Fatalf("the ladder draws from %d sources, want at least 1000 for the shares to hold", len(routes))
	}
	families, counts := map[string]float64{}, map[string]map[int]float64{}
	for _, route := range routes {
		recipients := 0
		for p, n := range route.reach {
			if p != marginRaised {
				t.Fatalf("the source on %s reaches partition %d", route.subject, p)
			}
			recipients += n
		}
		family := bus.SubjectFamily(route.subject)
		families[family]++
		if counts[family] == nil {
			counts[family] = map[int]float64{}
		}
		counts[family][recipients]++
	}
	weights, total := map[string]float64{}, 0.0
	for family, rate := range profile.Axes.StoredPerSByFamily.Value {
		if !nativeRoutedFamily(family) {
			continue
		}
		for _, b := range profile.Axes.RecipientsPerMessageByFamily.Value[family] {
			if b.Recipients > 0 {
				weights[family] += rate * b.Share
			}
		}
		total += weights[family]
	}
	for family, weight := range weights {
		if got, want := families[family]/float64(len(routes)), weight/total; math.Abs(got-want) > 0.02 {
			t.Errorf("%s is %.3f of the added sources, want the profile's %.3f", family, got, want)
		}
		for _, b := range profile.Axes.RecipientsPerMessageByFamily.Value[family] {
			if b.Recipients == 0 {
				continue
			}
			got, want := counts[family][int(b.Recipients)]/families[family], b.Share*profile.Axes.StoredPerSByFamily.Value[family]/weight
			if math.Abs(got-want) > 0.03 {
				t.Errorf("%s's sources reach %g contexts in %.3f of its draws, want the profile's %.3f: %v", family, b.Recipients, got, want, counts[family])
			}
		}
	}
}

// A ladder over two partitions whose window offers 40 copies a second over both, 10 of them to
// partition 0, each copy 500 bytes: rung 0 sets o to 20 copies and 10,000 bytes a second, and rung
// k intends 20 × 1.25^k, its acts bringing partition 0's 10 to it on the subject that reaches it
// alone, two copies each. A rung that stores partition 0 under 90% of what it offered stops the
// ladder behind; one that offers under 95% of its intended rate and keeps up stops it
// driver-limited; one past neither stops at the ceiling. Each record it writes is a margin record
// of results-v1.schema.json.
func TestTheMarginLadderSetsOAtRungZeroAndStopsAtItsFirstFailingRung(t *testing.T) {
	t.Parallel()
	const secs = 2.0
	type rung struct{ offered, stored uint64 }
	for _, row := range []struct {
		name  string
		rungs []rung
		stop  string
	}{
		{"behind at rung 2", []rung{{20, 20}, {50, 50}, {62, 50}}, marginStopBehind},
		{"driver-limited at rung 1", []rung{{20, 20}, {40, 40}}, marginStopDriverLimited},
		{"at its ceiling of rung 2", []rung{{20, 20}, {50, 50}, {62, 61}}, marginStopCeiling},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			k := 0
			var published []string
			l := newMarginLadder(marginLadderConfig{
				sources: sourceMaker{
					publish: func(_ context.Context, subject string) (uint64, error) {
						published = append(published, subject)
						return uint64(len(published)), nil
					},
					reach: func(subject string) map[uint32]int {
						return map[string]map[uint32]int{"both": {0: 1, 1: 3}, "zero": {0: 2}}[subject]
					},
					subjects: []string{"both", "zero"},
				},
				offered: func(time.Time, time.Time) map[uint32]uint64 {
					return map[uint32]uint64{0: row.rungs[k].offered, 1: 60}
				},
				stored: func(context.Context, time.Time, time.Time) (map[uint32]copyTally, error) {
					return map[uint32]copyTally{0: {row.rungs[k].stored, 500 * row.rungs[k].stored}, 1: {60, 500 * 60}}, nil
				},
				partitions: 2, rung: 3 * time.Second, window: 2 * time.Second, ceiling: 2, drainBound: time.Minute,
			})
			l.record.Phase = "margin"
			from := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
			for ; k < len(row.rungs); k++ {
				acts, err := l.acts(k, 3*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				for _, act := range acts {
					if err := act.Run(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				if k == 1 && (len(acts) != 23 || acts[1].At != 133333333*time.Nanosecond) {
					t.Errorf("rung 1 adds %d sources, the second at %s, want 23 at 15 copies a second, two copies each, the second at 133.3ms", len(acts), acts[1].At)
				}
				more, err := l.end(context.Background(), k, from, from.Add(secs*time.Second))
				if err != nil {
					t.Fatal(err)
				}
				if more != (k < len(row.rungs)-1) {
					t.Fatalf("rung %d answers climb on %t: %s", k, more, workloadRaw(l.record))
				}
			}
			if l.record.OCopiesPerS == nil || *l.record.OCopiesPerS != 20 || *l.record.OBytesPerS != 10000 {
				t.Errorf("o is %v copies and %v bytes a second, want 20 and 10000", l.record.OCopiesPerS, l.record.OBytesPerS)
			}
			if l.record.Stop == nil || *l.record.Stop != row.stop {
				t.Errorf("the ladder stopped %v, want %s", l.record.Stop, row.stop)
			}
			if got := l.record.Rungs[1].IntendedCopiesPerS; got != 25 {
				t.Errorf("rung 1 intends %g copies a second, want 25", got)
			}
			for _, subject := range published {
				if subject != "zero" {
					t.Errorf("the ladder added a source on %s, which reaches partition 1", subject)
				}
			}
			schema := resultsSchema(t, "#/$defs/margin_record")
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(l.record)))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(value); err != nil {
				t.Errorf("the ladder's record is no margin record: %v\n%s", err, workloadRaw(l.record))
			}
		})
	}
}

// A run file's raise_partition is refused, naming why: on a run on the listener, with a window
// longer than its rung, a ceiling past rung 29, at a time other than the phase's start, beside a
// duration, and beside another event or a planted fault in its phase. The committed margin file
// renders.
func TestARaisePartitionEventIsRefusedOutsideItsPhaseAndBounds(t *testing.T) {
	t.Parallel()
	const margin = "runs/native/scan/margin-p4-s20903.yaml"
	const event = "        drain_bound: 10m\n"
	for _, row := range []struct {
		name, from, to, refusal string
		listener                bool
	}{
		{"on the listener", "    duration: 10m\n", "    duration: 10m\n    events:\n      - event: raise_partition\n        at: 0s\n        rung: 3m\n        window: 2m\n        drain_bound: 10m\n",
			"raise_partition is a native run's event", true},
		{"a window longer than its rung", "window: 2m", "window: 4m", "window 4m0s is longer than its rung 3m0s", false},
		{"a ceiling past rung 29", "ceiling: 29", "ceiling: 30", "ceiling 30 is past rung 29", false},
		{"at 1m", "at: 0s", "at: 1m", "at 1m0s is not 0s", false},
		{"beside a duration", "    ramp: 2m\n", "    ramp: 2m\n    duration: 90m\n", "duration are refused beside raise_partition", false},
		{"beside another event", event, event + "      - event: reconnect_all\n        at: 5m\n", "raise_partition is the one event of its phase", false},
		{"beside a fault", event, event + "    fault:\n      fault: paused_former_holder\n", "raise_partition is the one event of its phase", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, margin)
			if row.listener {
				opts = jobTestOptions(jobTestLoadRun)
			}
			if _, err := RenderJobManifest(opts); err != nil {
				t.Fatalf("the run file renders unchanged with %v", err)
			}
			changed := strings.Replace(string(opts.RunFileData), row.from, row.to, 1)
			if changed == string(opts.RunFileData) {
				t.Fatalf("the run file holds no %q", row.from)
			}
			opts.RunFileData = []byte(changed)
			if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("the run file renders: %v, want a refusal naming %q", err, row.refusal)
			}
		})
	}
}
