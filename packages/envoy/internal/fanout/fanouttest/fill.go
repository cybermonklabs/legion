package fanouttest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// fillOpen and fillOpenBytes bound the filled copies that wait for the server's answer. A stream's leader
// puts what waits into one entry of its Raft log, up to 256 KiB, so the server syncs many copies at once.
// fillWriters is how many rows wait for an answer at a time.
const (
	fillOpen      = 8192
	fillOpenBytes = 8 << 20
	fillWriters   = 512
)

// FillStep is one step of a filling, and how long it took.
type FillStep struct {
	Name    string  `json:"name"`
	Seconds float64 `json:"seconds"`
}

// FillRecord is what a filling wrote, for the run's record.
type FillRecord struct {
	Config   FillConfig        `json:"config"`
	Copies   int               `json:"copies"`
	Sessions map[FillPlace]int `json:"sessions"`
	// PerBlock is how many of the sessions that are first quiet in the window lie in one block's bytes.
	PerBlock int `json:"per_block"`
	Rows     int `json:"rows"`
	Replaced int `json:"replaced"`
	// MailboxBytes and BucketBytes are what the servers count for ENVOY_MAILBOXES and envoy_fanout, RowBytes
	// the average that a row takes of it, and LargestRow the largest.
	MailboxBytes uint64     `json:"mailbox_bytes"`
	BucketBytes  uint64     `json:"bucket_bytes"`
	RowBytes     float64    `json:"row_bytes"`
	LargestRow   int64      `json:"largest_row"`
	Steps        []FillStep `json:"steps"`
	// Void says of each filling before this one why its stores were thrown away.
	Void []string `json:"void,omitempty"`
	// Drops is how often the files were dropped from the caches. Dropped is what was left of them after the
	// last time, Play before the first message, and Window at the window's start. After is what was in the
	// cache of the server that led ENVOY_MAILBOXES once the replica had ended.
	Drops   int            `json:"drops"`
	Dropped *CacheReading  `json:"dropped,omitempty"`
	Play    *CacheReading  `json:"play,omitempty"`
	Window  *CacheReading  `json:"window,omitempty"`
	After   *MailboxBlocks `json:"after,omitempty"`
	// Newest is the number of the newest filled copy of each session of the load whose first copy finds it in
	// an old block, and Firsts the first number of each block of ENVOY_MAILBOXES on each server.
	Newest map[string]uint64 `json:"newest,omitempty"`
	Firsts [][]uint64        `json:"firsts,omitempty"`
	// OldSessions are the sessions whose first copy of the run is a quiet one of the window, OldBlocks the old
	// blocks that hold their newest filled copies on the server that led ENVOY_MAILBOXES, and OldBlocksRead
	// those of them that this server had read by the replica's end. It is absent where the run did not look.
	OldSessions   int  `json:"old_sessions"`
	OldBlocks     int  `json:"old_blocks"`
	OldBlocksRead *int `json:"old_blocks_read,omitempty"`
}

func (r *FillRecord) step(name string, began time.Time) {
	r.Steps = append(r.Steps, FillStep{Name: name, Seconds: time.Since(began).Seconds()})
}

// Filled are the stores after a filling: the row that stands for each session, and the number of the newest
// entry of ENVOY_MAILBOXES, past which each is the run's.
type Filled struct {
	Rows     map[string]StandingRow
	LastCopy uint64

	parts   []fillPart
	firsts  [][]uint64
	written *written
}

// placeOf is the part of ENVOY_MAILBOXES to which the block at a place of a server's files belongs, or empty
// for another stream and for a block that came after the filling.
func (f *Filled) placeOf(stream string, server, at int) FillPlace {
	if f == nil || stream != native.MailboxStream || at >= len(f.firsts[server]) {
		return ""
	}
	i := slices.IndexFunc(f.parts, func(p fillPart) bool { return f.firsts[server][at] <= p.last })
	if i < 0 {
		return ""
	}
	return f.parts[i].place
}

