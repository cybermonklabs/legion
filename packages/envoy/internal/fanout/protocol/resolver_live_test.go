//go:build natslive

package protocol_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	resolvedSession = "ses_a"
	resolvedAlpha   = "notifications.team.alpha"
	resolvedBeta    = "notifications.team.beta"
)

func resolvedPair(t *testing.T, row, seq uint64) *listenerwire.CatchupResolutionResult {
	t.Helper()
	return &listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionPair, Row: row, Pair: &native.ContextRetirementPair{Seq: seq, Stream: registrationStream(t, streamA)}}
}

func copiedContexts(writes []protocol.Write) (contexts []string, stamps [][]string) {
	for _, w := range writesOf(writes, protocol.WriteCopy) {
		contexts = append(contexts, w.Context)
		stamps = append(stamps, w.SessionContexts)
	}
	return contexts, stamps
}

// A registration's resolved pair, not the raw registration_seq its head holds, puts it in force.
// The second context's first head the partition decides, at 20, holds a birth pair at 40, which
// a replaced identity of ENVOY_NOTIFICATIONS stored, and the resolver gives the pair at 15. A
// source at 25 is copied to both contexts and each copy names both; the registration marker names
// the pair at 15; and a rebuild's follow state at 17 takes the head at 20 as the registration in
// force there, while at 12, before the pair, the second context was not registered.
func TestEligibilityCopyStampsAndRebuildUseTheResolversPair(t *testing.T) {
	p := onePartition(t, protocol.Config{})
	first := newContext(t, resolvedSession, ctxID(1), scope("INFRA"))
	second := newContext(t, resolvedSession, ctxID(2), scope("INFRA"))
	step(t, p, first.register(10, resolvedAlpha))
	second.register(5, resolvedAlpha)
	moved := second.confirm(20, 40)
	moved.Context.Resolution = resolvedPair(t, 1, 15)
	both := []string{ctxID(1), ctxID(2)}

	marked := step(t, p, moved)
	markers := writesOf(marked.Writes, protocol.WriteMarker)
	if len(markers) != 1 || markers[0].Marker != native.MarkerRegistration || markers[0].Source != (protocol.Position{StreamID: streamA, Seq: 15}) {
		t.Fatalf("the head at 20 owes the markers %+v, want one registration marker naming the resolved pair %s:15", markers, streamA)
	}

	contexts, stamps := copiedContexts(step(t, p, source(25, resolvedAlpha, at(25))).Writes)
	if !slices.Equal(contexts, both) {
		t.Fatalf("the source at 25 is copied to %q, want both contexts, the second registered from its pair at 15", contexts)
	}
	for i, stamp := range stamps {
		if !slices.Equal(stamp, both) {
			t.Errorf("the copy to %s names %q, want both contexts", contexts[i], stamp)
		}
	}

	for _, row := range []struct {
		at   uint64
		want []string
	}{
		{at: 17, want: both},
		{at: 12, want: []string{ctxID(1)}},
	} {
		result, err := p.DecideAt(source(row.at, resolvedAlpha, at(int(row.at))), []protocol.Source{moved})
		if err != nil {
			t.Fatalf("DecideAt(%d): %v", row.at, err)
		}
		contexts, stamps := copiedContexts(result.Writes)
		if !slices.Equal(contexts, row.want) {
			t.Errorf("a rebuild copies the source at %d to %q, want %q", row.at, contexts, row.want)
		}
		for i, stamp := range stamps {
			if !slices.Equal(stamp, row.want) {
				t.Errorf("a rebuild's copy at %d to %s names %q, want %q", row.at, contexts[i], stamp, row.want)
			}
		}
	}
}

