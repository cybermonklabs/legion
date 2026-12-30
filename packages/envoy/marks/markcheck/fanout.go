package markcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	fanoutmarks "github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

const sliceCount = 2

func sliceOf(session string) int {
	if strings.HasPrefix(session, "b") {
		return 1
	}
	return 0
}

type listEntry struct {
	ListID      string   `json:"list_id"`
	Owner       string   `json:"owner"`
	Topics      []string `json:"topics"`
	StatedLogID string   `json:"stated_log_id"`
	Ended       bool     `json:"ended"`
	LeftBy      string   `json:"left_by"`
	LeadsTo     string   `json:"leads_to"`
	First       uint64   `json:"first"`
	number      uint64
}

type fanout struct {
	*process
	w       *world
	name    string
	conn    *nats.Conn
	js      jetstream.JetStream
	api     bus.JetStreamAPI
	store   *markstore.Store
	watch   *fanoutmarks.Watch
	served  *metrics.Registry
	slices  [sliceCount]*slice
	runs    []*process
	asked   atomic.Int64
	lagging sync.Map
}

func (w *world) startFanout(name string, indexes ...int) *fanout {
	w.t.Helper()
	f := &fanout{w: w, name: name, conn: w.connect(adminName), served: metrics.New()}
	f.api = bus.JetStreamAPI{Requests: f.conn, Unreadable: bus.RegisterUnreadableSubjects(f.served)}
	var err error
	f.store, err = markstore.New(f.conn, name, f.api.Unreadable)
	require.NoError(w.t, err)
	f.js, err = jetstream.New(f.conn)
	require.NoError(w.t, err)
	f.watch = fanoutmarks.NewWatch(f.store, f, bothOwners, time.Now)
	f.watch.Register(f.served)
	f.watch.AskEvery, f.watch.ListEvery = w.ages.pass, w.compareEvery()
	f.process = w.runs(f.watch.Run)
	for _, index := range indexes {
		f.takesOver(index)
	}
	return f
}

func (f *fanout) ends() {
	f.process.ends()
	for _, run := range f.runs {
		run.ends()
	}
	f.conn.Close()
}

func (f *fanout) failures() string {
	lines := []string{f.process.String()}
	for _, run := range f.runs {
		lines = append(lines, run.String())
	}
	return strings.Join(lines, "\n")
}

func (f *fanout) takesOver(index int) {
	f.w.t.Helper()
	s := &slice{fanout: f, index: index, lists: map[string]listEntry{}, newest: map[string]uint64{}, owed: map[string][]bus.StreamValue{}}
	testwait.Eventually(f.w.t, "the store of fan-out lets "+f.name+" take over", func() bool {
		ctx, cancel := f.w.context()
		defer cancel()
		return s.takeOver(ctx) == nil
	})
	s.marks = fanoutmarks.New(s, s, s.store, bothOwners, time.Now)
	f.slices[index] = s
	f.runs = append(f.runs, f.w.start(f.w.ages.tick, s.step))
	if f.w.withoutMarks {
		return
	}
	s.marks.CompareEvery = f.w.compareEvery()
	if !f.w.readsAnew {
		s.marks.ReadAnewAfter = math.MaxUint32
	}
	f.watch.Attach(s.marks, func(session string) bool { return sliceOf(session) == index })
	s.answering = f.w.runs(func(ctx context.Context, failed func(error)) {
		s.marks.Run(ctx, func(err error) {
			if errors.Is(err, fanoutmarks.ErrUndecodable) {
				f.api.CountUnreadable(fanoutStore, f.name)
			}
			failed(err)
		})
	})
	f.runs = append(f.runs, s.answering)
}

func (w *world) compareEvery() time.Duration {
	if w.comparesEachMinute {
		return w.ages.minute
	}
	return time.Hour
}

