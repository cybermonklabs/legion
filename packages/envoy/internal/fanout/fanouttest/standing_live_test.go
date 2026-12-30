//go:build natslive

package fanouttest

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// rowsPlay is a small load of three sessions with a list and four copies each, played by a replica on a
// bucket that fill can have put rows into.
type rowsPlay struct {
	run    ReplicaRun
	rows   map[string]native.FanoutRow
	copies []StoredCopy
}

// filling is what a play's fill takes: put stores a session's row in the bucket, list is the session's
// list in the log, and mail stores a copy in the session's mailbox and gives its number.
type filling struct {
	put  func(session string, row native.FanoutRow) StandingRow
	list func(session string) native.FanoutListEntry
	mail func(session string) uint64
}

const quietSession, changedSession, newSession = "quiet", "changed", "new"

func playRows(t *testing.T, fill func(filling) map[string]StandingRow) rowsPlay {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	ctx := testnats.Context(t)
	if err := MakeStores(ctx, cluster.URLs(), 1<<20); err != nil {
		t.Fatalf("MakeStores: %v", err)
	}
	sessions := []string{quietSession, changedSession, newSession}
	topic := func(session string) string { return "notifications.agent." + session }
	var records []ReplayRecord
	for _, session := range sessions {
		records = append(records, ReplayRecord{List: &ReplayList{Time: stageDay, Session: session, Kind: ListKind, Topics: []string{topic(session)}}})
	}
	for i := range 4 * len(sessions) {
		to := i % len(sessions)
		records = append(records, ReplayRecord{Message: &ReplayMessage{Seq: uint64(100 + i), Time: at(1), Subject: topic(sessions[to]), Source: "agent", DataBytes: 600, To: []int32{int32(to)}}})
	}
	w := readWindow(t, replayOf(t, sessions, records...), Arrangement{Name: "test", Span: time.Hour, Sets: 1})
	conn := testnats.Connect(t, cluster.URL())
	border := time.Now()
	loaded, err := Load(ctx, conn, w, LoadConfig{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	log, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(ctx, conn, legacy, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	states := state.New(kv)
	put := func(session string, row native.FanoutRow) StandingRow {
		answer, err := states.WriteRow(ctx, topology.FanoutSliceOf(session), session, row, 0)
		if err != nil || answer.Outcome != state.Stored {
			t.Fatalf("fill %s's row: %+v, %v", session, answer, err)
		}
		return StandingRow{Row: row, Revision: answer.Seq}
	}
	list := func(session string) native.FanoutListEntry {
		raw, err := log.GetLastMsgForSubject(ctx, native.SessionListPrefix+session)
		if err != nil {
			t.Fatal(err)
		}
		return native.FanoutListEntry{LogSeq: raw.Sequence, FirstSeq: raw.Sequence, StoredAt: raw.Time.UnixNano(), LogID: log.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey],
			WriteID: raw.Header.Get(FixtureListWriteHeader), RecordsID: FixtureRecordsID}
	}
	var filled uint64
	mail := func(session string) uint64 {
		mailbox, err := js.Stream(ctx, native.MailboxStream)
		if err != nil {
			t.Fatal(err)
		}
		writer := copywrite.New(js, copywrite.Config{MailboxID: mailbox.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]})
		stored := make(chan copywrite.Result, 1)
		writer.Known(session, 0, border.UnixNano())
		writer.Send(route.Copy{Session: session, Context: FixtureContext(session), Kind: route.KindMessage, ListSeq: list(quietSession).LogSeq, Change: 1, MessageID: FixtureContext(session), Body: []byte(`{}`)}, route.Message{LogID: list(quietSession).LogID, Seq: 1, StoredAt: border.UnixNano()}, func(r copywrite.Result) { stored <- r })
		r := <-stored
		if err := writer.Close(ctx); err != nil || r.Answer.Outcome != copywrite.Stored {
			t.Fatalf("fill %s's mailbox: %+v, %v", session, r, err)
		}
		filled = max(filled, r.Answer.Seq)
		return r.Answer.Seq
	}
	run, err := RunReplica(ctx, ReplicaConfig{
		URLs: cluster.URLs(), Process: "replica", LogFirst: loaded.FirstSeq, LogLast: loaded.LastSeq, InstructionsFrom: border, GiveUp: time.Minute,
		Rows: fill(filling{put, list, mail}), Known: map[string]int64{quietSession: border.UnixNano(), changedSession: border.UnixNano()},
	})
	if err != nil {
		t.Fatalf("RunReplica: %v", err)
	}
	p := rowsPlay{run: run, rows: map[string]native.FanoutRow{}}
	if p.copies, err = ReadCopies(ctx, cluster.URLs(), filled); err != nil || len(p.copies) != 4*len(sessions) {
		t.Fatalf("%d copies past the filled ones, %v; want the play's %d", len(p.copies), err, 4*len(sessions))
	}
	for _, session := range sessions {
		row, _, err := states.ReadRow(ctx, topology.FanoutSliceOf(session), session)
		if err != nil || row.Copy == 0 || row.List == nil {
			t.Fatalf("%s's row at the end: %+v, %v; want one with a copy and a list", session, row, err)
		}
		p.rows[session] = row
	}
	return p
}

// writes are the replica's row writes of each session in their order: each by its place in the log, and
// whether it failed.
func (p rowsPlay) writes() map[string][]string {
	of := map[string][]string{}
	for _, w := range p.run.RowWrites {
		text := fmt.Sprint(w.LogSeq)
		if w.Failed {
			text += " failed"
		}
		of[w.Session] = append(of[w.Session], text)
	}
	return of
}

func (p rowsPlay) refusals() (refused int64) {
	for _, s := range p.run.Slices {
		refused += s.RowRefusals
	}
	return refused
}

func (p rowsPlay) refusedCopies() (refused int) {
	for _, w := range p.run.Writes {
		if w.Refused {
			refused++
		}
	}
	return refused
}

func TestAReplicaWithoutStandingRowsWritesAsOneWithoutTheField(t *testing.T) {
	without := playRows(t, func(filling) map[string]StandingRow { return nil })
	empty := playRows(t, func(filling) map[string]StandingRow { return map[string]StandingRow{} })
	if got, want := empty.writes(), without.writes(); !maps.EqualFunc(got, want, slices.Equal) || len(want[quietSession]) != 5 {
		t.Fatalf("the row writes with an empty field: %v, and without one: %v; want the same, 5 of each session", got, want)
	}
	for session, row := range without.rows {
		other := empty.rows[session]
		if row.LogSeq != other.LogSeq || row.List.LogSeq != other.List.LogSeq || len(row.Steps) != len(other.Steps) || row.PreviousList != nil || other.PreviousList != nil {
			t.Errorf("%s's last row: %+v and %+v, want the same message and list", session, row, other)
		}
	}
	if without.run.StandingRows+empty.run.StandingRows+without.run.StandingCopies+empty.run.StandingCopies+without.refusedCopies()+empty.refusedCopies() != 0 {
		t.Errorf("a play on empty stores knew %d and %d rows and had %d and %d copies refused, want none", without.run.StandingRows, empty.run.StandingRows, without.refusedCopies(), empty.refusedCopies())
	}
	for _, s := range without.run.Slices {
		if len(s.Passed) > int(without.run.Seconds)+1 {
			t.Errorf("slice %d noted its place %d times in %.1f s, want at most once a second", s.Slice, len(s.Passed), without.run.Seconds)
		}
	}
}

func TestAReplicaReplacesTheRowsThatStandAtItsStart(t *testing.T) {
	const rowsOwnCopy = 1000
	var earlierList string
	stand := func(f filling) map[string]StandingRow {
		quiet, changed := f.list(quietSession), f.list(changedSession)
		earlierList = f.list(newSession).WriteID
		changed.WriteID = earlierList
		rows := map[string]StandingRow{
			quietSession:   f.put(quietSession, native.FanoutRow{LogID: quiet.LogID, MailboxID: "mailbox", MessageID: FixtureContext(quietSession), Copy: rowsOwnCopy, StoredAt: 1, LogSeq: 1, LogTime: 1, List: &quiet, Steps: []uint64{0}}),
			changedSession: f.put(changedSession, native.FanoutRow{LogID: changed.LogID, List: &changed}),
		}
		stands := rows[quietSession]
		stands.Newest = f.mail(quietSession)
		rows[quietSession] = stands
		return rows
	}
	p := playRows(t, stand)
	writes := p.writes()
	if len(writes[quietSession]) != 4 || len(writes[changedSession]) != 5 || len(writes[newSession]) != 5 || p.refusals() != 0 {
		t.Fatalf("the row writes: %v with %d refusals; want none for the list that a row already holds, one for each other list, and no refusal", writes, p.refusals())
	}
	if p.refusedCopies() != 0 || p.run.StandingRows != 2 || p.run.StandingCopies != 1 {
		t.Fatalf("%d refused copies with %d standing rows and %d newest copies, want none with 2 and 1", p.refusedCopies(), p.run.StandingRows, p.run.StandingCopies)
	}
	if row := p.rows[changedSession]; row.PreviousList == nil || row.PreviousList.WriteID != earlierList || row.List.WriteID == earlierList {
		t.Fatalf("the row whose list changed: %+v, want the new list and the one before it", row)
	}
	if row := p.rows[quietSession]; row.Copy >= rowsOwnCopy || !slices.Contains(row.Steps, 1) || slices.Contains(row.Steps, rowsOwnCopy) || row.PreviousList != nil {
		t.Fatalf("the row whose list stands: %+v, want it moved on from the number that the server gave the filled copy, and not from the row's own", row)
	}
	unnamed := playRows(t, func(f filling) map[string]StandingRow {
		stand(f)
		return nil
	})
	if unnamed.refusals() != 2 || unnamed.refusedCopies() != 1 {
		t.Fatalf("a replica that is not told of the two rows and the copy: %d refused rows and %d refused copies, want 2 and 1", unnamed.refusals(), unnamed.refusedCopies())
	}
}
