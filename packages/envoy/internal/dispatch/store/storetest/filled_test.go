package storetest

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var filledRuns atomic.Int64

func filledKey(t *testing.T) string {
	return fmt.Sprintf("%s #%d", t.Name(), filledRuns.Add(1))
}

func eagerTestServer(t *testing.T) string {
	t.Helper()
	SkipWithoutDatabase(t)
	raw, _, err := serverFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

//nolint:paralleltest // making its templates (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer for each. The package's parallel template tests wait on each, so it runs in the serial phase, before them.
func TestEagerTemplatesAreMadeBesideEachOtherUpToTheBound(t *testing.T) {
	const atOnce = 2
	raw := eagerTestServer(t)
	var mu sync.Mutex
	filling, most := 0, 0
	beside := make(chan struct{})
	heldBack := sync.OnceValue(func() error {
		return testwait.InHelper("fill", "the template past the bound to wait for a slot, or to be filled beside the others", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return most > atOnce || len(goroutinetest.ParkedIn("chan send", "storetest.makeEagerly.")) > 0
		})
	})
	fill := func(context.Context, *store.Store) error {
		mu.Lock()
		filling++
		if filling == atOnce && most < atOnce {
			close(beside)
		}
		most = max(most, filling)
		mu.Unlock()
		defer func() {
			mu.Lock()
			filling--
			mu.Unlock()
		}()
		if _, met := testwait.Within(beside, eagerMeeting); !met {
			return errors.New("no other template was being filled beside it")
		}
		return heldBack()
	}
	var filled []Filled
	for range atOnce + 1 {
		filled = append(filled, Filled{Key: filledKey(t), Fill: fill})
	}
	makeEagerly(raw, atOnce, nil, filled, madeBeforeTests)
	for _, each := range filled {
		if err := eagerError(each); err != nil {
			t.Errorf("template %q: %v", each.Key, err)
		}
	}
	if most != atOnce {
		t.Errorf("at most %d templates were being filled at once, want %d", most, atOnce)
	}
}

//nolint:paralleltest // making its templates (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer for each. The package's parallel template tests wait on each, so it runs in the serial phase, before them.
func TestAnEagerTemplateThatFailsKeepsItsOwnErrorAndTheOnesThatStandOnItHoldNoSlot(t *testing.T) {
	raw := eagerTestServer(t)
	soundFilling := make(chan struct{})
	base := Filled{Key: filledKey(t), Fill: func(context.Context, *store.Store) error {
		if _, met := testwait.Within(soundFilling, eagerMeeting); !met {
			return errors.New("no other template was being filled beside the one that fails")
		}
		return errors.New("the base's own failure")
	}}
	sound := Filled{Key: filledKey(t), Fill: func(context.Context, *store.Store) error {
		close(soundFilling)
		return nil
	}}
	filled := []Filled{base}
	var fills atomic.Int64
	for range 20 {
		filled = append(filled, Filled{Key: filledKey(t), From: &base, Fill: func(context.Context, *store.Store) error {
			fills.Add(1)
			return nil
		}})
	}
	makeEagerly(raw, 2, nil, append(slices.Clone(filled), sound), madeBeforeTests)
	const own = "fill template database: the base's own failure"
	if err := eagerError(base); err == nil || err.Error() != own {
		t.Errorf("the template that fails answers the error %v, want %q", err, own)
	}
	for _, each := range filled[1:] {
		if err, want := eagerError(each), fmt.Sprintf("prepare the template it copies, %q: %s", base.Key, own); err == nil || err.Error() != want {
			t.Errorf("a template that stands on it answers the error %v, want %q", err, want)
		}
	}
	if err := eagerError(sound); err != nil {
		t.Errorf("the template beside it: %v", err)
	}
	if ran := fills.Load(); ran != 0 {
		t.Errorf("%d Fills ran on the template that could not be made", ran)
	}
}

const eagerMeeting = 10 * time.Second

func eagerError(filled Filled) error {
	end, bounded := testwait.MainGiveUpAt()
	_, err := makeFilled(filled, end, bounded)
	return err
}

type framedWaits struct {
	mu     sync.Mutex
	framed []string
	began  chan struct{}
}

func (f *framedWaits) wait(t *testing.T, wait func()) {
	f.mu.Lock()
	f.framed = append(f.framed, t.Name())
	if len(f.framed) == 1 {
		close(f.began)
	}
	f.mu.Unlock()
	wait()
}

