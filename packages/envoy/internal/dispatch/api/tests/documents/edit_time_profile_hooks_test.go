//go:build !race && testhooks

package documents_test

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

type phaseMark struct {
	at        time.Time
	allocated uint64
}

type phaseTracer struct {
	*partsTracer
	mu    sync.Mutex
	marks map[editPhase]phaseMark
}

func allocatedBytes() uint64 {
	sample := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}
	metrics.Read(sample)
	return sample[0].Value.Uint64()
}

func collections() uint64 {
	sample := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(sample)
	return sample[0].Value.Uint64()
}

func labelled(phase editPhase) {
	word, _, _ := strings.Cut(string(phase), " ")
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels("phase", word)))
}

func (p *phaseTracer) enters(phase editPhase) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, seen := p.marks[phase]; !seen {
		p.marks[phase] = phaseMark{at: time.Now(), allocated: allocatedBytes()}
	}
}

func (p *phaseTracer) label(ctx context.Context) {
	trace := p.current.Load()
	if trace == nil || ctx.Value(editRequestKey{}) != trace {
		return
	}
	trace.mu.Lock()
	phase := trace.phase
	trace.mu.Unlock()
	p.enters(phase)
	labelled(phase)
}

func (p *phaseTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.label(ctx)
	return p.partsTracer.TraceQueryStart(ctx, conn, data)
}

func (p *phaseTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	p.partsTracer.TraceQueryEnd(ctx, conn, data)
	p.label(ctx)
}

func (p *phaseTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	p.label(ctx)
	return p.partsTracer.TraceBatchStart(ctx, conn, data)
}

func (p *phaseTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	p.partsTracer.TraceBatchQuery(ctx, conn, data)
	p.label(ctx)
}

func (p *phaseTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	p.partsTracer.TraceBatchEnd(ctx, conn, data)
	p.label(ctx)
}

type phaseTime struct{ wall, database, own time.Duration }

func covered(trips []*partsTrip, from, to time.Time) (total time.Duration) {
	last := from
	for _, trip := range trips {
		if !trip.own {
			continue
		}
		began, ended := trip.began, trip.ended
		if began.Before(last) {
			began = last
		}
		if ended.After(to) {
			ended = to
		}
		if ended.After(began) {
			total += ended.Sub(began)
			last = ended
		}
	}
	return total
}

func activateSearchUpkeep(t *testing.T, database *store.Store) {
	t.Helper()
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.ForAll(upkeep.LeaseCallers()...)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, upkeep.Config{Leases: leases})
	}()
	testwait.Eventually(t, "the search upkeep to activate", func() bool {
		gate, err := upkeep.ReadGate(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return gate.On
	})
	cancel()
	testwait.Receive(t, "the search upkeep to stop", done)
	var switched bool
	if err := database.Pool.QueryRow(t.Context(), `select public.search_upkeep_has_switched()`).Scan(&switched); err != nil || !switched {
		t.Fatalf("the search upkeep has switched: %t, %v", switched, err)
	}
}

type gapKey struct {
	phase  editPhase
	number int
	before string
}

