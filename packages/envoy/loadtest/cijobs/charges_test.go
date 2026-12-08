package cijobs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