func (f *framedWaits) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.framed)
}

type fatalRecorder struct {
	testing.TB
	fatal string
}

func (f *fatalRecorder) Helper() {}

func (f *fatalRecorder) Fatal(args ...any) { f.fatal = fmt.Sprint(args...) }

//nolint:paralleltest // making its template (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer. The package's parallel template tests wait on each, so it runs in the serial phase, before them.
func TestATemplateMadeBesideTheTestsStartsAtTheFirstAskAndFramesOnlyTheWaitForIt(t *testing.T) {
	raw := eagerTestServer(t)
	for _, kind := range []struct {
		name   string
		beside func(key string, build func() error) ([]From, []Filled)
	}{
		{"filled", func(key string, build func() error) ([]From, []Filled) {
			return nil, []Filled{{Key: key, Fill: func(context.Context, *store.Store) error { return build() }}}
		}},
		{"from", func(key string, build func() error) ([]From, []Filled) {
			return []From{{Key: key, Migrate: func(string) error { return build() }}}, nil
		}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			waits := &framedWaits{began: make(chan struct{})}
			b := &besideTemplates{limit: time.Minute, wait: waits.wait}
			started, release := make(chan struct{}), make(chan struct{})
			key := filledKey(t)
			from, filled := kind.beside(key, func() error {
				close(started)
				<-release
				return nil
			})
			b.prepare(raw, 2, from, filled)
			if _, met := testwait.Within(started, time.Second); met {
				t.Fatalf("the template was started before any test asked for it")
			}
			awaited := make(chan struct{})
			go func() {
				defer close(awaited)
				b.await(t, key)
			}()
			if _, met := testwait.Within(waits.began, eagerMeeting); !met {
				t.Fatalf("a test that asked for the template while it was being made did not wait in a framed wait")
			}
			select {
			case <-awaited:
				t.Fatalf("the test that asked for the template went on before it was made")
			default:
			}
			close(release)
			if _, met := testwait.Within(awaited, eagerMeeting); !met {
				t.Fatalf("the test that asked for the template still waited once it was made")
			}
			b.await(t, key)
			b.await(t, "a template no one makes beside the tests")
			if framed := waits.names(); !slices.Equal(framed, []string{t.Name()}) {
				t.Errorf("framed the waits of %q, want only the first wait of %q", framed, t.Name())
			}
			if code := b.end(0); code != 0 {
				t.Errorf("the end answered code %d, want 0", code)
			}
			if err := templateEntry(key).err; err != nil {
				t.Errorf("the template: %v", err)
			}
		})
	}
}

//nolint:paralleltest // making its template (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer. The package's parallel template tests wait on each, so it runs in the serial phase, before them.
func TestATemplateMadeBesideTheTestsThatFailsFailsItsAskerAndTheBinaryInItsOwnName(t *testing.T) {
	raw := eagerTestServer(t)
	b := &besideTemplates{limit: time.Minute, wait: func(_ *testing.T, wait func()) { wait() }}
	filled := Filled{Key: filledKey(t), Fill: func(context.Context, *store.Store) error {
		return errors.New("the planted failure")
	}}
	b.prepare(raw, 2, nil, []Filled{filled})
	asker := &fatalRecorder{TB: t}
	b.await(asker, filled.Key)
	want := fmt.Sprintf("template %q could not be made after ", filled.Key)
	if !strings.HasPrefix(asker.fatal, want) || !strings.HasSuffix(asker.fatal, "fill template database: the planted failure") {
		t.Errorf("the test that asked failed with %q, want the template's name, its time and its error", asker.fatal)
	}
	if code := b.end(0); code != 1 {
		t.Errorf("the end answered code %d, want 1", code)
	}
}

