package markcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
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
	Projects    []string `json:"projects"`
	Topics      []string `json:"topics"`
	StatedLogID string   `json:"stated_log_id"`
	Ended       bool     `json:"ended"`
	LeftBy      string   `json:"left_by"`
}

type fanout struct {
	*process
	w      *world
	name   string
	conn   *nats.Conn
	api    bus.JetStreamAPI
	store  *markstore.Store
	watch  *fanoutmarks.Watch
	served *metrics.Registry
	slices [sliceCount]*slice
	runs   []*process
}

func (w *world) startFanout(name string, indexes ...int) *fanout {
	w.t.Helper()
	f := &fanout{w: w, name: name, conn: w.connect(adminName), served: metrics.New()}
	f.api = bus.JetStreamAPI{Requests: f.conn}
	var err error
	f.store, err = markstore.New(f.conn, name, bus.RegisterUnreadableSubjects(f.served))
	require.NoError(w.t, err)
	f.watch = fanoutmarks.NewWatch(probedStore{f.store}, bothOwners, time.Now)
	f.watch.Register(f.served)
	f.process = w.start(w.ages.pass, f.watch.Ask)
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
	s := &slice{fanout: f, index: index, lists: map[string]listEntry{}, newest: map[string]uint64{}}
	testwait.Eventually(f.w.t, "the store of fan-out lets "+f.name+" take over", func() bool {
		ctx, cancel := f.w.context()
		defer cancel()
		return s.takeOver(ctx) == nil
	})
	s.marks = fanoutmarks.New(probedSlice{s}, probedSlice{s}, probedStore{s.store}, time.Now)
	f.slices[index] = s
	f.runs = append(f.runs, f.w.start(f.w.ages.tick, s.step))
	if f.w.withoutMarks {
		return
	}
	f.watch.Attach(s.marks, func(session string) bool { return sliceOf(session) == index })
	f.runs = append(f.runs, f.w.start(f.w.ages.tick, func(ctx context.Context) error {
		defer timed(fmt.Sprintf("Work of slice %d", index))()
		return s.marks.Work(ctx)
	}), f.w.start(f.w.ages.minute, func(context.Context) error {
		if !f.w.withoutMinute {
			s.marks.Minute()
		}
		return nil
	}))
}

type slice struct {
	*fanout
	index int
	marks *fanoutmarks.Marks
	term  uint64

	mu      sync.Mutex
	stores  fanoutmarks.Stores
	cursor  uint64
	saved   uint64
	savedAt time.Time
	lists   map[string]listEntry
	newest  map[string]uint64
	isKnown bool
	isLost  bool
}

func (s *slice) ownerKey() key  { return key{fanoutStore, fmt.Sprintf("slice.%d", s.index)} }
func (s *slice) cursorKey() key { return key{fanoutStore, fmt.Sprintf("cursor.%d", s.index)} }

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
		s.isLost = true
		s.watch.Detach(s.marks)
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
	for {
		goesOn, err := s.copyNext(ctx)
		if err == nil && goesOn && time.Since(s.savedAt) < s.w.ages.tick {
			continue
		}
		if err = errors.Join(err, s.saves(ctx)); err != nil || !goesOn {
			return err
		}
	}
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
	lists := map[string]listEntry{}
	subjects, err := bus.ListSubjects(ctx, s.api, logStore, listPrefix+">")
	for _, subject := range subjects {
		var entry listEntry
		session := strings.TrimPrefix(subject, listPrefix)
		if entry, err = lastList(ctx, s.api, session); err != nil {
			return nil, err
		}
		lists[session] = entry
	}
	return lists, err
}

func lastList(ctx context.Context, api bus.JetStreamAPI, session string) (entry listEntry, err error) {
	stored, err := bus.LastValue(ctx, api, logStore, listPrefix+session, "markcheck")
	if err == nil && stored.Data != nil {
		err = json.Unmarshal(stored.Data, &entry)
	}
	return entry, err
}

func (s *slice) copyNext(ctx context.Context) (bool, error) {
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
		s.mu.Lock()
		s.lists[session] = entry
		s.mu.Unlock()
		s.passes(next.Seq)
		if err := s.w.holds.pass(ctx, s.name+" has passed the list of "+session); err != nil {
			return false, err
		}
		s.marks.ListChanged(session)
		return true, nil
	}
	for _, session := range s.receivers(next.Subject) {
		if sliceOf(session) != s.index {
			continue
		}
		if err := s.copy(ctx, session, next); err != nil {
			return false, err
		}
	}
	s.passes(next.Seq)
	return true, nil
}

const gap = "mail may be missing"

func (s *slice) boundsOfLog(ctx context.Context) (first, last uint64, err error) {
	log, err := s.w.js.Stream(ctx, logStore)
	if err != nil {
		return 0, 0, err
	}
	return log.CachedInfo().State.FirstSeq, log.CachedInfo().State.LastSeq, nil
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
			if followed == topic && !list.Ended {
				receivers = append(receivers, session)
			}
		}
	}
	return receivers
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
	var last cursor
	revision, err := read(ctx, s.api, s.cursorKey(), &last)
	if err == nil {
		_, err = write(ctx, s.conn, s.cursorKey(), cursor{s.Stores().Log, number}, revision)
	}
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

