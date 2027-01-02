package rolemove_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	listener = "listener"
	service  = "service"
	moving   = "moving"
	theLane  = "the lane"
	noMark   = -1
	receipt  = -2
)

type step struct {
	Action string
	Now    world
	Acts   []act
	Movers []mover
	Said   string
	Asked  question
}

type world struct {
	Setting     struct{ Loses []string }
	Note, Quiet note
	Last        byName[uint64]
	Lost, Apart bool
	Place       uint64
	MailCut     byName[cutoff]
	RoleCut     byName[[]value]
	Box         byName[[]entry]
	Ended, Read []string
	Stored      []string
	Holder      byName[holder]
}

type mover struct {
	Number            uint64
	Leaves, At, Phase string
	Carries           holder
	Over              value
}

type holder struct {
	Who   string
	Epoch uint64
}

type note struct {
	Number       uint64
	Side, Leaves string
	Started      bool
}

type cutoff struct {
	Number uint64
	Stands bool
}

type value struct {
	Number  uint64
	By, Nth int64
}

type entry struct {
	Of, At, By string
	Era, Ends  int64
}

type act struct {
	Kind, Of, Side, At string
	Cutoff             int64
	Note               uint64
}

type question struct {
	Rule, Act, Side, Record, Says string
	Note                          note
	AtLeader, Same, ByMover       bool
	Cutoff, After                 uint64
}

type byName[T any] map[string]T

func (m *byName[T]) UnmarshalJSON(raw []byte) error {
	var entries []struct {
		Key   string
		Value T
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return err
	}
	*m = make(byName[T], len(entries))
	for _, e := range entries {
		(*m)[e.Key] = e.Value
	}
	return nil
}

func decode(t *testing.T, state modelreplay.State) step {
	t.Helper()
	vars := map[string]any{"action": state.Action}
	for name, value := range state.Vars {
		vars[name[strings.LastIndex(name, ":")+1:]] = value
	}
	raw, err := json.Marshal(vars)
	if err != nil {
		t.Fatal(err)
	}
	var s step
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("state %d: %v", state.Index, err)
	}
	return s
}

func newIn[T any](is, was []T) (T, bool) {
	i := slices.IndexFunc(is, func(a T) bool {
		return !slices.ContainsFunc(was, func(b T) bool { return reflect.DeepEqual(a, b) })
	})
	if i < 0 {
		var none T
		return none, false
	}
	return is[i], true
}

func (c cutoff) standing() uint64 {
	if !c.Stands {
		return 0
	}
	return c.Number
}

func (w world) roleCutoff(side string) uint64 {
	values := w.RoleCut[side]
	if len(values) == 0 {
		return 0
	}
	return values[len(values)-1].Number
}

// keepsOne says whether one value of a cutoff of the holders stands for all that the store keeps. The model writes each of
// them only where one can be lost.
func (w world) keepsOne() bool { return !slices.Contains(w.Setting.Loses, "roles") }

func (w world) newest(side string) value {
	values := w.RoleCut[side]
	if len(values) == 0 {
		return value{}
	}
	return values[len(values)-1]
}

func (n note) facts(atLeader bool) rolelease.GroupNote {
	g := rolelease.GroupNote{Side: rolelease.Side(n.Side), Number: n.Number, Unfinished: n.Started, AtLeader: atLeader}
	if n.Side == moving {
		g.Side, g.Stopped = rolelease.Side(n.Leaves), true
	}
	return g
}

func sight(n note, atLeader bool, cutoff uint64) rolelease.GroupSight {
	return rolelease.GroupSight{Note: n.facts(atLeader), Cutoff: rolelease.Cutoff{Known: true, Number: cutoff}}
}

func (w world) goesOn(kind rolelease.Act, side string, cutoff uint64) bool {
	own, old := rolelease.Side(side), note{Number: w.Last[side], Side: side, Started: true}
	return rolelease.MayGoOn(kind, own, sight(w.Note, true, cutoff)) == rolelease.GoOnNow ||
		old.Number > 0 && rolelease.MayGoOn(kind, own, sight(old, !w.Lost, cutoff)) == rolelease.GoOnNow
}

func (w world) mayEnd(side string, e entry) bool {
	at := w.MailCut[side].standing()
	return slices.ContainsFunc([]note{w.Note, w.Quiet}, func(n note) bool {
		return rolelease.MayEndForAge(rolelease.Side(side), e.By == "mover", sight(n, false, at))
	})
}

var stored = time.Unix(1_800_000_000, 0)

const eachCutoff = 1000

func numbered(era uint64, i int) uint64 { return era*eachCutoff + uint64(i) + 1 }

func placed(before uint64, void ...string) rolelease.Place {
	if before == 0 {
		return rolelease.Place{Void: void}
	}
	return rolelease.Place{Number: before * eachCutoff, At: stored, Void: void}
}
