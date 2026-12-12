//go:build natslive

// The activation backfill of a moved session: a registration that activates a transfer owes every
// retained source after the transfer's exclusive start that matches its followed subjects, up to the
// registration, and every retained agent-input family message of the session above the cut,
// whatever the start, in stored order, before its registration marker and every later copy.

package protocol_test

import (
	"fmt"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The backfill's cases, one row each. Session ses_a's context c1, of scope INFRA, registers at
// sequence 20 with a transfer; the caller then reads the retained sources the hold names and
// resumes with them. Each row names, in order, the sources its backfill copies (by sequence), the
// markers before the registration's own, and whether it owes the registration marker last.
func TestTheBackfillPlansEachCase(t *testing.T) {
	const sid, topic, other = "ses_a", "notifications.team.alpha", "notifications.team.beta"
	family := func(seq uint64, session string) protocol.Source {
		return source(seq, agentInput(t, "infra", session), at(int(seq)))
	}
	on := func(seq uint64, subject string) protocol.Source { return source(seq, subject, at(int(seq))) }
	followed := func(subjects ...string) []native.FollowedSubject {
		out := make([]native.FollowedSubject, len(subjects))
		for i, s := range subjects {
			out[i] = native.FollowedSubject{Subject: s, After: 10}
		}
		return out
	}
	cut := &protocol.Position{StreamID: streamA, Seq: 5}
	rows := []struct {
		name     string
		transfer native.TransferRegistration
		cut      *protocol.Position
		firstSeq uint64
		retained []protocol.Source
		// wantCopied are the sources copied, by sequence, in the order owed; wantWithheld those that
		// owe a repository_withheld marker in their place.
		wantCopied   []uint64
		wantWithheld []uint64
	}{
		{
			name:       "the start is exclusive: the source at the start is not copied, the one after it is",
			transfer:   native.TransferRegistration{Start: 10, Followed: followed(topic)},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(10, topic), on(11, topic)},
			wantCopied: []uint64{11},
		},
		{
			name:       "a source of a subject outside the followed subjects is not copied",
			transfer:   native.TransferRegistration{Start: 10, Followed: followed(topic)},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(11, topic), on(12, other)},
			wantCopied: []uint64{11},
		},
		{
			name:       "the backfill stops before the registration",
			transfer:   native.TransferRegistration{Start: 10, Followed: followed(topic)},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(11, topic), on(19, topic), on(21, topic)},
			wantCopied: []uint64{11, 19},
		},
		{
			name: "each followed subject copies after its own interval's start",
			transfer: native.TransferRegistration{Start: 10, Followed: []native.FollowedSubject{
				{Subject: topic, After: 10}, {Subject: other, After: 15},
			}},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(12, other), on(13, topic), on(16, other)},
			wantCopied: []uint64{13, 16},
		},
		{
			name:       "under floor_unknown the start is the stream's first sequence minus one, so the first retained source is copied",
			transfer:   native.TransferRegistration{Start: 4, FloorUnknown: true, Followed: []native.FollowedSubject{{Subject: topic, After: 4}}},
			cut:        cut,
			firstSeq:   7,
			retained:   []protocol.Source{on(7, topic), on(8, topic)},
			wantCopied: []uint64{7, 8},
		},
		{
			name:       "family message before the transfer start: a family message of the session above the cut is copied, in stored order with the transfer's sources",
			transfer:   native.TransferRegistration{Start: 10, Followed: followed(topic)},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{family(8, sid), on(11, topic), family(12, sid)},
			wantCopied: []uint64{8, 11, 12},
		},
		{
			name:       "family message before the transfer start, at or below the cut: not copied",
			transfer:   native.TransferRegistration{Start: 10, Followed: followed(topic)},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{family(5, sid), on(11, topic)},
			wantCopied: []uint64{11},
		},
		{
			name:     "family message before the transfer start, with no cut setting: not copied",
			transfer: native.TransferRegistration{Start: 10, Followed: followed(topic)},
			firstSeq: 1,
			retained: []protocol.Source{family(8, sid), on(11, topic)},
			// A family message is copied by the family's rule alone, never by a followed subject.
			wantCopied: []uint64{11},
		},
		{
			name:       "another session's family message is not copied, though a followed subject matches it",
			transfer:   native.TransferRegistration{Start: 10, Followed: followed("notifications.legion.>", topic)},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{family(8, "ses_b"), family(11, "ses_b"), on(12, topic)},
			wantCopied: []uint64{12},
		},
		{
			name:       "another session's mail, fan-out's own records, Envoy's lanes and the CI lane are never copied, whatever the followed subjects",
			transfer:   native.TransferRegistration{Start: 10, Followed: followed("notifications.>")},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(11, contracts.AgentSubject("INFRA", "ses_b")), on(12, "notifications.legion.wake"), on(13, "notifications.envoy.kept.role.INFRA.reviewer"), on(14, "notifications.ci.run.1"), on(15, contracts.AgentSubject("INFRA", sid)), on(16, topic)},
			wantCopied: []uint64{15, 16},
		},
		{
			name:         "a repository's event, whose authority the partition holds no pass before, owes a repository_withheld marker in its place",
			transfer:     native.TransferRegistration{Start: 10, Followed: followed("notifications.github.>", topic)},
			cut:          cut,
			firstSeq:     1,
			retained:     []protocol.Source{on(11, "notifications.github.acme.widget.push"), on(12, topic)},
			wantCopied:   []uint64{12},
			wantWithheld: []uint64{11},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := onePartition(t, protocol.Config{AgentInputAfter: row.cut})
				step(t, p, source(1, "notifications.team.start", at(1)))
				row.transfer.TransferID = fmt.Sprintf("%032x", 1)
				transfer := row.transfer
				reg := step(t, p, contextSource(t, 20, sid, ctxID(1), at(20), protocol.ContextRecord{
					Kind: protocol.RecordRegistration, Scope: scope("INFRA"), Topics: []string{topic}, Transfer: &transfer,
				}))
				if reg.Pending == nil || reg.Pending.Kind != protocol.PendingBackfill || reg.Pending.Before != 20 {
					t.Fatalf("the activating registration holds %+v, want a backfill read before 20", reg.Pending)
				}
				if len(reg.Writes) != 0 {
					t.Fatalf("the held registration owes %+v before its backfill", reg.Writes)
				}
				result, err := p.Resume(protocol.Read{Sources: row.retained, FirstSeq: row.firstSeq})
				if err != nil {
					t.Fatalf("Resume: %v", err)
				}
				var copied, withheld []uint64
				markerAt, lastCopyAt := -1, -1
				for i, w := range result.Writes {
					switch {
					case w.Kind == protocol.WriteCopy:
						copied = append(copied, w.Source.Seq)
						lastCopyAt = i
						if w.Session != sid || w.Context != ctxID(1) || !slices.Equal(w.SessionContexts, []string{ctxID(1)}) {
							t.Errorf("the backfill copy of %d goes to %s/%s naming %q, want c1 of ses_a alone", w.Source.Seq, w.Session, w.Context, w.SessionContexts)
						}
					case w.Kind == protocol.WriteMarker && w.Marker == native.GapKindRepositoryWithheld:
						withheld = append(withheld, w.Source.Seq)
					case w.Kind == protocol.WriteMarker && w.Marker == native.MarkerRegistration:
						markerAt = i
						if w.Source != (protocol.Position{StreamID: streamA, Seq: 20}) {
							t.Errorf("the registration marker stands for %+v, want the registration at 20", w.Source)
						}
					}
				}
				if markerAt < 0 || markerAt < lastCopyAt {
					t.Errorf("the registration marker is owed at %d and the last backfill copy at %d, want the marker after every copy", markerAt, lastCopyAt)
				}
				if !slices.Equal(copied, row.wantCopied) {
					t.Errorf("the backfill copies %v, want %v", copied, row.wantCopied)
				}
				if !slices.Equal(withheld, row.wantWithheld) {
					t.Errorf("the backfill withholds %v, want %v", withheld, row.wantWithheld)
				}
				later := step(t, p, source(21, topic, at(21)))
				if len(writesOf(later.Writes, protocol.WriteCopy)) != 1 {
					t.Errorf("a later source on the registration's topic owes %+v, want its copy after the backfill", later.Writes)
				}
			})
		})
	}
}

// The backfill takes its read in stored order: retained sources out of order are refused, and the
// registration stays held.
func TestTheBackfillRefusesARetainedReadOutOfOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const topic = "notifications.team.alpha"
		p := onePartition(t, protocol.Config{})
		transfer := native.TransferRegistration{TransferID: fmt.Sprintf("%032x", 1), Start: 10, Followed: []native.FollowedSubject{{Subject: topic, After: 10}}}
		step(t, p, contextSource(t, 20, "ses_a", ctxID(1), at(20), protocol.ContextRecord{Kind: protocol.RecordRegistration, Scope: scope("INFRA"), Transfer: &transfer}))
		if _, err := p.Resume(protocol.Read{Sources: []protocol.Source{source(12, topic, at(12)), source(11, topic, at(11))}, FirstSeq: 1}); err == nil {
			t.Fatal("a backfill read out of stored order was taken")
		}
		if p.Pending() == nil {
			t.Fatal("the registration is no longer held after a refused read")
		}
	})
}