//nolint:paralleltest // it times the work of the whole process.
func TestTheProfileOfAnEdit(t *testing.T) {
	file := os.Getenv(givenFileEnv)
	if file == "" {
		t.Skip("no given document")
	}
	text, err := os.ReadFile(file) //nolint:gosec // G304: the file that the caller names.
	if err != nil {
		t.Fatal(err)
	}
	rounds, err := strconv.Atoi(cmp.Or(os.Getenv("EDIT_TIME_ROUNDS"), "20"))
	if err != nil {
		t.Fatal(err)
	}
	filled := givenDocumentOf(t, "profile", "", withoutTypedBlocks(string(text)))
	for _, words := range []bool{false, true} {
		name := map[bool]string{false: "without-words", true: "with-words"}[words]
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.OpenFilled(t, filled)
			activateSearchUpkeep(t, database)
			tracer := &editTracer{}
			recorder := &phaseTracer{partsTracer: &partsTracer{editTracer: tracer}, marks: map[editPhase]phaseMark{}}
			rig := newEditRigOn(newEditServer(t, database, recorder), newEditServer(t, database, nil), tracer)
			warmUp(t, rig, rig.named(t, warmUpDocument))
			given := rig.given(t)
			tree := treeOf(t, decodedState(t, rig.stored(t, given)))
			places := manyPlaces(markdownOf(t, tree), tree, partsEdits, 1)
			if len(places) < partsEdits {
				t.Fatalf("the document has %d places, want %d", len(places), partsEdits)
			}
			if !words {
				if _, err := database.Pool.Exec(ctx, "create or replace function artifact_versions_search() returns trigger language plpgsql as $$ begin new.search := ''::tsvector; return new; end $$"); err != nil {
					t.Fatalf("leave the words out of a save: %v", err)
				}
			}
			if _, err := database.Pool.Exec(ctx, "vacuum (analyze)"); err != nil {
				t.Fatal(err)
			}
			rig.edit(t, given, editRequest{ops: []model.EditOp{{Op: "replace", Find: places[0].phrase, With: places[0].phrase + " first"}}})

			phases := []editPhase{beforeTheLock, underTheLock, afterTheCommit}
			timesOf := func(kind string, rounds int) {
				times := map[editPhase][]phaseTime{}
				allocated := map[editPhase][]time.Duration{}
				gaps, order := map[gapKey][]time.Duration{}, []gapKey{}
				var holds, requests []time.Duration
				cycles := collections()
				for round := range rounds {
					for index, place := range places {
						recorder.take()
						recorder.mu.Lock()
						clear(recorder.marks)
						recorder.mu.Unlock()
						began := time.Now()
						recorder.enters(beforeTheLock)
						labelled(beforeTheLock)
						timed := rig.edit(t, given, editRequest{ops: []model.EditOp{{Op: "replace", Find: place.phrase, With: place.phrase + " again"}}})
						pprof.SetGoroutineLabels(context.Background())
						ended, allocatedAll := time.Now(), allocatedBytes()
						trips := recorder.take()
						holds, requests = append(holds, timed.hold), append(requests, timed.request)
						borders := []time.Time{began, timed.granted, timed.granted.Add(timed.hold), ended}
						recorder.mu.Lock()
						bytes := []uint64{recorder.marks[beforeTheLock].allocated, recorder.marks[underTheLock].allocated, recorder.marks[afterTheCommit].allocated, allocatedAll}
						recorder.mu.Unlock()
						for number, phase := range phases {
							wall := borders[number+1].Sub(borders[number])
							inside := covered(trips, borders[number], borders[number+1])
							times[phase] = append(times[phase], phaseTime{wall: wall, database: inside, own: wall - inside})
							allocated[phase] = append(allocated[phase], time.Duration(bytes[number+1]-bytes[number]))
						}
						number, last := 0, began
						for _, trip := range trips {
							if !trip.own || len(trip.statements) == 0 {
								continue
							}
							number++
							key := gapKey{phase: trip.phase, number: number, before: oneLine(trip.statements[0].sql, 110)}
							if gaps[key] == nil {
								order = append(order, key)
							}
							if gap := trip.began.Sub(last); gap > 0 {
								gaps[key] = append(gaps[key], gap)
							} else {
								gaps[key] = append(gaps[key], 0)
							}
							if trip.ended.After(last) {
								last = trip.ended
							}
						}
						if round == rounds-1 && index == len(places)-1 && kind == "plain" {
							printTrips(name, timed, trips)
						}
					}
				}
				edits := rounds * len(places)
				fmt.Printf("PROFILE-EDIT words=%t kind=%s edits=%d request=%.1f lock=%.1f collections=%.2f\n", words, kind, edits, medianMS(requests), medianMS(holds), float64(collections()-cycles)/float64(edits))
				tenth := max(1, edits/10)
				fmt.Printf("PROFILE-DRIFT words=%t kind=%s lock-of-the-first-tenth=%.1f lock-of-the-last-tenth=%.1f\n", words, kind, medianMS(holds[:tenth]), medianMS(holds[len(holds)-tenth:]))
				for _, phase := range phases {
					var wall, inside, own []time.Duration
					var ownAll time.Duration
					for _, one := range times[phase] {
						wall, inside, own = append(wall, one.wall), append(inside, one.database), append(own, one.own)
						ownAll += one.own
					}
					fmt.Printf("PROFILE-PHASE words=%t kind=%s phase=%q wall=%.1f database=%.1f own=%.1f own-mean=%.1f allocated-MB=%.1f\n", words, kind, phase,
						medianMS(wall), medianMS(inside), medianMS(own), ms(ownAll)/float64(edits), float64(slices.Sorted(slices.Values(allocated[phase]))[edits/2])/1e6)
				}
				if kind != "profiled" {
					return
				}
				for _, key := range order {
					if median := medianMS(gaps[key]); len(gaps[key]) >= edits/2 && median >= 0.3 {
						fmt.Printf("PROFILE-GAP words=%t phase=%q n=%d edits=%d own-before=%.1f next=%q\n", words, key.phase, key.number, len(gaps[key]), median, key.before)
					}
				}
			}
			timesOf("plain", 2)
			runtime.GC()
			profile, err := os.Create(filepath.Join(os.Getenv(editTimeProfileEnv), name+".pb.gz"))
			if err != nil {
				t.Fatalf("make the profile: %v", err)
			}
			defer profile.Close()
			if err := pprof.StartCPUProfile(profile); err != nil {
				t.Fatalf("start the profile: %v", err)
			}
			timesOf("profiled", rounds)
			pprof.StopCPUProfile()
			fmt.Printf("PROFILE-DONE words=%t edits=%d\n", words, rounds*len(places))
		})
	}
}
