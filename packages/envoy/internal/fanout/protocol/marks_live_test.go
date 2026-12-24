//go:build natslive

// Marks in the core: the mark subject's classification, a mark source decided as a WriteMark that
// sets its session's view pending, and the absence of a marked session's contexts, which only the
// session's mark view releases.

package protocol_test

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// markOwner is the owner of every mark the tests make.
const markOwner = "owner-a"

// markRecord is markOwner's record of binding at n, whose source is seq of streamA, marked at
// markedAt, beside prior.
func markRecord(binding, n, seq uint64, markedAt time.Time, prior ...native.MarkPriorEnd) native.MarkRecord {
	return native.MarkRecord{
		Owner: markOwner, Actor: "actor-1", BindingGeneration: binding, N: n, PublicationID: strings.Repeat("a", 32),
		Lane: native.OwnerWakePrefix + markOwner, Source: native.MarkPosition{StreamID: streamA, Seq: seq}, MarkedAt: markedAt,
		StoredVisibility: &native.Visibility{Known: true, Projects: []string{"INFRA"}}, PriorEnds: prior,
		Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
	}
}

// endedRecord is rec ended by endCase at its N, first applied at at.
func endedRecord(rec native.MarkRecord, endCase string, at time.Time) native.MarkRecord {
	rec.Ended = &native.MarkEnded{Case: endCase, N: rec.N, Applied: native.MarkPosition{StreamID: "ENDS1", Seq: 1}, At: at, Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}}
	return rec
}

// endB is the retained end (b) of markOwner's binding, first applied at at.
func endB(binding uint64, at time.Time) native.MarkPriorEnd {
	return native.MarkPriorEnd{Owner: markOwner, BindingGeneration: binding, Case: native.MarkEndCaseB, N: 1, Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}, At: at}
}

// setMarked sets sid's view to v and fails the test where the core refuses it.
func setMarked(t *testing.T, p *protocol.Partition, sid string, v protocol.MarkView) {
	t.Helper()
	if err := p.SetMarked(sid, v); err != nil {
		t.Fatalf("SetMarked(%s, %+v): %v", sid, v, err)
	}
}

// markSource is markOwner's mark of sid stored at seq at storedAt, as its reader hands it to the
// core: its body, its one header, Nats-Msg-Id naming the body's publication_id, and that stored
// header block.
func markSource(t *testing.T, seq uint64, sid string, storedAt time.Time) protocol.Source {
	t.Helper()
	subject, err := native.MarkSubject(markOwner, sid)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("b", 32)
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: markOwner, Session: sid, PublicationID: id, Actor: "actor-1", N: 1, BindingGeneration: 1})
	if err != nil {
		t.Fatal(err)
	}
	src := source(seq, subject, storedAt)
	src.Header = map[string][]string{native.HeaderNatsMsgID: {id}}
	src.HeaderBlock = []byte("NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + id + "\r\n\r\n")
	src.Data = body
	return src
}

// registeredAt is the registration of sid's context ctx at seq, stored at hour h, of INFRA's scope.
func registeredAt(t *testing.T, seq uint64, sid, ctx string, h float64) protocol.Source {
	t.Helper()
	return newContext(t, sid, ctx, scope("INFRA")).registerAt(seq, hours(h), nil)
}

// marksPartition is a core of one partition whose owner runs the mark step.
func marksPartition(t *testing.T) *protocol.Partition {
	t.Helper()
	return onePartition(t, protocol.Config{Marks: true})
}

// retirementsOf names each WriteRetirement among writes as session/context@hour, and fails the test
// on one whose origin is not the absence clock's.
func retirementsOf(t *testing.T, h float64, writes []protocol.Write, names map[string]string) []string {
	t.Helper()
	var out []string
	for _, w := range writesOf(writes, protocol.WriteRetirement) {
		if w.Origin != protocol.OriginAbsence {
			t.Errorf("a tick's retirement of %s/%s names origin %q, want %q", w.Session, w.Context, w.Origin, protocol.OriginAbsence)
		}
		out = append(out, w.Session+"/"+nameOf(w.Context, names)+"@"+time.Duration(h*float64(time.Hour)).String())
	}
	return out
}

