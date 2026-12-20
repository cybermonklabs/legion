//go:build natslive

// The activation backfill of a moved session: a registration that activates a transfer owes every
// retained source after the transfer's exclusive start that matches its followed subjects, up to the
// registration, and every retained agent-input family message of the session above the cut,
// whatever the start, in stored order, before its registration marker and every later copy. A
// backfilled repository's event is decided by the authority in force at its own position.

package protocol_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The backfill's cases, one row each. Session ses_a's context c1, of scope INFRA, registers at
// sequence 20 with a transfer, accepting the row's followed subjects, which the transfer follows:
// the registration's head names the transfer's id, start and floor_unknown, and its accepted set.
// The caller then reads the retained sources the hold names and resumes with them. Each row names,
// in order, the sources its backfill copies (by sequence); every copy comes before the
// registration's marker, and none of these sources owes a gap marker.
func TestTheBackfillPlansEachCase(t *testing.T) {
	const sid, topic, other = "ses_a", "notifications.team.alpha", "notifications.team.beta"
	family := func(seq uint64, session string) protocol.Source {
		return source(seq, agentInput(t, "infra", session), at(int(seq)))
	}
	on := func(seq uint64, subject string) protocol.Source { return source(seq, subject, at(int(seq))) }
	cut := &protocol.Position{StreamID: streamA, Seq: 5}
	rows := []struct {
		name     string
		transfer listenerwire.CatchupHeadTransfer
		followed []string
		cut      *protocol.Position
		firstSeq uint64
		retained []protocol.Source
		// wantCopied are the sources copied, by sequence, in the order owed.
		wantCopied []uint64
	}{
		{
			name:       "the start is exclusive: the source at the start is not copied, the one after it is",
			transfer:   listenerwire.CatchupHeadTransfer{Start: 10},
			followed:   []string{topic},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(10, topic), on(11, topic)},
			wantCopied: []uint64{11},
		},
		{
			name:       "a source of a subject outside the followed subjects is not copied",
			transfer:   listenerwire.CatchupHeadTransfer{Start: 10},
			followed:   []string{topic},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(11, topic), on(12, other)},
			wantCopied: []uint64{11},
		},
		{
			name:       "the backfill stops before the registration",
			transfer:   listenerwire.CatchupHeadTransfer{Start: 10},
			followed:   []string{topic},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(11, topic), on(19, topic), on(21, topic)},
			wantCopied: []uint64{11, 19},
		},
		{
			name:       "every followed subject copies from the transfer's one start",
			transfer:   listenerwire.CatchupHeadTransfer{Start: 10},
			followed:   []string{topic, other},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(10, other), on(12, other), on(13, topic), on(16, other)},
			wantCopied: []uint64{12, 13, 16},
		},
		{
			name:       "under floor_unknown the start is the stream's first sequence minus one, so the first retained source is copied",
			transfer:   listenerwire.CatchupHeadTransfer{Start: 4, FloorUnknown: true},
			followed:   []string{topic},
			cut:        cut,
			firstSeq:   7,
			retained:   []protocol.Source{on(7, topic), on(8, topic)},
			wantCopied: []uint64{7, 8},
		},
		{
			name:       "family message before the transfer start: a family message of the session above the cut is copied, in stored order with the transfer's sources",
			transfer:   listenerwire.CatchupHeadTransfer{Start: 10},
			followed:   []string{topic},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{family(8, sid), on(11, topic), family(12, sid)},
			wantCopied: []uint64{8, 11, 12},
		},
		{
			name:       "family message before the transfer start, at or below the cut: not copied",
			transfer:   listenerwire.CatchupHeadTransfer{Start: 10},
			followed:   []string{topic},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{family(5, sid), on(11, topic)},
			wantCopied: []uint64{11},
		},
		{
			name:     "family message before the transfer start, with no cut setting: not copied",
			transfer: listenerwire.CatchupHeadTransfer{Start: 10},
			followed: []string{topic},
			firstSeq: 1,
			retained: []protocol.Source{family(8, sid), on(11, topic)},
			// A family message is copied by the family's rule alone, never by a followed subject.
			wantCopied: []uint64{11},
		},
		{
			name:       "another session's family message is not copied, though a followed subject matches it",
			transfer:   listenerwire.CatchupHeadTransfer{Start: 10},
			followed:   []string{"notifications.legion.>", topic},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{family(8, "ses_b"), family(11, "ses_b"), on(12, topic)},
			wantCopied: []uint64{12},
		},
		{
			name:       "another session's mail, fan-out's own records, Envoy's lanes and the CI lane are never copied, whatever the followed subjects",
			transfer:   listenerwire.CatchupHeadTransfer{Start: 10},
			followed:   []string{"notifications.>"},
			cut:        cut,
			firstSeq:   1,
			retained:   []protocol.Source{on(11, contracts.AgentSubject("INFRA", "ses_b")), on(12, "notifications.legion.wake"), on(13, "notifications.envoy.kept.role.INFRA.reviewer"), on(14, "notifications.ci.run.1"), on(15, contracts.AgentSubject("INFRA", sid)), on(16, topic)},
			wantCopied: []uint64{15, 16},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := onePartition(t, protocol.Config{AgentInputAfter: row.cut})
				step(t, p, source(1, "notifications.team.start", at(1)))
				transfer := row.transfer
				transfer.ID = fmt.Sprintf("%032x", 1)
				reg := step(t, p, newContext(t, sid, ctxID(1), scope("INFRA")).registerAt(20, at(20), &transfer, row.followed...))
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
				var copied, marked []uint64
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
						marked = append(marked, w.Source.Seq)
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
				if len(marked) != 0 {
					t.Errorf("the backfill owes repository_withheld markers for %v, want none", marked)
				}
				later := step(t, p, source(21, topic, at(21)))
				if len(writesOf(later.Writes, protocol.WriteCopy)) != 1 {
					t.Errorf("a later source on the registration's topic owes %+v, want its copy after the backfill", later.Writes)
				}
			})
		})
	}
}