// fillStores are the identities and list entries that a filling's copies and rows name.
type fillStores struct {
	mailboxID, logID string
	// lists are the list entries in force, by session.
	lists map[string]native.FanoutListEntry
}

// readStores reads the list entries that stand in the log. A session that the load does not have gets one
// of the same size, which no reader follows.
func (f *Filling) readStores(ctx context.Context, js jetstream.JetStream) (fillStores, error) {
	stores := fillStores{lists: map[string]native.FanoutListEntry{}}
	mailboxes, err := js.Stream(ctx, native.MailboxStream)
	if err != nil {
		return stores, err
	}
	log, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		return stores, err
	}
	stores.mailboxID, stores.logID = mailboxes.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey], log.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	entryOf := func(seq uint64, at time.Time, write string) native.FanoutListEntry {
		return native.FanoutListEntry{LogSeq: seq, FirstSeq: seq, StoredAt: at.UnixNano(), LogID: stores.logID, WriteID: write, RecordsID: FixtureRecordsID}
	}
	last := log.CachedInfo().State.LastSeq
	if last > 0 {
		reader, err := log.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{HeadersOnly: true})
		if err != nil {
			return stores, err
		}
		entries, err := reader.Messages()
		if err != nil {
			return stores, err
		}
		defer entries.Stop()
		for seq := uint64(0); seq < last; {
			entry, err := entries.Next(jetstream.NextContext(ctx))
			if err != nil {
				return stores, fmt.Errorf("read the lists in force: %w", err)
			}
			meta, err := entry.Metadata()
			if err != nil {
				return stores, err
			}
			seq = meta.Sequence.Stream
			if session, isList := strings.CutPrefix(entry.Subject(), native.SessionListPrefix); isList {
				stores.lists[session] = entryOf(seq, meta.Timestamp, entry.Headers().Get(FixtureListWriteHeader))
			}
		}
	}
	for i, s := range f.Sessions {
		if s.Of < 0 {
			stores.lists[s.Name] = entryOf(1, time.Now(), fmt.Sprintf("%032x", 1<<40+i))
		}
	}
	return stores, nil
}

type openCopy struct {
	answer jetstream.PubAckFuture
	bytes  int64
}

// writeCopies writes the filling's copies in their order, each with the number that the plan gives it, and
// gives when each session's newest was sent, in nanoseconds since 1970. It sends no copy again, since
// that would change the order.
func (f *Filling) writeCopies(ctx context.Context, js jetstream.JetStream, stores fillStores) ([]int64, error) {
	largest := slices.MaxFunc(f.Copies, func(a, b FillCopy) int { return int(a.Bytes - b.Bytes) }).Bytes
	pad := bytes.Repeat([]byte{'x'}, int(largest))
	subjects := make([]string, len(f.Sessions))
	for i, s := range f.Sessions {
		var err error
		if subjects[i], err = native.SessionMailboxSubject(s.Name, FixtureContext(s.Name)); err != nil {
			return nil, err
		}
	}
	before, sentAt := make([]uint64, len(f.Sessions)), make([]int64, len(f.Sessions))
	var open []openCopy
	taken, waiting := uint64(0), int64(0)
	take := func() error {
		first := open[0]
		select {
		case ack := <-first.answer.Ok():
			if taken++; ack.Sequence != taken || ack.Duplicate {
				return fmt.Errorf("the server stored the filled copy %d at %d", taken, ack.Sequence)
			}
		case err := <-first.answer.Err():
			return fmt.Errorf("the server refused the filled copy %d: %w", taken+1, err)
		case <-time.After(answerWithin):
			return fmt.Errorf("no answer in %s to the filled copy %d", answerWithin, taken+1)
		case <-ctx.Done():
			return ctx.Err()
		}
		open, waiting = open[1:], waiting-first.bytes
		return nil
	}
	for i, c := range f.Copies {
		session := f.Sessions[c.Session]
		at := time.Now().UnixNano()
		header, err := filledHeader(stores.mailboxID, stores.logID, before[c.Session], max(stores.lists[session.Name].LogSeq, 1), at)
		if err != nil {
			return nil, fmt.Errorf("the filled copy %d: %w", i+1, err)
		}
		msg := &nats.Msg{Subject: subjects[c.Session], Header: header, Data: pad[:c.Bytes]}
		size := storedBytes(msg)
		for len(open) > 0 && (len(open) >= fillOpen || waiting+size > fillOpenBytes) {
			if err := take(); err != nil {
				return nil, err
			}
		}
		answer, err := js.PublishMsgAsync(msg, jetstream.WithRetryAttempts(0))
		if err != nil {
			return nil, fmt.Errorf("send the filled copy %d: %w", i+1, err)
		}
		open, waiting = append(open, openCopy{answer, size}), waiting+size
		before[c.Session], sentAt[c.Session] = uint64(i+1), at
	}
	for len(open) > 0 {
		if err := take(); err != nil {
			return nil, err
		}
	}
	return sentAt, nil
}

