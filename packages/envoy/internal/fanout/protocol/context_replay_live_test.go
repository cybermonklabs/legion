//go:build natslive

package protocol

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func replayCore(t *testing.T) (*Partition, ContextKey, ContextKey, ContextKey) {
	t.Helper()
	target := ContextKey{Session: "ses_replay", Context: strings.Repeat("1", 64)}
	sibling := ContextKey{Session: target.Session, Context: strings.Repeat("2", 64)}
	counting := ContextKey{Session: target.Session, Context: strings.Repeat("3", 64)}
	state := State{
		Applied:   Position{StreamID: "notifications", Seq: 100},
		Contexts:  map[ContextKey]ContextState{},
		Presence:  map[string]time.Time{target.Session: time.Unix(10, 0), "ses_other": time.Unix(20, 0)},
		Authority: map[string]listenerwire.FanoutAuthorityState{"P01": {Project: "P01", Keys: []string{"acme.repo"}, PassSeq: new(uint64(8))}},
		Cut:       &Position{StreamID: "notifications", Seq: 3},
		LastPass:  &Pass{Seq: 9, At: time.Unix(30, 0), Control: "control", Notifications: "notifications"},
	}
	for i, key := range []ContextKey{target, sibling, counting} {
		state.Contexts[key] = ContextState{
			Status: listenerwire.FanoutContextStatusRegistered, Change: strings.Repeat("a", 32), Cut: 2,
			Revision: uint64(i + 1), Epoch: 1, Parts: 1,
			Scope:  Scope{Scope: native.ProjectScopePerson, Projects: []string{"P01"}},
			Topics: []string{"notifications.team.alpha"}, Accepted: []string{"accepted"}, Follows: []string{"followed"},
		}
	}
	p, err := New(Config{Partitions: 1, ScopePermits: native.ScopePermits}, state)
	if err != nil {
		t.Fatal(err)
	}
	return p, target, sibling, counting
}

func TestAContextReplayCopiesOnlyItsContextAndClonesItsCheckpointInputs(t *testing.T) {
	p, key, _, _ := replayCore(t)
	before := p.State()
	applied := Position{StreamID: "notifications", Seq: 10}
	replay, err := p.ForkContext(key, applied)
	if err != nil {
		t.Fatal(err)
	}
	got := replay.State()
	if got.Applied != applied || len(got.Contexts) != 1 || !reflect.DeepEqual(got.Contexts[key], before.Contexts[key]) ||
		len(got.Presence) != 1 || got.Presence[key.Session] != before.Presence[key.Session] || got.LastPass != nil ||
		!reflect.DeepEqual(got.Authority, before.Authority) || !reflect.DeepEqual(got.Cut, before.Cut) {
		t.Fatalf("context replay starts with %+v; want only %v at %+v, its presence, authority and cut, and no pass", got, key, applied)
	}
	result, err := replay.Step(Source{StreamID: "notifications", Seq: 11, Subject: "notifications.team.alpha", StoredAt: time.Unix(31, 0)})
	if err != nil {
		t.Fatal(err)
	}
	copies := 0
	for _, write := range result.Writes {
		if write.Kind != WriteCopy {
			continue
		}
		copies++
		if write.Session != key.Session || write.Context != key.Context || !slices.Equal(write.SessionContexts, []string{key.Context}) {
			t.Fatalf("scoped replay emitted a sibling copy or stamp: %+v", write)
		}
	}
	if copies != 1 {
		t.Fatalf("scoped replay emitted %d copies; want one", copies)
	}
	replay.state.Contexts[key].Topics[0] = "notifications.team.changed"
	replay.state.Authority["P01"].Keys[0] = "changed"
	*replay.state.Authority["P01"].PassSeq = 99
	replay.state.Cut.Seq = 99
	replay.Presence(key.Session, time.Unix(40, 0))
	if !reflect.DeepEqual(p.State(), before) {
		t.Fatalf("scoped replay changed its parent's checkpoint: %+v; want %+v", p.State(), before)
	}
}

func TestJoiningAContextReplayPreservesSiblingAbsenceAndRetirementDebt(t *testing.T) {
	p, key, sibling, counting := replayCore(t)
	for k, absence := range map[ContextKey]time.Duration{sibling: 71 * time.Hour, counting: 69 * time.Hour} {
		st := p.state.Contexts[k]
		st.Absence = absence
		p.state.Contexts[k] = st
	}
	at := time.Unix(100, 0)
	p.PresenceTailRead()
	p.Tick(at)
	p.Tick(at.Add(2 * time.Hour))
	if !p.RetirementOwed(sibling.Session, sibling.Context, 2) {
		t.Fatal("the sibling owes no retirement before the replay")
	}
	before := p.State()
	replay, err := p.ForkContext(key, Position{StreamID: "notifications", Seq: 10})
	if err != nil {
		t.Fatal(err)
	}
	replay.PresenceTailRead()
	replay.Tick(at)
	replay.Tick(at.Add(72 * time.Hour))
	replayed := replay.State().Contexts[key]
	p.JoinContext(key, replay)
	want := before.Clone()
	want.Contexts[key] = replayed
	if !reflect.DeepEqual(p.State(), want) || !p.RetirementOwed(sibling.Session, sibling.Context, 2) || !p.RetirementOwed(key.Session, key.Context, 1) {
		t.Fatalf("joining one context changed sibling or partition state, or lost retirement debt: %+v; want %+v", p.State(), want)
	}
	requests := p.Tick(at.Add(3 * time.Hour))
	if len(requests) != 1 || requests[0].Context != counting.Context || requests[0].Revision != 3 {
		t.Fatalf("the next tick owes %+v; want only the counting sibling's first retirement", requests)
	}
}

func TestJoiningAReplayWithoutItsTargetDeletesOnlyThatContext(t *testing.T) {
	p, key, sibling, _ := replayCore(t)
	at := time.Unix(100, 0)
	p.PresenceTailRead()
	p.Tick(at)
	p.Tick(at.Add(72 * time.Hour))
	before := p.State()
	replay, err := p.ForkContext(key, Position{StreamID: "notifications", Seq: 10})
	if err != nil {
		t.Fatal(err)
	}
	replay.ForgetContext(key)
	p.JoinContext(key, replay)
	delete(before.Contexts, key)
	if !reflect.DeepEqual(p.State(), before) || !p.RetirementOwed(sibling.Session, sibling.Context, 2) || p.RetirementOwed(key.Session, key.Context, 1) {
		t.Fatalf("joining a missing target changed another context or kept its retirement: %+v; want %+v", p.State(), before)
	}
	if _, ok := p.marks[key]; ok {
		t.Fatal("joining a missing target kept its absence mark")
	}
	missing := ContextKey{Session: key.Session, Context: strings.Repeat("f", 64)}
	empty, err := p.ForkContext(missing, Position{StreamID: "notifications", Seq: 10})
	if err != nil || len(empty.State().Contexts) != 0 {
		t.Fatalf("fork of a missing target = %+v, %v; want no contexts", empty, err)
	}
}