// A head that repeats the registration in force, whose resolution moves the registration's pair
// from 10 to 40, appends a registration marker at 40, and the context takes copies from there: a
// source at 35 is copied nowhere and one at 45 is. A later head that resolves to the same pair
// appends no second marker.
func TestAMarkerAtANewPairStartsTheContextAtThatPair(t *testing.T) {
	p := onePartition(t, protocol.Config{})
	c := newContext(t, resolvedSession, ctxID(1), scope("INFRA"))
	step(t, p, c.register(10, resolvedAlpha))
	moved := c.confirm(30, 10)
	moved.Context.Resolution = resolvedPair(t, 3, 40)

	markers := writesOf(step(t, p, moved).Writes, protocol.WriteMarker)
	if len(markers) != 1 || markers[0].Marker != native.MarkerRegistration || markers[0].Context != ctxID(1) ||
		markers[0].Source != (protocol.Position{StreamID: streamA, Seq: 40}) {
		t.Fatalf("the head at 30 owes the markers %+v, want one registration marker naming the new pair %s:40", markers, streamA)
	}
	if contexts, _ := copiedContexts(step(t, p, source(35, resolvedAlpha, at(35))).Writes); len(contexts) != 0 {
		t.Errorf("the source at 35, before the new pair, is copied to %q, want nowhere", contexts)
	}
	if contexts, _ := copiedContexts(step(t, p, source(45, resolvedAlpha, at(45))).Writes); !slices.Equal(contexts, []string{ctxID(1)}) {
		t.Errorf("the source at 45, after the new pair, is copied to %q, want the context", contexts)
	}
	again := c.again(50)
	again.Context.Resolution = resolvedPair(t, 3, 40)
	if markers := writesOf(step(t, p, again).Writes, protocol.WriteMarker); len(markers) != 0 {
		t.Errorf("a later head at the same pair owes the markers %+v, want none", markers)
	}
}

// A head that carries lost makes its context lost and stores no context_unknown marker, whether
// the adapter gives it no resolution or an unknown one beside it, and neither does a later change
// that keeps the loss mark. The session's other context still takes its copies. The same context's
// head with no loss mark that resolves unknown, in the last row, owes one context_unknown marker in
// each of the session's mailboxes.
func TestALostHeadStoresNoMarker(t *testing.T) {
	unknown := &listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionUnknown, Row: 5}
	for _, row := range []struct {
		name       string
		resolution *listenerwire.CatchupResolutionResult
	}{
		{name: "with no resolution", resolution: nil},
		{name: "with an unknown resolution", resolution: unknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			first := newContext(t, resolvedSession, ctxID(1), scope("INFRA"))
			second := newContext(t, resolvedSession, ctxID(2), scope("INFRA"))
			step(t, p, first.register(10, resolvedAlpha))
			step(t, p, second.register(11, resolvedAlpha))

			mark := second.lose(20, listenerwire.CatchupLostKept, nil)
			mark.Context.Resolution = row.resolution
			if markers := writesOf(step(t, p, mark).Writes, protocol.WriteMarker); len(markers) != 0 {
				t.Fatalf("the loss mark owes the markers %+v, want none", markers)
			}
			if st, _ := p.Context(protocol.ContextKey{Session: resolvedSession, Context: ctxID(2)}); st.Status != protocol.StatusLost {
				t.Fatalf("the context's status after its loss mark is %q, want %q", st.Status, protocol.StatusLost)
			}
			kept := second.follow(30, resolvedBeta)
			kept.Context.Resolution = row.resolution
			if markers := writesOf(step(t, p, kept).Writes, protocol.WriteMarker); len(markers) != 0 {
				t.Fatalf("a change that keeps the loss mark owes the markers %+v, want none", markers)
			}
			if contexts, _ := copiedContexts(step(t, p, source(40, resolvedAlpha, at(40))).Writes); !slices.Equal(contexts, []string{ctxID(1)}) {
				t.Errorf("the source at 40 is copied to %q, want the first context alone", contexts)
			}
		})
	}

	t.Run("a head with no loss mark that resolves unknown", func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		first := newContext(t, resolvedSession, ctxID(1), scope("INFRA"))
		second := newContext(t, resolvedSession, ctxID(2), scope("INFRA"))
		step(t, p, first.register(10, resolvedAlpha))
		step(t, p, second.register(11, resolvedAlpha))
		follow := second.follow(20, resolvedBeta)
		follow.Context.Resolution = unknown
		var got []string
		for _, m := range writesOf(step(t, p, follow).Writes, protocol.WriteMarker) {
			got = append(got, m.Marker+"@"+m.Context)
		}
		want := []string{native.GapKindContextUnknown + "@" + ctxID(1), native.GapKindContextUnknown + "@" + ctxID(2)}
		if !slices.Equal(got, want) {
			t.Fatalf("the head with no loss mark owes the markers %q, want %q", got, want)
		}
	})
}