// rows are the rows that the replica would have written for the filled copies and the lists in force: the
// number of the newest copy, and those before it, the newest first, with a closing 0 where all fit.
func (f *Filling) rows(stores fillStores, sentAt []int64) []native.FanoutRow {
	numbers := make([][]uint64, len(f.Sessions))
	for i, c := range f.Copies {
		numbers[c.Session] = append(numbers[c.Session], uint64(i+1))
	}
	rows := make([]native.FanoutRow, len(f.Sessions))
	for i, s := range f.Sessions {
		row := &rows[i]
		row.LogID = stores.logID
		if list, ok := stores.lists[s.Name]; ok {
			row.List = &list
		}
		older := len(numbers[i]) - 1
		if older < 0 {
			continue
		}
		row.Copy, row.StoredAt, row.LogTime = numbers[i][older], sentAt[i], sentAt[i]
		row.MailboxID, row.MessageID, row.LogSeq, row.Change = stores.mailboxID, filledMessageID, 1, 1
		row.Steps = numbers[i][:older]
		slices.Reverse(row.Steps)
		if older < stepsMax {
			row.Steps = append(row.Steps, 0)
		}
	}
	return rows
}

// writeRows writes the rows of order, each on the revision that stands, and keeps the new one.
func (f *Filling) writeRows(ctx context.Context, states *state.State, rows []native.FanoutRow, order []int32, revisions []uint64) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	next := make(chan int32)
	var wg sync.WaitGroup
	for range fillWriters {
		wg.Go(func() {
			for i := range next {
				name := f.Sessions[i].Name
				answer, err := states.WriteRow(ctx, topology.FanoutSliceOf(name), name, rows[i], revisions[i])
				if err != nil || answer.Outcome != state.Stored {
					stop(fmt.Errorf("the bucket did not take the row of %s on the revision %d: %+v, %w", name, revisions[i], answer, err))
					continue
				}
				revisions[i] = answer.Seq
			}
		})
	}
	for _, i := range order {
		select {
		case next <- i:
		case <-ctx.Done():
		}
	}
	close(next)
	wg.Wait()
	return context.Cause(ctx)
}

// ErrVoid is a filling during which a lead left the server that was to keep it.
var ErrVoid = errors.New("the filling is void")

// Write writes the filling into the rig's empty mailboxes and bucket, compares both with the plan, and says
// what it did in rec and who leads the streams then. Where server is named, it is to keep the leads that made
// shows: the filling is ErrVoid once one of them moved.
func (f *Filling) Write(ctx context.Context, rig *Rig, server string, made Leads, rec *FillRecord) (*Filled, Leads, error) {
	filled, err := f.write(ctx, rig, rec)
	leads, leadsErr := rig.ReadLeads(ctx)
	if moved := leads.MovedSince(made); server != "" && leadsErr == nil && moved != "" {
		rec.Void = append(rec.Void, moved)
		return nil, leads, fmt.Errorf("%w: %s", ErrVoid, moved)
	}
	if err := errors.Join(err, leadsErr); err != nil {
		return nil, leads, err
	}
	return filled, leads, nil
}

