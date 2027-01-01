package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	makeEagerly(raw, atOnce, nil, filled, nil)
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
	makeEagerly(raw, 2, nil, append(slices.Clone(filled), sound), nil)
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