// A backfilled repository's event is decided by the authority in force at its own position, read
// from the records the stream keeps, under the rule of the live path: one stored while the set named
// P is copied to a context of scope P, one stored after the set changed to Q is withheld, and one
// with no pass in the 60 s before it waits for the first pass after it and takes the set in force
// there. The authority in force at the registration, which names P again, decides none of them.
// A source whose set's newest record the stream no longer keeps is withheld with a
// repository_withheld marker under a reason of its own, and one whose repository has no record in
// a fully retained day has no set, so is withheld not_in_project.
func TestABackfilledGitHubSourceIsDecidedByTheAuthorityAtItsOwnPosition(t *testing.T) {
	const sid, githubTopic = "ses_a", "notifications.github.>"
	type want struct {
		copied []uint64
		marked []uint64
		// withheld is each withheld source's reason, by sequence.
		withheld map[uint64]protocol.WithheldReason
	}
	cases := []struct {
		name string
		// firstStoredAt is the stored time of the stream's first sequence, in seconds from t0.
		firstStoredAt time.Duration
		// readFrom is the first authority record the read returns, by sequence: the records before
		// it are no longer retained.
		readFrom uint64
		want     want
	}{
		{
			name:          "every record retained: each source under the authority of its own position",
			firstStoredAt: -48 * time.Hour,
			readFrom:      1,
			want: want{copied: []uint64{3}, withheld: map[uint64]protocol.WithheldReason{
				6: protocol.WithheldOutsideProjects, 10: protocol.WithheldOutsideProjects,
			}},
		},
		{
			name:          "the first set's record no longer retained and the day before the first source not kept: withheld with a marker, under its own reason",
			firstStoredAt: 15 * time.Second,
			readFrom:      2,
			want: want{marked: []uint64{3}, withheld: map[uint64]protocol.WithheldReason{
				3: protocol.WithheldAuthorityNotRetained, 6: protocol.WithheldOutsideProjects, 10: protocol.WithheldOutsideProjects,
			}},
		},
		{
			name:          "no record of the repository in a fully retained day before the first source: it has no set, so is in no project",
			firstStoredAt: -48 * time.Hour,
			readFrom:      2,
			want: want{withheld: map[uint64]protocol.WithheldReason{
				3: protocol.WithheldNotInProject, 6: protocol.WithheldOutsideProjects, 10: protocol.WithheldOutsideProjects,
			}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := onePartition(t, protocol.Config{})
				authority := []protocol.Source{
					authorityChange(t, 1, at(10), "acme", "widget", projectP),
					passRecord(t, 2, at(20), []string{projectP}, nil),
					authorityChange(t, 4, at(100), "acme", "widget", projectQ),
					passRecord(t, 5, at(110), []string{projectP, projectQ}, nil),
					passRecord(t, 7, at(140), []string{projectP, projectQ}, nil),
					authorityChange(t, 8, at(150), "acme", "widget", projectP),
					passRecord(t, 9, at(160), []string{projectP, projectQ}, nil),
					authorityChange(t, 11, at(310), "acme", "widget", projectQ),
					passRecord(t, 12, at(320), []string{projectP, projectQ}, nil),
					authorityChange(t, 13, at(330), "acme", "widget", projectP),
					passRecord(t, 14, at(340), []string{projectP}, nil),
				}
				github := []protocol.Source{widgetPush(t, 3, at(50)), widgetPush(t, 6, at(130)), widgetPush(t, 10, at(300))}
				stored := slices.SortedFunc(slices.Values(slices.Concat(authority, github)), func(a, b protocol.Source) int { return int(a.Seq) - int(b.Seq) })
				for _, src := range stored {
					step(t, p, src)
				}
				transfer := listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: 2}
				reg := step(t, p, newContext(t, sid, ctxID(1), scope(projectP)).registerAt(20, at(400), &transfer, githubTopic))
				if reg.Pending == nil || reg.Pending.Kind != protocol.PendingBackfill {
					t.Fatalf("the activating registration holds %+v, want a backfill read", reg.Pending)
				}
				firstStoredAt := t0.Add(c.firstStoredAt)
				result, err := p.Resume(protocol.Read{Sources: github, FirstSeq: 1, FirstStoredAt: firstStoredAt})
				if err != nil {
					t.Fatalf("Resume the backfill: %v", err)
				}
				pending := result.Pending
				if pending == nil || pending.Kind != protocol.PendingBackfillAuthority || pending.Through != 10 || !pending.Since.Equal(at(50).Add(-protocol.AuthorityRewriteInterval)) {
					t.Fatalf("the backfill holds %+v, want an authority read from a day before the first source through the first pass after 10", pending)
				}
				var read []protocol.Source
				for _, rec := range authority {
					if rec.Seq >= c.readFrom && rec.Seq <= 12 {
						read = append(read, rec)
					}
				}
				result, err = p.Resume(protocol.Read{Sources: read, FirstSeq: c.readFrom, FirstStoredAt: firstStoredAt})
				if err != nil {
					t.Fatalf("Resume the authority read: %v", err)
				}
				var got want
				got.withheld = map[uint64]protocol.WithheldReason{}
				for _, w := range result.Writes {
					switch {
					case w.Kind == protocol.WriteCopy:
						got.copied = append(got.copied, w.Source.Seq)
					case w.Kind == protocol.WriteMarker && w.Marker == native.GapKindRepositoryWithheld:
						got.marked = append(got.marked, w.Source.Seq)
					}
				}
				for _, w := range result.Withheld {
					got.withheld[w.Source.Seq] = w.Reason
				}
				if !slices.Equal(got.copied, c.want.copied) || !slices.Equal(got.marked, c.want.marked) {
					t.Errorf("the backfill copies %v and marks %v, want %v and %v", got.copied, got.marked, c.want.copied, c.want.marked)
				}
				if !maps.Equal(got.withheld, c.want.withheld) {
					t.Errorf("the backfill withholds %v, want %v", got.withheld, c.want.withheld)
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
		transfer := listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: 10}
		step(t, p, newContext(t, "ses_a", ctxID(1), scope("INFRA")).registerAt(20, at(20), &transfer, topic))
		if _, err := p.Resume(protocol.Read{Sources: []protocol.Source{source(12, topic, at(12)), source(11, topic, at(11))}, FirstSeq: 1}); err == nil {
			t.Fatal("a backfill read out of stored order was taken")
		}
		if p.Pending() == nil {
			t.Fatal("the registration is no longer held after a refused read")
		}
	})
}