func (s *slice) Passed(_ string, end fanoutmarks.Position) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stores.Log == end.Log && s.cursor >= end.Number
}

func (s *slice) Newest(session string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newest[session], s.isKnown
}

func (s *slice) List(session string) fanoutmarks.List {
	s.mu.Lock()
	defer s.mu.Unlock()
	return listOf(s.lists[session])
}

func listOf(entry listEntry) fanoutmarks.List {
	return fanoutmarks.List{IsStated: entry.ListID != "" && !entry.Ended, IsEnded: entry.Ended, Owner: entry.Owner,
		Projects: entry.Projects, Log: entry.StatedLogID, IsMove: entry.LeftBy != ""}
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

func (s *slice) Answered(ctx context.Context) ([]fanoutmarks.Name, error) {
	prefix := key{fanoutStore, ""}.subject()
	subjects, err := bus.ListSubjects(ctx, s.api, fanoutStore, prefix+native.MarkKindMail+".*.*")
	var names []fanoutmarks.Name
	for _, subject := range subjects {
		if name, ok := native.ParseMarkKey(strings.TrimPrefix(subject, prefix)); ok && sliceOf(name.Session) == s.index {
			names = append(names, fanoutmarks.Name{Owner: name.Owner, Session: name.Session})
		}
	}
	return names, err
}

func (s *slice) Answer(ctx context.Context, owner, session string) (markstore.Value, error) {
	name, err := native.MailKey(owner, session)
	if err != nil {
		return markstore.Value{}, err
	}
	stored, err := bus.LastValue(ctx, s.api, fanoutStore, key{fanoutStore, name}.subject(), s.name)
	return markstore.Value{Data: stored.Data, Revision: stored.Seq}, err
}

func (s *slice) Write(ctx context.Context, change fanoutmarks.Change) error {
	mail, err := native.MailKey(change.Owner, change.Session)
	if err != nil {
		return err
	}
	projects, err := native.ProjectsKey(change.Owner, change.Session)
	if err != nil {
		return err
	}
	answer := nats.NewMsg(key{fanoutStore, mail}.subject())
	answer.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(change.Revision, 10))
	batch := []*nats.Msg{answer}
	state := "removed"
	if change.Answer == nil {
		answer.Header.Set("KV-Operation", "DEL")
		gone := nats.NewMsg(key{fanoutStore, projects}.subject())
		gone.Header.Set("KV-Operation", "DEL")
		batch = append(batch, gone)
	} else {
		state = change.Answer.State
		if answer.Data, err = native.EncodeAnswer(*change.Answer); err != nil {
			return err
		}
	}
	if change.Projects != nil {
		shown := nats.NewMsg(key{fanoutStore, projects}.subject())
		if shown.Data, err = native.EncodeProjects(*change.Projects); err != nil {
			return err
		}
		batch = append(batch, shown)
	}
	owned := nats.NewMsg(key{fanoutStore, fmt.Sprintf("written.%d", s.index)}.subject())
	owned.Data = []byte("{}")
	owned.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(s.term, 10))
	owned.Header.Set("Nats-Expected-Last-Subject-Sequence-Subject", s.ownerKey().subject())
	if err := s.w.holds.pass(ctx, s.name+" writes "+state); err != nil {
		return err
	}
	return publishBatch(ctx, s.conn, append(batch, owned))
}

func publishBatch(ctx context.Context, conn *nats.Conn, batch []*nats.Msg) error {
	id := newID()
	for i, message := range batch {
		message.Header.Set("Nats-Batch-Id", id)
		message.Header.Set("Nats-Batch-Sequence", strconv.Itoa(i+1))
		if i < len(batch)-1 {
			if err := conn.PublishMsg(message); err != nil {
				return err
			}
			continue
		}
		message.Header.Set("Nats-Batch-Commit", "1")
		reply, err := conn.RequestMsgWithContext(ctx, message)
		if err != nil {
			return err
		}
		var stored struct {
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &stored); err != nil {
			return err
		}
		if stored.Error != nil {
			return fmt.Errorf("%w: %w", fanoutmarks.ErrChanged, stored.Error)
		}
	}
	return nil
}

// Record and IsServedByListener read what the read service has stored of a session.
func (s *slice) Record(ctx context.Context, session string) (fanoutmarks.Record, error) {
	record, revision, err := readRecord(ctx, s.api, session)
	if err != nil {
		return fanoutmarks.Record{}, err
	}
	return fanoutmarks.Record{IsMissing: revision == 0, Place: marks.Copy{Number: record.Place, Mailbox: record.Mailbox},
		IsUnfinished: len(record.Unfinished) > 0, Store: record.StatedRecordsID}, nil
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