type slice struct {
	*fanout
	index     int
	marks     *fanoutmarks.Marks
	answering *process
	term      uint64

	mu      sync.Mutex
	stores  fanoutmarks.Stores
	cursor  uint64
	saved   uint64
	savedAt time.Time
	lists   map[string]listEntry
	newest  map[string]uint64
	owed    map[string][]bus.StreamValue
	first   uint64
	isKnown bool
	isLost  bool

	lastStored time.Time
}

func (s *slice) ownerKey() key  { return key{fanoutStore, fmt.Sprintf("slice.%d", s.index)} }
func (s *slice) cursorKey() key { return key{fanoutStore, fmt.Sprintf("cursor.%d", s.index)} }

func behindKey(session string) key { return key{fanoutStore, "behind." + session} }

func (s *slice) takeOver(ctx context.Context) error {
	var former string
	revision, err := read(ctx, s.api, s.ownerKey(), &former)
	if err != nil {
		return err
	}
	s.term, err = write(ctx, s.conn, s.ownerKey(), s.name, revision)
	return err
}

type cursor struct {
	Log    string `json:"log"`
	Number uint64 `json:"number"`
}

type newestCopy struct {
	Mailbox string `json:"mailbox"`
	Number  uint64 `json:"number"`
}

var lossKey = key{recordsStore, "losses"}

func present(ctx context.Context, api bus.JetStreamAPI) (fanoutmarks.Stores, error) {
	var losses map[string]string
	if _, err := read(ctx, api, lossKey, &losses); err != nil {
		return fanoutmarks.Stores{}, err
	}
	identity := map[string]string{}
	for _, store := range []string{mailboxStore, logStore, recordsStore} {
		summary, err := bus.ReadStreamSummary(ctx, api, store)
		if err != nil {
			return fanoutmarks.Stores{}, err
		}
		identity[store] = summary.ID + losses[store]
	}
	return fanoutmarks.Stores{Mailbox: identity[mailboxStore], Log: identity[logStore], Records: identity[recordsStore]}, nil
}

func (s *slice) step(ctx context.Context) error {
	if s.isLost {
		return nil
	}
	var owner string
	term, err := read(ctx, s.api, s.ownerKey(), &owner)
	switch {
	case err != nil:
		return err
	case term == 0:
		if err := s.takeOver(ctx); err != nil {
			return err
		}
	case term != s.term:
		s.leaves()
		return nil
	}
	stores, err := present(ctx, s.api)
	if err != nil {
		return err
	}
	if stores != s.Stores() {
		if err := s.begins(ctx, stores); err != nil {
			return err
		}
		s.marks.Started()
	}
	if err := s.catchesUp(ctx); err != nil {
		return err
	}
	for {
		goesOn, err := s.copyNext(ctx)
		if err == nil && s.w.copiesTogether && time.Since(s.lastStored) > togetherFrom {
			err = s.copiesTogether(ctx)
		}
		if err == nil && goesOn && time.Since(s.savedAt) < s.w.ages.tick {
			continue
		}
		if err = errors.Join(err, s.saves(ctx)); err != nil || !goesOn {
			return err
		}
	}
}

func (s *slice) leaves() {
	s.isLost = true
	if s.answering == nil {
		return
	}
	s.watch.Detach(s.marks)
	s.answering.ends()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lists, s.newest, s.isKnown = nil, nil, false
}