// (dl10) A backfilled repository's event whose set's record the authority read does not hold, while
// the read's first stored time is older and so proves nothing, is withheld as not retained only once
// that record is more than the stream's age and the shared clock-skew bound
// (contracts.ClockSkewBound) old by fan-out's clock: inside the bound it has no set and is withheld
// not_in_project, with no repository_withheld marker.
func TestABackfilledSourcesRecordIsGoneOnlyPastTheAgeAndTheSkewBound(t *testing.T) {
	from := at(50).Add(-protocol.AuthorityRewriteInterval)
	rows := []struct {
		name   string
		readAt time.Time
		want   protocol.WithheldReason
		marked int
	}{
		{"the record a minute inside the bound: no set", from.Add(protocol.RetentionAge + contracts.ClockSkewBound - time.Minute), protocol.WithheldNotInProject, 0},
		{"the record a minute past the bound: not retained", from.Add(protocol.RetentionAge + contracts.ClockSkewBound + time.Minute), protocol.WithheldAuthorityNotRetained, 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := onePartition(t, protocol.Config{})
				change, pass, push := authorityChange(t, 1, at(10), "acme", "widget", projectP), passRecord(t, 2, at(20), []string{projectP}, nil), widgetPush(t, 3, at(50))
				for _, src := range []protocol.Source{change, pass, push} {
					step(t, p, src)
				}
				transfer := listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: 2}
				step(t, p, newContext(t, "ses_a", ctxID(1), scope(projectP)).registerAt(20, at(400), &transfer, "notifications.github.>"))
				older := t0.Add(-48 * time.Hour)
				if _, err := p.Resume(protocol.Read{Sources: []protocol.Source{push}, FirstSeq: 1, FirstStoredAt: older}); err != nil {
					t.Fatalf("Resume the backfill: %v", err)
				}
				result, err := p.Resume(protocol.Read{Sources: []protocol.Source{pass}, FirstSeq: 1, FirstStoredAt: older, ReadAt: row.readAt})
				if err != nil || result.Pending != nil {
					t.Fatalf("Resume the authority read: %+v, %v", result.Pending, err)
				}
				want := []protocol.Withheld{{Source: push.Position(), Session: "ses_a", Context: ctxID(1), Reason: row.want}}
				if !slices.Equal(result.Withheld, want) {
					t.Errorf("the backfill withholds %+v, want %+v", result.Withheld, want)
				}
				marked := 0
				for _, w := range writesOf(result.Writes, protocol.WriteMarker) {
					if w.Marker == native.GapKindRepositoryWithheld {
						marked++
					}
				}
				if marked != row.marked {
					t.Errorf("the backfill owes %d repository_withheld markers, want %d", marked, row.marked)
				}
			})
		})
	}
}