func (f *Filling) write(ctx context.Context, rig *Rig, rec *FillRecord) (*Filled, error) {
	conn, err := nats.Connect(rig.URL(), nats.Name("fanout-pace filling"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	js, err := jetstream.New(conn, jetstream.WithPublishAsyncMaxPending(fillOpen))
	if err != nil {
		return nil, err
	}
	legacy, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		return nil, err
	}
	kv, err := bus.OpenKeyValue(ctx, conn, legacy, native.FanoutBucket)
	if err != nil {
		return nil, err
	}
	began := time.Now()
	stores, err := f.readStores(ctx, js)
	if err != nil {
		return nil, err
	}
	sentAt, err := f.writeCopies(ctx, js, stores)
	if err != nil {
		return nil, err
	}
	rec.step("copies", began)

	w := &written{filling: f, js: js, states: state.New(kv), rows: f.rows(stores, sentAt), revisions: make([]uint64, len(f.Sessions))}
	if w.before, err = holds(ctx, js, rigStreams[2]); err != nil {
		return nil, err
	}
	began = time.Now()
	err = f.writeRows(ctx, w.states, w.rows, f.Rows, w.revisions)
	rec.step("rows", began)
	if err == nil {
		began = time.Now()
		err = f.writeRows(ctx, w.states, w.rows, f.Replaced, w.revisions)
		rec.step("replaced rows", began)
	}
	began = time.Now()
	reading := context.WithoutCancel(ctx)
	held := rig.awaitHeld(reading, map[string]uint64{native.MailboxStream: uint64(len(f.Copies)), rigStreams[2]: slices.Max(w.revisions)})
	if err := errors.Join(err, held, w.measureRows(reading, rec)); err != nil {
		return nil, err
	}
	filled := &Filled{Rows: make(map[string]StandingRow, len(w.rows)), LastCopy: uint64(len(f.Copies)), parts: f.parts, written: w}
	if filled.firsts, err = rig.firstNumbers(ctx, native.MailboxStream); err != nil {
		return nil, err
	}
	if err := w.compare(ctx, filled.firsts); err != nil {
		return nil, fmt.Errorf("the stores do not hold what the filling planned: %w", err)
	}
	rec.step("comparison", began)
	for stream, into := range map[string]*uint64{native.MailboxStream: &rec.MailboxBytes, rigStreams[2]: &rec.BucketBytes} {
		has, err := holds(ctx, js, stream)
		if err != nil {
			return nil, err
		}
		*into = has.Bytes
	}
	rec.Newest, rec.Firsts = map[string]uint64{}, filled.firsts
	for i, s := range f.Sessions {
		filled.Rows[s.Name] = StandingRow{Row: w.rows[i], Revision: w.revisions[i], Newest: w.rows[i].Copy}
		if s.Place == OldLead || s.Place == OldWindow {
			rec.Newest[s.Name] = w.rows[i].Copy
		}
	}
	return filled, nil
}

func holds(ctx context.Context, js jetstream.JetStream, name string) (jetstream.StreamState, error) {
	stream, err := js.Stream(ctx, name)
	if err != nil {
		return jetstream.StreamState{}, fmt.Errorf("read what %s holds: %w", name, err)
	}
	return stream.CachedInfo().State, nil
}

// written is a filling after its rows are written.
type written struct {
	filling *Filling
	js      jetstream.JetStream
	states  *state.State
	rows    []native.FanoutRow
	// revisions are those under which the rows stand, and before what the bucket held before them.
	revisions []uint64
	before    jetstream.StreamState
}

// measureRows says how large the rows are that the bucket holds.
func (w *written) measureRows(ctx context.Context, rec *FillRecord) error {
	bucket, err := w.js.Stream(ctx, rigStreams[2])
	if err != nil {
		return err
	}
	now := bucket.CachedInfo().State
	rows := now.Msgs - w.before.Msgs
	if rows == 0 {
		return nil
	}
	rec.RowBytes = float64(now.Bytes-w.before.Bytes) / float64(rows)
	largest, most := -1, 0
	for i, row := range w.rows {
		if w.revisions[i] != 0 && len(row.Steps) >= most {
			largest, most = i, len(row.Steps)
		}
	}
	if largest < 0 {
		return nil
	}
	raw, err := bucket.GetMsg(ctx, w.revisions[largest])
	if err != nil {
		return fmt.Errorf("read the largest row: %w", err)
	}
	rec.LargestRow = storedBytes(&nats.Msg{Subject: raw.Subject, Header: raw.Header, Data: raw.Data})
	return nil
}

// comparedRows is how many rows of the load's sessions, and as many of all, are compared with the mailboxes.
const comparedRows = 100

// compare holds the plan against the numbers of both streams, a drawn sample of the rows against the
// mailboxes, and the places of the load's newest copies against the servers' real blocks.
func (w *written) compare(ctx context.Context, firsts [][]uint64) error {
	f := w.filling
	mail, err := holds(ctx, w.js, native.MailboxStream)
	if err != nil {
		return err
	}
	if n := uint64(len(f.Copies)); mail.FirstSeq != 1 || mail.LastSeq != n || mail.Msgs != n {
		return fmt.Errorf("%s holds %d copies from %d to %d, want %d from 1 on", native.MailboxStream, mail.Msgs, mail.FirstSeq, mail.LastSeq, n)
	}
	bucket, err := holds(ctx, w.js, rigStreams[2])
	if err != nil {
		return err
	}
	if rows, writes := bucket.Msgs-w.before.Msgs, bucket.LastSeq-w.before.LastSeq; rows != uint64(len(f.Rows)) || writes != uint64(len(f.Rows)+len(f.Replaced)) {
		return fmt.Errorf("%s holds %d rows after %d writes, want %d after %d", native.FanoutBucket, rows, writes, len(f.Rows), len(f.Rows)+len(f.Replaced))
	}
	rng := rand.New(rand.NewPCG(f.Config.Seed, 1))
	loads := slices.IndexFunc(f.Sessions, func(s FillSession) bool { return s.Of < 0 })
	for i := range 2 * comparedRows {
		of := len(f.Sessions)
		if i%2 == 0 {
			of = loads
		}
		if err := w.compareRow(ctx, rng.IntN(of)); err != nil {
			return err
		}
	}
	for server, blocks := range firsts {
		if err := f.checkBlocks(blocks); err != nil {
			return fmt.Errorf("the blocks of %s: %w", memberName(server), err)
		}
	}
	return nil
}

func (w *written) compareRow(ctx context.Context, i int) error {
	name, want := w.filling.Sessions[i].Name, w.rows[i]
	row, revision, err := w.states.ReadRow(ctx, topology.FanoutSliceOf(name), name)
	if err != nil {
		return fmt.Errorf("the row of %s: %w", name, err)
	}
	if revision != w.revisions[i] || !reflect.DeepEqual(row, want) {
		return fmt.Errorf("the row of %s is %+v at %d, want %+v at %d", name, row, revision, want, w.revisions[i])
	}
	if want.Copy == 0 {
		return nil
	}
	mailboxes, err := w.js.Stream(ctx, native.MailboxStream)
	if err != nil {
		return err
	}
	subject, err := native.SessionMailboxSubject(name, FixtureContext(name))
	if err != nil {
		return err
	}
	newest, err := mailboxes.GetLastMsgForSubject(ctx, subject)
	if err != nil {
		return fmt.Errorf("the newest copy of %s: %w", name, err)
	}
	header, err := native.ParseCopyHeader(newest.Header)
	if err != nil {
		return fmt.Errorf("the newest copy of %s: %w", name, err)
	}
	if newest.Sequence != want.Copy || header.MailboxBefore != want.Steps[0] {
		return fmt.Errorf("the newest copy of %s is %d and comes after %d, and its row names %d after %d", name, newest.Sequence, header.MailboxBefore, want.Copy, want.Steps[0])
	}
	if oldest := slices.DeleteFunc(slices.Clone(want.Steps), func(n uint64) bool { return n == 0 }); len(oldest) > 0 {
		raw, err := mailboxes.GetMsg(ctx, oldest[len(oldest)-1])
		if err != nil || raw.Subject != subject {
			return fmt.Errorf("the row of %s names the copy %d, which is not its own: %+v, %w", name, oldest[len(oldest)-1], raw, err)
		}
	}
	return nil
}

// checkBlocks takes the first number of each block, and refuses blocks in which more of the sessions that
// are first quiet in the window share one than the plan says, or in which one of them lies beside a session
// that is first quiet before the window.
func (f *Filling) checkBlocks(firsts []uint64) error {
	in := map[FillPlace]map[int]int{OldLead: {}, OldWindow: {}}
	for i, c := range f.Copies {
		if of := in[f.Sessions[c.Session].Place]; c.Last && of != nil {
			of[blockOf(firsts, uint64(i+1))]++
		}
	}
	for block, sessions := range in[OldWindow] {
		if sessions > f.PerBlock {
			return fmt.Errorf("block %d of %d holds the newest copies of %d sessions that are first quiet in the window, want at most %d", block+1, len(firsts), sessions, f.PerBlock)
		}
		if in[OldLead][block] > 0 {
			return fmt.Errorf("block %d of %d holds the newest copies of sessions that are first quiet in the window and of ones that are so before it", block+1, len(firsts))
		}
	}
	return nil
}

// Known adds to known each session that has a filled copy and got none on the staged day before the run: it
// got its newest at the day's start, as far before start as that lies before the run's.
func (f *Filling) Known(known map[string]int64, start, dayStart, runStart time.Time) {
	at := start.Add(dayStart.Sub(runStart)).UnixNano()
	for _, s := range f.Sessions {
		if _, has := known[s.Name]; !has && s.Copies > 0 {
			known[s.Name] = at
		}
	}
}

// Record starts the filling's part of the run's record.
func (f *Filling) Record() *FillRecord {
	rec := &FillRecord{Config: f.Config, Copies: len(f.Copies), Sessions: map[FillPlace]int{}, PerBlock: f.PerBlock, Rows: len(f.Rows), Replaced: len(f.Replaced)}
	for _, s := range f.Sessions {
		rec.Sessions[s.Place]++
	}
	return rec
}

// CountOldBlocks counts the old blocks that the quiet copies of the played window w need, by the block files
// of server, which led ENVOY_MAILBOXES, and those of them that it had read: more than half of the file is in
// its machine's cache.
func (r FillRecord) CountOldBlocks(w *Window, server string) *FillRecord {
	r.OldSessions, r.OldBlocks, r.OldBlocksRead = 0, 0, nil
	var firsts []uint64
	for i, of := range r.Firsts {
		if memberName(i) == server {
			firsts = of
		}
	}
	if firsts == nil {
		return &r
	}
	needed := map[int]bool{}
	for i, place := range w.places() {
		if place != OldWindow {
			continue
		}
		for set := range w.Arrangement.Sets {
			newest := r.Newest[SetName(w.Sessions[i], set, w.Arrangement.Sets)]
			if newest == 0 {
				continue
			}
			r.OldSessions++
			needed[blockOf(firsts, newest)] = true
		}
	}
	r.OldBlocks = len(needed)
	if r.After != nil && r.After.Server == server {
		read := 0
		for block := range needed {
			if block < len(r.After.Bytes) && 2*r.After.Cached[block] > r.After.Bytes[block] {
				read++
			}
		}
		r.OldBlocksRead = &read
	}
	return &r
}

// blockOf is the place of the block that holds number, among blocks with these first numbers.
func blockOf(firsts []uint64, number uint64) int {
	at, found := slices.BinarySearch(firsts, number)
	if !found {
		at--
	}
	return at
}