// The mark subject's owner form is a ClassMark naming its owner and session, a project form and
// every other shape under the mark prefix are copied nowhere, and the owner lane is fan-out's own
// record, which no lane rule judges. A mark source decides one WriteMark at its own position; one
// whose block no reader read, whose block holds another key, or whose Nats-Msg-Id is not its body's
// publication_id is withheld, with no write and its session's view left as it was.
func TestClassifyNamesTheMarkSubject(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		mark, err := native.MarkSubject(markOwner, "ses_a")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct {
			subject string
			want    protocol.Classification
		}{
			{mark, protocol.Classification{Class: protocol.ClassMark, Family: native.MarkOwnerPrefix + ">", Session: "ses_a", Key: markOwner + ".ses_a"}},
			{native.OwnerWakePrefix + markOwner, protocol.Classification{Class: protocol.ClassOwnRecord, Family: native.OwnerWakePrefix + ">"}},
		} {
			if got := protocol.Classify(row.subject); got != row.want {
				t.Errorf("Classify(%q) = %+v, want %+v", row.subject, got, row.want)
			}
		}
		for _, refused := range []string{
			"notifications.envoy.mark.LEGION.ses_a",
			native.MarkOwnerPrefix + "Owner_A.ses_a",
			native.MarkOwnerPrefix + markOwner,
			native.MarkOwnerPrefix + markOwner + ".ses_a.extra",
		} {
			if got := protocol.Classify(refused); got.Class != protocol.ClassUnroutable || got.Reason == "" {
				t.Errorf("Classify(%q) = %+v, want it unroutable with a reason", refused, got)
			}
		}

		p := onePartition(t, protocol.Config{})
		step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA")))
		for _, forged := range []struct {
			name  string
			forge func(*protocol.Source)
		}{
			{"no block read", func(src *protocol.Source) { src.HeaderBlock = nil }},
			{"a block with a direct get's headers", func(src *protocol.Source) {
				src.HeaderBlock = []byte(strings.TrimSuffix(string(src.HeaderBlock), "\r\n") + "Nats-Stream: ENVOY_MAILBOXES\r\n\r\n")
			}},
			{"an id that is not the publication_id", func(src *protocol.Source) {
				src.HeaderBlock = []byte("NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + strings.Repeat("c", 32) + "\r\n\r\n")
			}},
		} {
			src := markSource(t, 2, "ses_a", at(2))
			forged.forge(&src)
			if withheld := step(t, p, src); len(withheld.Writes) != 0 || withheld.Unreadable == nil || p.MarkPending("ses_a") != (marks.NotPending{}) {
				t.Errorf("a mark source with %s decides %+v (unreadable %v), pending %#v; want it withheld and the view unchanged", forged.name, withheld.Writes, withheld.Unreadable, p.MarkPending("ses_a"))
			}
			p = onePartition(t, protocol.Config{})
			step(t, p, registration(t, 1, "ses_a", ctxID(1), scope("INFRA")))
		}
		decided := step(t, p, markSource(t, 2, "ses_a", at(2)))
		want := []protocol.Write{{Kind: protocol.WriteMark, Session: "ses_a", Source: protocol.Position{StreamID: streamA, Seq: 2}, OriginSubject: mark}}
		if decided.Class != protocol.ClassMark || !slices.EqualFunc(decided.Writes, want, writesEqual) {
			t.Errorf("the mark source decides %s %+v, want %s %+v", decided.Class, decided.Writes, protocol.ClassMark, want)
		}
		if got := p.MarkPending("ses_a"); got != (marks.PendingOwnPut{}) {
			t.Errorf("MarkPending after the mark = %#v, want PendingOwnPut{}", got)
		}
		lane := step(t, p, source(3, native.OwnerWakePrefix+markOwner, at(3)))
		if lane.Class != protocol.ClassOwnRecord || len(lane.Writes) != 0 || lane.Unreadable != nil {
			t.Errorf("a message on the owner lane decides %s %+v (unreadable %v), want an own record that owes nothing", lane.Class, lane.Writes, lane.Unreadable)
		}
	})
}

// writesEqual compares two writes field by field, their slices by content.
func writesEqual(a, b protocol.Write) bool {
	return a.Kind == b.Kind && a.Session == b.Session && a.Context == b.Context && a.Source == b.Source &&
		a.OriginSubject == b.OriginSubject && a.Origin == b.Origin && a.Revision == b.Revision
}