//nolint:paralleltest // making its template (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer. The package's parallel template tests wait on each, so it runs in the serial phase, before them.
func TestATemplateMadeBesideTheTestsThatRunsPastItsLimitFailsItsAskerAndTheBinaryInItsOwnName(t *testing.T) {
	raw := eagerTestServer(t)
	b := &besideTemplates{limit: 200 * time.Millisecond, wait: func(_ *testing.T, wait func()) { wait() }}
	release := make(chan struct{})
	filled := Filled{Key: filledKey(t), Fill: func(context.Context, *store.Store) error {
		<-release
		return nil
	}}
	standing := Filled{Key: filledKey(t), From: &filled, Fill: func(context.Context, *store.Store) error { return nil }}
	t.Cleanup(func() {
		close(release)
		if err := eagerError(filled); err != nil {
			t.Errorf("the template, once its Fill returned: %v", err)
		}
		if !templateEntry(filled.Key).ended.Load() {
			t.Errorf("the template counts as still being made once its Fill returned, so Run would leave it on the server")
		}
	})
	b.prepare(raw, 2, nil, []Filled{filled, standing})
	asker := &fatalRecorder{TB: t}
	b.await(asker, filled.Key)
	want := fmt.Sprintf("template %q could not be made after ", filled.Key)
	if !strings.HasPrefix(asker.fatal, want) || !strings.HasSuffix(asker.fatal, "still not made 200ms after it started, the limit of a template made beside the tests") {
		t.Errorf("the test that asked failed with %q, want the template's name, its time and its limit", asker.fatal)
	}
	stands := &fatalRecorder{TB: t}
	b.await(stands, standing.Key)
	if !strings.HasPrefix(stands.fatal, fmt.Sprintf("template %q could not be made after ", standing.Key)) ||
		!strings.HasSuffix(stands.fatal, ": prepare the template it copies: "+asker.fatal) {
		t.Errorf("the test that asked for the template that stands on it failed with %q, want its name and the error %q of the one it copies", stands.fatal, asker.fatal)
	}
	if code := b.end(0); code != 1 {
		t.Errorf("the end answered code %d, want 1", code)
	}
	if templateEntry(filled.Key).ended.Load() {
		t.Errorf("the template counts as made while its Fill still runs, so Run would drop it")
	}
}

func TestATemplateMadeBesideTheTestsIsGivenUpWhenTheBinarysWaitsGiveUp(t *testing.T) {
	t.Parallel()
	b := &besideTemplates{limit: time.Minute, giveUp: time.Now(), bounded: true}
	release := make(chan struct{})
	defer close(release)
	const key = "a template started at the give-up"
	b.made(key, func() error {
		<-release
		return nil
	})
	if err := b.failure(key); err == nil || !strings.HasSuffix(err.Error(), "still not made 0s after it started, when the binary's waits give up") {
		t.Errorf("the template failed with %v, want that it was not made when the binary's waits gave up", err)
	}
}

func TestATemplateMadeBesideTheTestsThatNoTestAsksForIsNeverMade(t *testing.T) {
	t.Parallel()
	b := &besideTemplates{limit: time.Minute}
	var fills atomic.Int64
	b.prepare("", 2, nil, []Filled{{Key: "a template no test asks for", Fill: func(context.Context, *store.Store) error {
		fills.Add(1)
		return nil
	}}})
	if code := b.end(0); code != 0 {
		t.Errorf("the end answered code %d, want 0", code)
	}
	if ran := fills.Load(); ran != 0 {
		t.Errorf("the Fill of a template no test asked for ran %d times, want none", ran)
	}
}

type stoppingRecorder struct {
	*testing.T
	fatal string
}

func (s *stoppingRecorder) Helper() {}

