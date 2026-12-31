package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	makeEagerly(raw, atOnce, nil, filled, nil, nil)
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
	makeEagerly(raw, 2, nil, append(slices.Clone(filled), sound), nil, nil)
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

func (f *framedWaits) wait(t testing.TB, wait func()) {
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
func TestATemplateMadeBesideTheTestsFramesOnlyTheWaitOfATestThatAsksBeforeItIsMade(t *testing.T) {
	raw := eagerTestServer(t)
	waits := &framedWaits{began: make(chan struct{})}
	b := &besideTemplates{limit: time.Minute, wait: waits.wait}
	release := make(chan struct{})
	filled := Filled{Key: filledKey(t), Fill: func(context.Context, *store.Store) error {
		<-release
		return nil
	}}
	b.start(raw, 2, nil, []Filled{filled})
	awaited := make(chan struct{})
	go func() {
		defer close(awaited)
		b.await(t, filled.Key)
	}()
	if _, met := testwait.Within(waits.began, eagerMeeting); !met {
		t.Fatalf("a test that asked for the template while its Fill ran did not wait in a framed wait")
	}
	select {
	case <-awaited:
		t.Fatalf("the test that asked for the template went on before its Fill returned")
	default:
	}
	close(release)
	if _, met := testwait.Within(awaited, eagerMeeting); !met {
		t.Fatalf("the test that asked for the template still waited once it was made")
	}
	b.await(t, filled.Key)
	b.await(t, "a template no one makes beside the tests")
	if framed := waits.names(); !slices.Equal(framed, []string{t.Name()}) {
		t.Errorf("framed the waits of %q, want only the first wait of %q", framed, t.Name())
	}
	if code, late := b.end(0); code != 0 || len(late) != 0 {
		t.Errorf("the end answered code %d and %v still being made, want 0 and none", code, late)
	}
	if err := eagerError(filled); err != nil {
		t.Errorf("the template: %v", err)
	}
}

//nolint:paralleltest // making its template (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer. The package's parallel template tests wait on each, so it runs in the serial phase, before them.
func TestATemplateMadeBesideTheTestsThatFailsFailsItsAskerAndTheBinaryInItsOwnName(t *testing.T) {
	raw := eagerTestServer(t)
	b := &besideTemplates{limit: time.Minute, wait: func(_ testing.TB, wait func()) { wait() }}
	filled := Filled{Key: filledKey(t), Fill: func(context.Context, *store.Store) error {
		return errors.New("the planted failure")
	}}
	b.start(raw, 2, nil, []Filled{filled})
	asker := &fatalRecorder{TB: t}
	b.await(asker, filled.Key)
	want := fmt.Sprintf("template %q could not be made after ", filled.Key)
	if !strings.HasPrefix(asker.fatal, want) || !strings.HasSuffix(asker.fatal, "fill template database: the planted failure") {
		t.Errorf("the test that asked failed with %q, want the template's name, its time and its error", asker.fatal)
	}
	if code, late := b.end(0); code != 1 || len(late) != 0 {
		t.Errorf("the end answered code %d and %v still being made, want 1 and none", code, late)
	}
}

//nolint:paralleltest // making its template (`create database … strategy file_copy`) forces a checkpoint on the server's one checkpointer. The package's parallel template tests wait on each, so it runs in the serial phase, before them.
func TestATemplateMadeBesideTheTestsThatRunsPastItsLimitFailsItsAskerAndTheBinaryInItsOwnName(t *testing.T) {
	raw := eagerTestServer(t)
	b := &besideTemplates{limit: 200 * time.Millisecond, wait: func(_ testing.TB, wait func()) { wait() }}
	release := make(chan struct{})
	filled := Filled{Key: filledKey(t), Fill: func(context.Context, *store.Store) error {
		<-release
		return nil
	}}
	t.Cleanup(func() {
		close(release)
		if err := eagerError(filled); err != nil {
			t.Errorf("the template, once its Fill returned: %v", err)
		}
	})
	b.start(raw, 2, nil, []Filled{filled})
	asker := &fatalRecorder{TB: t}
	b.await(asker, filled.Key)
	want := fmt.Sprintf("template %q could not be made after ", filled.Key)
	if !strings.HasPrefix(asker.fatal, want) || !strings.HasSuffix(asker.fatal, "still not made 200ms after it started, the limit of a template made beside the tests") {
		t.Errorf("the test that asked failed with %q, want the template's name, its time and its limit", asker.fatal)
	}
	if code, late := b.end(0); code != 1 || !late[filled.Key] {
		t.Errorf("the end answered code %d and %v still being made, want 1 and the template", code, late)
	}
}