// A context of a session with a standing mark owes no retirement for absence, however long its
// session stays absent, while an unmarked session's context retires at one absence bound. Before
// the activation's mark views load, no context of the partition owes a retirement, though a
// takeover's saved absence is already past the bound.
func TestAMarkedSessionsContextsNeverRetireForAbsence(t *testing.T) {
	t.Parallel()
	names := map[string]string{ctxID(1): "c1", ctxID(2): "c2"}
	t.Run("standing past three bounds beside an unmarked control", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := marksPartition(t)
			setMarked(t, p, "ses_a", protocol.Standing{Record: markRecord(1, 1, 9, hours(0))})
			p.MarksLoaded(hours(0))
			step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
			step(t, p, registeredAt(t, 2, "ses_b", ctxID(2), 0))
			p.Presence("ses_a", hours(0))
			p.Presence("ses_b", hours(0))
			p.PresenceTailRead()
			var got []string
			for _, h := range []float64{0, 72, 144, 216, 217} {
				got = append(got, retirementsOf(t, h, p.Tick(hours(h)), names)...)
			}
			if want := []string{"ses_b/c2@72h0m0s"}; !slices.Equal(got, want) {
				t.Errorf("the ticks owe retirements %q, want %q", got, want)
			}
		})
	})
	t.Run("a takeover's saved absence past the bound before and after the views load", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := marksPartition(t)
			step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
			step(t, p, registeredAt(t, 2, "ses_b", ctxID(2), 0))
			p.PresenceTailRead()
			p.Tick(hours(0))
			p.Tick(hours(100))
			taken, err := protocol.New(config(protocol.Config{Marks: true}, 0, 1), p.State())
			if err != nil {
				t.Fatal(err)
			}
			taken.PresenceTailRead()
			var got []string
			for _, h := range []float64{200, 201} {
				got = append(got, retirementsOf(t, h, taken.Tick(hours(h)), names)...)
			}
			if len(got) != 0 {
				t.Errorf("before the views load the ticks owe retirements %q, want none", got)
			}
			setMarked(t, taken, "ses_a", protocol.Standing{Record: markRecord(1, 1, 9, hours(0))})
			taken.MarksLoaded(hours(200))
			for _, h := range []float64{202, 300, 420} {
				got = append(got, retirementsOf(t, h, taken.Tick(hours(h)), names)...)
			}
			if want := []string{"ses_b/c2@202h0m0s"}; !slices.Equal(got, want) {
				t.Errorf("once the views load the ticks owe retirements %q, want %q", got, want)
			}
		})
	})
}

// Once a mark ends, its contexts' absence counts from the later of the end's application and the
// session's last presence: an end after a long absence counts from the end, and a presence after
// the end counts from the presence.
func TestAbsenceCountsFromTheLaterOfEndAndPresence(t *testing.T) {
	t.Parallel()
	names := map[string]string{ctxID(1): "c1"}
	for _, row := range []struct {
		name     string
		presence []float64
		ticks    []float64
		want     []string
	}{
		{"an end after a long absence counts from the end", nil, []float64{150, 171.9, 172, 173}, []string{"ses_a/c1@172h0m0s"}},
		{"a presence after the end counts from the presence", []float64{120}, []float64{150, 172, 191.9, 192}, []string{"ses_a/c1@192h0m0s"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := marksPartition(t)
				rec := markRecord(1, 1, 9, hours(0))
				setMarked(t, p, "ses_a", protocol.Standing{Record: rec})
				p.MarksLoaded(hours(0))
				step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
				p.Presence("ses_a", hours(0))
				p.PresenceTailRead()
				var got []string
				for _, h := range []float64{0, 72, 100} {
					got = append(got, retirementsOf(t, h, p.Tick(hours(h)), names)...)
				}
				setMarked(t, p, "ses_a", protocol.Ended{Record: endedRecord(rec, native.MarkEndCaseA, hours(100))})
				for _, h := range row.presence {
					p.Presence("ses_a", hours(h))
				}
				for _, h := range row.ticks {
					got = append(got, retirementsOf(t, h, p.Tick(hours(h)), names)...)
				}
				if !slices.Equal(got, row.want) {
					t.Errorf("the ticks owe retirements %q, want %q", got, row.want)
				}
			})
		})
	}
}

// releaseRun drives a standing session's two contexts, c1 of the ended binding 1 and c2 of the
// newer binding 2, answering each ReadReleased as scan does: marks.ReleasedBy over the session's
// record and the context's decoded authority, and Release where it releases.
type releaseRun struct {
	t           *testing.T
	p           *protocol.Partition
	record      native.MarkRecord
	bindings    map[string]uint64
	reads       []string
	retirements []string
}

var releaseNames = map[string]string{ctxID(1): "c1", ctxID(2): "c2"}