func (s *slice) begins(ctx context.Context, stores fanoutmarks.Stores) error {
	var at cursor
	if _, err := read(ctx, s.api, s.cursorKey(), &at); err != nil {
		return err
	}
	if at.Log != stores.Log {
		at = cursor{Log: stores.Log}
	}
	lists, err := s.allLists(ctx)
	if err != nil {
		return err
	}
	newest := map[string]uint64{}
	copied, err := bus.ListSubjects(ctx, s.api, mailboxStore, mailboxPrefix+">")
	if err != nil {
		return err
	}
	kept, err := bus.ListSubjects(ctx, s.api, fanoutStore, key{fanoutStore, "newest.>"}.subject())
	if err != nil {
		return err
	}
	for _, subject := range copied {
		last, err := bus.LastValue(ctx, s.api, mailboxStore, subject, s.name)
		if err != nil {
			return err
		}
		newest[strings.TrimPrefix(subject, mailboxPrefix)] = last.Seq
	}
	for _, subject := range kept {
		session := strings.TrimPrefix(subject, key{fanoutStore, "newest."}.subject())
		var last newestCopy
		if _, err := read(ctx, s.api, key{fanoutStore, "newest." + session}, &last); err != nil {
			return err
		}
		if last.Mailbox == stores.Mailbox {
			newest[session] = max(newest[session], last.Number)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stores, s.cursor, s.saved, s.lists, s.newest, s.isKnown = stores, at.Number, at.Number, lists, newest, true
	return nil
}

func (s *slice) allLists(ctx context.Context) (map[string]listEntry, error) {
	subjects, err := bus.ListSubjects(ctx, s.api, logStore, listPrefix+">")
	if err != nil {
		return nil, err
	}
	entries := make([]listEntry, len(subjects))
	err = sideBySide(len(subjects), func(i int) (err error) {
		entries[i], err = lastList(ctx, s.api, strings.TrimPrefix(subjects[i], listPrefix))
		return err
	})
	lists := map[string]listEntry{}
	for i, subject := range subjects {
		lists[strings.TrimPrefix(subject, listPrefix)] = entries[i]
	}
	return lists, err
}

func sideBySide(n int, act func(i int) error) error {
	failures := make([]error, n)
	slots := make(chan struct{}, 32)
	var all sync.WaitGroup
	for i := range n {
		slots <- struct{}{}
		all.Go(func() {
			defer func() { <-slots }()
			failures[i] = act(i)
		})
	}
	all.Wait()
	return errors.Join(failures...)
}

func lastList(ctx context.Context, api bus.JetStreamAPI, session string) (entry listEntry, err error) {
	stored, err := bus.LastValue(ctx, api, logStore, listPrefix+session, "markcheck")
	if err == nil && stored.Data != nil {
		err = json.Unmarshal(stored.Data, &entry)
	}
	if entry.First == 0 {
		entry.First = stored.Seq
	}
	entry.number = stored.Seq
	return entry, err
}

func chain(ctx context.Context, api bus.JetStreamAPI, session string) (end string, newest uint64, err error) {
	for {
		entry, err := lastList(ctx, api, session)
		if err != nil || entry.LeadsTo == "" {
			return session, newest, err
		}
		session, newest = entry.LeadsTo, max(newest, entry.First)
	}
}

func (s *slice) copyNext(ctx context.Context) (bool, error) {
	s.lastStored = time.Now()
	next, err := bus.NextValue(ctx, s.api, logStore, ">", s.at()+1)
	if err == nil && next.Seq > s.at()+1 && s.at() > 0 || errors.Is(err, bus.ErrNoMessage) {
		first, last, err := s.boundsOfLog(ctx)
		switch {
		case err != nil:
			return false, err
		case first > s.at()+1 && s.at() > 0:
			return true, s.tellsOfTheGap(ctx, first)
		case next.Seq == 0 && last > s.at():
			next, err = bus.NextValue(ctx, s.api, logStore, ">", s.at()+1)
			if errors.Is(err, bus.ErrNoMessage) {
				s.passes(last)
				return false, nil
			}
		case next.Seq == 0:
			s.marks.Progressed()
			return false, nil
		}
		if err != nil {
			return false, err
		}
	} else if err != nil {
		return false, err
	}
	if err := s.w.holds.pass(ctx, fmt.Sprintf("%s copies in slice %d", s.name, s.index)); err != nil {
		return false, err
	}
	if session, isList := strings.CutPrefix(next.Subject, listPrefix); isList {
		var entry listEntry
		if err := json.Unmarshal(next.Data, &entry); err != nil {
			return false, err
		}
		end, _, err := chain(ctx, s.api, session)
		if err != nil {
			return false, err
		}
		entry.number = next.Seq
		s.mu.Lock()
		s.lists[session] = entry
		s.mu.Unlock()
		s.passes(next.Seq)
		if err := s.w.holds.pass(ctx, fmt.Sprintf("%s has passed the list of %s in slice %d", s.name, session, s.index)); err != nil {
			return false, err
		}
		s.marks.ListChanged(session)
		if end != session {
			s.marks.ListChanged(end)
		}
		return true, nil
	}
	for _, session := range s.receivers(next.Subject) {
		if sliceOf(session) != s.index {
			continue
		}
		if isBehind, err := s.leavesBehind(ctx, session, next); isBehind || err != nil {
			if err != nil {
				return false, err
			}
			continue
		}
		if err := s.copy(ctx, session, next); err != nil {
			return false, err
		}
	}
	s.passes(next.Seq)
	s.lastStored = next.Stored
	return true, nil
}

const (
	together     = 32
	togetherFrom = 20 * time.Millisecond
)

func (s *slice) copiesTogether(ctx context.Context) error {
	last := s.at()
	values := make([]bus.StreamValue, together)
	err := sideBySide(together, func(i int) (err error) {
		values[i], err = bus.NextValue(ctx, s.api, logStore, ">", last+1+uint64(i))
		if errors.Is(err, bus.ErrNoMessage) {
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	var sessions []string
	for _, next := range values {
		session, isDirect := strings.CutPrefix(next.Subject, directPrefix)
		if !isDirect || next.Seq != last+1 || slices.Contains(sessions, session) {
			break
		}
		sessions, last = append(sessions, session), next.Seq
	}
	err = sideBySide(len(sessions), func(i int) error {
		if sliceOf(sessions[i]) != s.index {
			return nil
		}
		return s.copy(ctx, sessions[i], values[i])
	})
	if err == nil && len(sessions) > 0 {
		s.passes(last)
	}
	return err
}

const gap = "mail may be missing"

func (s *slice) boundsOfLog(ctx context.Context) (first, last uint64, err error) {
	log, err := s.w.js.Stream(ctx, logStore)
	if err != nil {
		return 0, 0, err
	}
	state := log.CachedInfo().State
	s.mu.Lock()
	defer s.mu.Unlock()
	s.first = state.FirstSeq
	return state.FirstSeq, state.LastSeq, nil
}

func (s *slice) tellsOfTheGap(ctx context.Context, first uint64) error {
	if first <= s.at()+1 {
		return nil
	}
	s.mu.Lock()
	lists := maps.Clone(s.lists)
	s.mu.Unlock()
	for session, list := range lists {
		if sliceOf(session) != s.index || list.Ended {
			continue
		}
		if err := s.copy(ctx, session, bus.StreamValue{Seq: first - 1, Data: []byte(gap)}); err != nil {
			return err
		}
	}
	s.passes(first - 1)
	return nil
}

func (s *slice) receivers(subject string) []string {
	if session, isDirect := strings.CutPrefix(subject, directPrefix); isDirect {
		return []string{session}
	}
	topic := strings.TrimPrefix(subject, topicPrefix)
	s.mu.Lock()
	defer s.mu.Unlock()
	var receivers []string
	for session, list := range s.lists {
		for _, followed := range list.Topics {
			if followed == topic && !list.Ended && list.LeadsTo == "" {
				receivers = append(receivers, session)
			}
		}
	}
	return receivers
}

func (s *slice) leavesBehind(ctx context.Context, session string, message bus.StreamValue) (isBehind bool, err error) {
	s.mu.Lock()
	owed := s.owed[session]
	s.mu.Unlock()
	if _, isLagging := s.lagging.Load(session); !isLagging && len(owed) == 0 {
		return false, nil
	}
	if len(owed) == 0 {
		if err := s.puts(ctx, behindKey(session), cursor{s.Stores().Log, message.Seq - 1}); err != nil {
			return true, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed[session] = append(owed, message)
	return true, nil
}

func (s *slice) catchesUp(ctx context.Context) error {
	s.mu.Lock()
	owed := maps.Clone(s.owed)
	s.mu.Unlock()
	for session, messages := range owed {
		if _, isLagging := s.lagging.Load(session); isLagging {
			continue
		}
		for _, message := range messages {
			if err := s.copy(ctx, session, message); err != nil {
				return err
			}
		}
		if err := s.puts(ctx, behindKey(session), cursor{}); err != nil {
			return err
		}
		s.mu.Lock()
		delete(s.owed, session)
		s.mu.Unlock()
		s.marks.Progressed()
	}
	return nil
}

func (s *slice) puts(ctx context.Context, at key, place cursor) error {
	var last cursor
	revision, err := read(ctx, s.api, at, &last)
	if err == nil {
		_, err = write(ctx, s.conn, at, place, revision)
	}
	return err
}

func (s *slice) copy(ctx context.Context, session string, message bus.StreamValue) error {
	stores := s.Stores()
	ack, err := s.w.publishCopy(ctx, s.conn, session, message.Data, fmt.Sprintf("%s/%d/%s", stores.Log, message.Seq, session))
	if err != nil {
		return err
	}
	kept := key{fanoutStore, "newest." + session}
	var last newestCopy
	revision, err := read(ctx, s.api, kept, &last)
	if err == nil {
		_, err = write(ctx, s.conn, kept, newestCopy{stores.Mailbox, ack}, revision)
	}
	if err != nil {
		return err
	}
	if err := s.w.holds.pass(ctx, s.name+" has copied"); err != nil {
		return err
	}
	s.mu.Lock()
	s.newest[session] = max(s.newest[session], ack)
	s.mu.Unlock()
	s.marks.NewestRose(session)
	return nil
}

func (w *world) publishCopy(ctx context.Context, conn *nats.Conn, session string, data []byte, id string) (uint64, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return 0, err
	}
	ack, err := js.Publish(ctx, mailboxPrefix+session, data, jetstream.WithMsgID(id))
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

func (s *slice) passes(number uint64) {
	s.mu.Lock()
	s.cursor = number
	s.mu.Unlock()
	s.marks.Progressed()
}

func (s *slice) saves(ctx context.Context) error {
	s.savedAt = time.Now()
	number := s.at()
	if number == s.saved {
		return nil
	}
	err := s.puts(ctx, s.cursorKey(), cursor{s.Stores().Log, number})
	if err == nil {
		s.saved = number
	}
	return err
}

func (s *slice) at() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor
}

func (s *slice) Stores() fanoutmarks.Stores {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stores
}

func (s *slice) Passed(session string, end fanoutmarks.Position) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	place := s.cursor
	if owed := s.owed[session]; len(owed) > 0 {
		place = owed[0].Seq - 1
	}
	return s.stores.Log == end.Log && place >= end.Number
}

func (s *slice) Newest(session string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newest[session], s.isKnown
}

func (s *slice) List(session string) fanoutmarks.List {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lists[session].number < s.first {
		return fanoutmarks.List{}
	}
	return listOf(s.lists[session])
}

func listOf(entry listEntry) fanoutmarks.List {
	return fanoutmarks.List{IsStated: entry.ListID != "" && !entry.Ended && entry.LeadsTo == "", IsEnded: entry.Ended, Owner: entry.Owner,
		Log: entry.StatedLogID, IsMove: entry.LeftBy != ""}
}

func (s *slice) LogEnd(ctx context.Context) (fanoutmarks.Position, error) {
	stores, err := present(ctx, s.api)
	if err != nil {
		return fanoutmarks.Position{}, err
	}
	summary, err := bus.ReadStreamSummary(ctx, s.api, logStore)
	return fanoutmarks.Position{Log: stores.Log, Number: summary.LastSeq}, err
}

func (s *slice) FirstHeld(ctx context.Context) (marks.Copy, error) {
	stores, err := present(ctx, s.api)
	if err != nil {
		return marks.Copy{}, err
	}
	info, err := s.w.js.Stream(ctx, mailboxStore)
	if err != nil {
		return marks.Copy{}, err
	}
	return marks.Copy{Number: info.CachedInfo().State.FirstSeq, Mailbox: stores.Mailbox}, nil
}

func (s *slice) LastOfList(ctx context.Context, session string) (fanoutmarks.List, error) {
	entry, err := lastList(ctx, s.api, session)
	return listOf(entry), err
}

// Answered serves every slice of the process.
func (f *fanout) Answered(ctx context.Context) ([]native.MarkKeyName, error) {
	prefix := key{fanoutStore, ""}.subject()
	subjects, err := bus.ListSubjects(ctx, f.api, fanoutStore, prefix+native.MarkKindMail+".*.*")
	if err != nil {
		return nil, err
	}
	var names []native.MarkKeyName
	for _, subject := range subjects {
		if name, ok := native.ParseMarkKey(strings.TrimPrefix(subject, prefix)); ok {
			names = append(names, name)
		}
	}
	return names, nil
}

func (s *slice) Stored(ctx context.Context, name string) (markstore.Value, error) {
	s.asked.Add(1)
	stored, err := bus.LastValue(ctx, s.api, fanoutStore, key{fanoutStore, name}.subject(), s.name)
	return markstore.Value{Data: stored.Data, Revision: stored.Seq}, err
}

// Write can be held between the guard and the message, where the message's own condition is all that protects the key.
// It stands for a process that stands still: its message is sent at its release, however long that takes.
func (s *slice) Write(ctx context.Context, name string, data []byte, revision uint64) error {
	step := "removes " + name
	if data != nil {
		answer, err := native.DecodeAnswer(data)
		if err != nil {
			return err
		}
		step = "writes " + answer.State
	}
	subject := key{fanoutStore, name}.subject()
	message := nats.NewMsg(subject)
	if message.Data = data; data == nil {
		message.Header.Set("KV-Operation", "DEL")
		message.Header.Set(jetstream.MsgTTLHeader, "1h")
	}
	write := func(ctx context.Context, revision uint64) (*jetstream.PubAck, error) {
		isHeld, err := s.w.holds.stops(s.process, s.name+" "+step)
		if err != nil {
			return nil, err
		}
		if isHeld {
			late, cancel := s.w.context()
			defer cancel()
			ctx = late
		}
		return s.js.PublishMsg(ctx, message, jetstream.WithExpectLastSequencePerSubject(revision))
	}
	var err error
	if revision == 0 {
		_, err = bus.CreateIfAbsent(ctx, s.api, fanoutStore, subject, s.name, write)
	} else {
		_, err = write(ctx, revision)
	}
	if refusal := (*jetstream.APIError)(nil); errors.As(err, &refusal) || errors.Is(err, bus.ErrSubjectExists) {
		s.fails(fmt.Errorf("the store refuses %s of %s: %w", name, s.name, err))
		return fmt.Errorf("%w: %w", markstore.ErrChanged, err)
	}
	return err
}

// Record and IsServedByListener read what the read service has stored of a session.
func (s *slice) Record(ctx context.Context, session string) (fanoutmarks.Record, error) {
	record, revision, err := readRecord(ctx, s.api, session)
	if err != nil {
		return fanoutmarks.Record{}, err
	}
	names, err := unfinished(ctx, s.api, session, record)
	if err != nil {
		return fanoutmarks.Record{}, err
	}
	return fanoutmarks.Record{IsMissing: revision == 0, Place: marks.Copy{Number: record.Place, Mailbox: record.Mailbox},
		IsUnfinished: len(names) > 0, Store: record.StatedRecordsID}, nil
}

func (s *slice) IsServedByListener(ctx context.Context, session string) (bool, error) {
	var serves string
	_, err := read(ctx, s.api, movesKey(session), &serves)
	return serves == "listener", err
}

func (s *slice) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("slice %d of %s: cursor %d, newest %v, lists %v", s.index, s.name, s.cursor, s.newest, maps.Collect(maps.All(s.lists)))
}
