package cijobs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestPopulationCensusAndCollectionShareDurableRequestCharges(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.MaxCalls = 1
	r.batch()
	if _, err := r.engine.Census(t.Context(), r.dir, r.options.Installation, r.options.WindowEnd); err != nil {
		t.Fatal(err)
	}
	r.batch()
	s := r.state()
	if s.Pace.OwnCalls != len(r.calls) {
		t.Fatalf("saved %d charges for %d requests across commands", s.Pace.OwnCalls, len(r.calls))
	}
}
func TestAnUncleanPopulationOrCensusCannotSpendTheOldAllowance(t *testing.T) {
	t.Parallel()
	for _, population := range []bool{true, false} {
		t.Run(map[bool]string{true: "population", false: "census"}[population], func(t *testing.T) {
			r := newEngineRig(t)
			invoke := func() error {
				if population {
					_, err := r.engine.Population(t.Context(), r.dir, r.options.Installation, fixture(t, "daemon-rate-reading-own-error.log"), "0000000001", nil)
					return err
				}
				_, err := r.engine.Census(t.Context(), r.dir, r.options.Installation, r.options.WindowEnd)
				return err
			}
			if population {
				p, err := readPopulation(r.dir)
				if err != nil {
					t.Fatal(err)
				}
				p.Installations[0].Listed = false
				writeTestJSON(t, filepath.Join(r.dir, "population.json"), p)
			}
			base := r.engine.Transport
			r.engine.Transport = transportFunc(func(ctx context.Context, call string) (Answer, error) {
				_, _ = base.Get(ctx, call)
				panic("simulated process death after admission")
			})
			func() {
				defer func() {
					if recover() == nil {
						t.Error("the request was not admitted")
					}
				}()
				_ = invoke()
			}()
			before := len(r.calls)
			r.engine.Transport = base
			_ = invoke()
			if len(r.calls) != before {
				t.Fatalf("unclean command issued %d more requests before recovery pause", len(r.calls)-before)
			}
			if population {
				p, err := readPopulation(r.dir)
				if err != nil {
					t.Fatal(err)
				}
				p.Installations[0].Listed = true
				writeTestJSON(t, filepath.Join(r.dir, "population.json"), p)
			}
			r.options.MaxCalls = 1
			b := r.batch()
			if b.Calls != 0 || b.NextAt.Before(r.now.Add(time.Hour)) {
				t.Fatalf("collection bypassed command recovery %+v", b)
			}
			entries, err := os.ReadDir(r.dir)
			if err != nil {
				t.Fatal(err)
			}
			valid := false
			for _, entry := range entries {
				if entry.Name() == "ci-request-charges-"+r.options.Installation+".json" {
					raw, err := os.ReadFile(filepath.Join(r.dir, entry.Name()))
					if err != nil {
						t.Fatal(err)
					}
					valid = json.Valid(raw)
				}
			}
			if !valid {
				t.Fatal("request accounting was not persisted")
			}
		})
	}
}

func TestCleanRecoveryUsesThePodUIDRatherThanTheReusedHostname(t *testing.T) {
	// Not parallel: t.Setenv changes the pod UID read by Engine.pod.
	for _, resetAfter := range []time.Duration{20 * time.Minute, 2 * time.Hour} {
		t.Run(resetAfter.String(), func(t *testing.T) {
			t.Setenv("POD_UID", "pod-uid-a")
			r := newEngineRig(t)
			r.engine.PodID = ""
			r.options.MaxCalls = 1
			base := r.engine.Transport
			r.engine.Transport = transportFunc(func(ctx context.Context, call string) (Answer, error) {
				a, err := base.Get(ctx, call)
				a.Header.Set("X-RateLimit-Reset", strconv.FormatInt(r.now.Add(resetAfter).Unix(), 10))
				return a, err
			})
			r.batch()
			if s := r.state(); s.PodID != "pod-uid-a" {
				t.Errorf("saved pod identity %q, want POD_UID", s.PodID)
			}
			if b := r.batch(); b.Calls != 1 {
				t.Fatalf("clean same-UID resume added a wait: %+v", b)
			}
			// The hostname is unchanged; only the downward-API UID changes.
			t.Setenv("POD_UID", "pod-uid-b")
			before := len(r.calls)
			b := r.batch()
			want := r.now.Add(max(time.Hour, resetAfter))
			if b.Calls != 0 || len(r.calls) != before || b.NextAt.Before(want) {
				t.Fatalf("replacement pod bypassed recovery: %+v want no read before %s", b, want)
			}
			r.now = b.NextAt
			if b = r.batch(); b.Calls != 1 {
				t.Fatalf("replacement pod did not resume after recovery: %+v", b)
			}
		})
	}
}