func (r *releaseRun) tick(h float64) {
	r.t.Helper()
	writes := r.p.Tick(hours(h))
	r.retirements = append(r.retirements, retirementsOf(r.t, h, writes, releaseNames)...)
	for _, w := range writesOf(writes, protocol.WriteReadReleased) {
		r.reads = append(r.reads, nameOf(w.Context, releaseNames)+"@"+time.Duration(h*float64(time.Hour)).String())
		auth := marks.Decoded{ContextAuthority: native.NewContextAuthority(native.ProjectScopePerson, false, []string{"INFRA"}, markOwner, r.bindings[w.Context])}
		if from, released := marks.ReleasedBy(r.record, auth); released {
			r.p.Release(protocol.ContextKey{Session: w.Session, Context: w.Context}, from)
		}
	}
}

func (r *releaseRun) mark(rec native.MarkRecord) {
	r.t.Helper()
	r.record = rec
	setMarked(r.t, r.p, "ses_a", protocol.Standing{Record: rec})
}

// Beside a standing mark, a context of a binding whose end (b) the record retains goes by absence:
// once past the bound it is read (ReadReleased), held until released, then retires once the bound
// has passed from the later of the end's application and its last presence, while the newer
// binding's context stays past three bounds. A newer mark whose record no longer retains that end
// takes the release back: the context stays registered past three bounds.
func TestALateContextOfAnEndedBindingGoesByAbsence(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *releaseRun {
		p := marksPartition(t)
		r := &releaseRun{t: t, p: p, bindings: map[string]uint64{ctxID(1): 1, ctxID(2): 2}}
		r.mark(markRecord(2, 3, 9, hours(1), endB(1, hours(50))))
		p.MarksLoaded(hours(0))
		step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
		step(t, p, registeredAt(t, 2, "ses_a", ctxID(2), 0))
		p.Presence("ses_a", hours(0))
		p.PresenceTailRead()
		r.tick(0)
		r.tick(71)
		r.tick(72)
		return r
	}
	t.Run("released from the end's application, the newer binding held", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := start(t)
			for _, h := range []float64{73, 100, 121.9, 122, 150, 216, 300} {
				r.tick(h)
			}
			if want := []string{"ses_a/c1@122h0m0s"}; !slices.Equal(r.retirements, want) {
				t.Errorf("the ticks owe retirements %q, want %q", r.retirements, want)
			}
			if !slices.Contains(r.reads, "c1@72h0m0s") || !slices.Contains(r.reads, "c2@72h0m0s") || !slices.Contains(r.reads, "c2@300h0m0s") {
				t.Errorf("the ticks read the releases %q, want c1 and c2 at 72h and c2 again while it stays held", r.reads)
			}
		})
	})
	t.Run("a newer mark without the retained end takes the release back", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := start(t)
			r.tick(100)
			ended := endedRecord(r.record, native.MarkEndCaseA, hours(101))
			setMarked(t, r.p, "ses_a", protocol.Ended{Record: ended})
			r.mark(markRecord(3, 4, 30, hours(101)))
			for _, h := range []float64{122, 150, 216, 300} {
				r.tick(h)
			}
			if len(r.retirements) != 0 {
				t.Errorf("the ticks owe retirements %q, want none under the newer mark", r.retirements)
			}
		})
	})
}

// AbsenceRetirementOwed answers whether a queued absence retirement of a context at a revision is
// still owed: past the bound from its count start, at that revision, and for a session with a
// standing mark only while its release stands under the current view.
func TestAQueuedAbsenceRetirementIsOwedOnlyWhileItsReleaseStands(t *testing.T) {
	t.Parallel()
	key := protocol.ContextKey{Session: "ses_a", Context: ctxID(1)}
	t.Run("an unmarked context", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := marksPartition(t)
			p.MarksLoaded(hours(0))
			step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
			p.Presence("ses_a", hours(0))
			p.PresenceTailRead()
			p.Tick(hours(0))
			p.Tick(hours(71))
			if p.AbsenceRetirementOwed(key, 1) {
				t.Errorf("owed at 71h, want not before the bound")
			}
			p.Tick(hours(72))
			if !p.AbsenceRetirementOwed(key, 1) || p.AbsenceRetirementOwed(key, 2) {
				t.Errorf("at 72h owed at revision 1 = %t and at revision 2 = %t, want true and false", p.AbsenceRetirementOwed(key, 1), p.AbsenceRetirementOwed(key, 2))
			}
			p.Presence("ses_a", hours(72))
			if p.AbsenceRetirementOwed(key, 1) {
				t.Errorf("owed after a presence restarted the clock, want not")
			}
		})
	})
	t.Run("a released context beside a standing mark", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := marksPartition(t)
			rec := markRecord(2, 3, 9, hours(1), endB(1, hours(0)))
			setMarked(t, p, "ses_a", protocol.Standing{Record: rec})
			p.MarksLoaded(hours(0))
			step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
			p.Presence("ses_a", hours(0))
			p.PresenceTailRead()
			p.Tick(hours(0))
			if reads := writesOf(p.Tick(hours(72)), protocol.WriteReadReleased); len(reads) != 1 {
				t.Fatalf("the tick at 72h reads releases %+v, want one of c1", reads)
			}
			if p.AbsenceRetirementOwed(key, 1) {
				t.Errorf("owed before its release, want not")
			}
			p.Release(key, hours(0))
			p.Tick(hours(73))
			if !p.AbsenceRetirementOwed(key, 1) {
				t.Errorf("not owed once released past the bound, want owed")
			}
			setMarked(t, p, "ses_a", protocol.Standing{Record: markRecord(3, 4, 30, hours(73))})
			if p.AbsenceRetirementOwed(key, 1) {
				t.Errorf("owed after a newer mark removed the retained (b), want not")
			}
		})
	})
}