func (s *stoppingRecorder) Fatalf(format string, args ...any) {
	s.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func besideFor(t *testing.T, limit time.Duration, wait func(*testing.T, func())) {
	t.Helper()
	savedLimit, savedWait := templatesBeside.limit, templatesBeside.wait
	templatesBeside.limit, templatesBeside.wait = limit, wait
	t.Cleanup(func() { templatesBeside.limit, templatesBeside.wait = savedLimit, savedWait })
}

//nolint:paralleltest // it swaps the package's templatesBeside for one that records its framed waits, and making its template (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer, so it runs in the serial phase, before the parallel template tests.
func TestABuiltMadeOutsideTheCaseCapIsMadeOnceInsideTheWaitOfEachTestThatAsks(t *testing.T) {
	ready(t)
	waits := &framedWaits{began: make(chan struct{})}
	besideFor(t, time.Minute, waits.wait)
	started, release := make(chan struct{}), make(chan struct{})
	var releasing sync.Once
	free := func() { releasing.Do(func() { close(release) }) }
	var builds atomic.Int64
	var framedAtStart []string
	built := Built{Key: filledKey(t), From: Template1, Build: func(ctx context.Context, databaseURL string) error {
		builds.Add(1)
		framedAtStart = waits.names()
		close(started)
		<-release
		return execOnBuild(ctx, databaseURL, "create table made_outside_the_case_cap (n integer)")
	}}
	var askers sync.WaitGroup
	t.Cleanup(func() {
		free()
		joined := make(chan struct{})
		go func() {
			askers.Wait()
			close(joined)
		}()
		if _, met := testwait.Within(joined, eagerMeeting); !met {
			t.Errorf("a test that asked for the template still ran %s after its Build was let go", eagerMeeting)
			<-joined
		}
	})
	opened := make(chan *store.Store, 2)
	ask := func() { askers.Go(func() { opened <- OpenBuiltBeside(t, built) }) }
	ask()
	if _, met := testwait.Within(started, eagerMeeting); !met {
		t.Fatalf("the first test that asked did not start to make the template")
	}
	if !slices.Equal(framedAtStart, []string{t.Name()}) {
		t.Errorf("the Build began inside the framed waits of %q, want inside the first asker's alone, %q", framedAtStart, t.Name())
	}
	ask()
	testwait.Eventually(t, "the second test that asked waits in a framed wait while the first makes the template", func() bool {
		return len(waits.names()) == 2
	})
	if len(opened) > 0 {
		t.Errorf("a test that asked had its clone before the template was made")
	}
	free()
	for range 2 {
		clone, met := testwait.Within(opened, eagerMeeting)
		if !met {
			t.Fatalf("a test that asked had no clone %s after the Build was let go", eagerMeeting)
		}
		var table bool
		if err := clone.Pool.QueryRow(t.Context(), "select to_regclass('made_outside_the_case_cap') is not null").Scan(&table); err != nil || !table {
			t.Errorf("a clone holds the Build's table: %t, %v; want it", table, err)
		}
	}
	if got := builds.Load(); got != 1 {
		t.Errorf("the Build ran %d times for the two tests that asked, want 1", got)
	}
}

//nolint:paralleltest // it swaps the package's templatesBeside for one with a limit of 200 ms, and making its template (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer, so it runs in the serial phase, before the parallel template tests.
func TestABuiltMadeOutsideTheCaseCapPastItsLimitFailsItsAskerInItsOwnName(t *testing.T) {
	ready(t)
	besideFor(t, 200*time.Millisecond, func(_ *testing.T, wait func()) { wait() })
	built := Built{Key: filledKey(t), From: Template1, Build: func(context.Context, string) error {
		ran := time.NewTimer(time.Second)
		defer ran.Stop()
		<-ran.C
		return nil
	}}
	asker := &stoppingRecorder{T: t}
	stopped := make(chan struct{})
	t.Cleanup(func() { <-stopped })
	go func() {
		defer close(stopped)
		OpenBuiltBeside(asker, built)
	}()
	if _, met := testwait.Within(stopped, eagerMeeting); !met {
		t.Fatalf("the test that asked did not end %s after it asked", eagerMeeting)
	}
	want := fmt.Sprintf("prepare template database %q: made or waited for in ", built.Key)
	const limit = ", past 200ms, the limit of a template made outside the case cap"
	if !strings.HasPrefix(asker.fatal, want) || !strings.HasSuffix(asker.fatal, limit) {
		t.Errorf("the test whose make ran a second failed with %q, want the template's name, its time and %q", asker.fatal, limit)
	}
	OpenBuiltBeside(t, built)
}

//nolint:paralleltest // making its templates (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer for each. The package's parallel template tests wait on each, so it runs in the serial phase, before them.
func TestAFillsSessionThatNoPoolClosedHasAMomentToEnd(t *testing.T) {
	eagerTestServer(t)
	connecting := func(then func(*pgx.Conn)) Filled {
		return Filled{Key: filledKey(t), Fill: func(ctx context.Context, database *store.Store) error {
			connection, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
			if err != nil {
				return err
			}
			then(connection)
			return nil
		}}
	}
	ending := connecting(func(connection *pgx.Conn) {
		time.AfterFunc(time.Second, func() { _ = connection.Close(context.Background()) })
	})
	if err := eagerError(ending); err != nil {
		t.Errorf("a Fill whose session ends a second after it returned: %v", err)
	}
	left := connecting(func(connection *pgx.Conn) {
		t.Cleanup(func() { _ = connection.Close(context.Background()) })
	})
	want := fmt.Sprintf("fill template database: the Fill of Filled %q returned with 1 session(s) still connected to its template ", left.Key)
	if err := eagerError(left); err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("a Fill that leaves a session open answers the error %v, want it to start with %q", err, want)
	}
}