// A mark source sets its session's view pending: until its outcome, the session's contexts owe no
// absence retirement, while another session's do, and the session's later sources, its copies
// among them, are decided as ever; its copies owe a WriteMarkWake, again each re-wake interval
// while the view is pending (CR37). A refused write takes the view back, and the retirement is
// owed.
func TestAPendingMarkStopsOnlyItsSessionsRetirements(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2"}
		p := marksPartition(t)
		p.MarksLoaded(hours(0))
		step(t, p, registeredAt(t, 1, "ses_a", ctxID(1), 0))
		step(t, p, registeredAt(t, 2, "ses_b", ctxID(2), 0))
		p.Presence("ses_a", hours(0))
		p.Presence("ses_b", hours(0))
		p.PresenceTailRead()
		p.Tick(hours(0))
		step(t, p, markSource(t, 3, "ses_a", hours(1)))
		if got := p.MarkPending("ses_a"); got != (marks.PendingOwnPut{}) {
			t.Fatalf("MarkPending after the mark = %#v, want PendingOwnPut{}", got)
		}
		copied := step(t, p, source(4, contracts.AgentSubject("INFRA", "ses_a"), hours(2)))
		if got := copiedTo(copied.Writes, names); !slices.Equal(got, []string{"ses_a/c1"}) {
			t.Errorf("a copy of ses_a's direct mail while its mark is pending goes to %q, want ses_a/c1", got)
		}
		wakes := writesOf(copied.Writes, protocol.WriteMarkWake)
		if len(wakes) != 1 || wakes[0].MarkWake == nil || wakes[0].MarkWake.WakeKind != protocol.WakeCopy || wakes[0].MarkWake.OldestAt != hours(2) {
			t.Fatalf("the copy owes mark wakes %+v, want one copy wake of the copy stored at 2h", wakes)
		}
		var got []string
		rewakes := 0
		for _, h := range []float64{72, 73, 96, 150, 217} {
			writes := p.Tick(hours(h))
			got = append(got, retirementsOf(t, h, writes, names)...)
			for _, w := range writesOf(writes, protocol.WriteMarkWake) {
				if w.Session == "ses_a" && w.MarkWake.WakeKind == protocol.WakeRewake {
					rewakes++
				}
			}
		}
		if want := []string{"ses_b/c2@72h0m0s"}; !slices.Equal(got, want) {
			t.Errorf("while ses_a's mark is pending the ticks owe retirements %q, want %q", got, want)
		}
		if rewakes != 4 {
			t.Errorf("the ticks at 72h, 73h, 96h, 150h and 217h owe %d re-wakes of ses_a, want 4: once each re-wake interval while its copy waits", rewakes)
		}
		if err := p.ResumeMark("ses_a", protocol.MarkRefused{}); err != nil {
			t.Fatal(err)
		}
		if got := p.MarkPending("ses_a"); got != (marks.NotPending{}) {
			t.Errorf("MarkPending after a refusal = %#v, want NotPending{}", got)
		}
		if got := retirementsOf(t, 218, p.Tick(hours(218)), names); !slices.Equal(got, []string{"ses_a/c1@218h0m0s"}) {
			t.Errorf("once the refusal took the view back the tick owes retirements %q, want ses_a/c1's", got)
		}
	})
}
