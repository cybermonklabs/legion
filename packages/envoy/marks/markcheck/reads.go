package markcheck

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

type record struct {
	Owner   string `json:"owner"`
	Place   uint64 `json:"place"`
	Mailbox string `json:"mailbox"`
	// OthersPlace is the place up to which the sessions that replaced this one have handled its mail.
	OthersPlace uint64 `json:"others_place"`
	// Unfinished names each session that this one replaced.
	Unfinished      []string  `json:"unfinished"`
	StatedRecordsID string    `json:"stated_records_id"`
	Written         time.Time `json:"written"`
}

// in returns r with its places in mailbox alone.
func (r record) in(mailbox string) record {
	if r.Mailbox != mailbox {
		r.Place, r.OthersPlace, r.Mailbox = 0, 0, mailbox
	}
	return r
}

func recordKey(session string) key { return key{recordsStore, "record." + session} }
func movesKey(session string) key  { return key{recordsStore, "moves." + session} }
func presenceKey(session string) key {
	return key{recordsStore, "presence." + session}
}

func readRecord(ctx context.Context, api bus.JetStreamAPI, session string) (record, uint64, error) {
	var stored record
	revision, err := read(ctx, api, recordKey(session), &stored)
	return stored, revision, err
}

func silentSince(ctx context.Context, api bus.JetStreamAPI, session string) (time.Time, error) {
	var heard time.Time
	_, err := read(ctx, api, presenceKey(session), &heard)
	return heard, err
}

var errStopped = errors.New("the service is stopped")

type reads struct {
	*process
	w     *world
	conn  *nats.Conn
	api   bus.JetStreamAPI
	store *markstore.Store
	isOff atomic.Bool
	mu    sync.Mutex
}

func (w *world) startReads() *reads {
	w.t.Helper()
	r := &reads{w: w, conn: w.connect(adminName)}
	r.api = bus.JetStreamAPI{Requests: r.conn}
	var err error
	r.store, err = markstore.New(r.conn, "reads", nil)
	require.NoError(w.t, err)
	r.process = w.start(w.ages.pass, r.pass)
	return r
}

type statement struct {
	owner    string
	topics   []string
	replaces []string
}

func (r *reads) states(ctx context.Context, session string, said statement) (listID string, err error) {
	if r.isOff.Load() {
		return "", errStopped
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	stores, err := present(ctx, r.api)
	if err != nil {
		return "", err
	}
	stored, revision, err := readRecord(ctx, r.api, session)
	if err != nil {
		return "", err
	}
	stored = stored.in(stores.Mailbox)
	stored.Owner, stored.StatedRecordsID, stored.Written = said.owner, stores.Records, time.Now()
	stored.Unfinished = said.replaces
	if _, err := write(ctx, r.conn, recordKey(session), stored, revision); err != nil {
		return "", err
	}
	entry := listEntry{ListID: newID(), Owner: said.owner, Topics: said.topics, StatedLogID: stores.Log}
	if err := r.log(ctx, session, entry); err != nil {
		return "", err
	}
	return entry.ListID, r.hears(ctx, session)
}

func (r *reads) log(ctx context.Context, session string, entry listEntry) error {
	text, err := json.Marshal(entry)
	if err == nil {
		_, err = r.w.js.Publish(ctx, listPrefix+session, text)
	}
	return err
}

func (r *reads) hears(ctx context.Context, session string) error {
	if err := r.w.holds.pass(ctx, "the presence of "+session); err != nil {
		return err
	}
	for {
		var last time.Time
		revision, err := read(ctx, r.api, presenceKey(session), &last)
		if err == nil {
			_, err = write(ctx, r.conn, presenceKey(session), time.Now(), revision)
		}
		if !isConflict(err) {
			return err
		}
	}
}

func isConflict(err error) bool {
	return err != nil && strings.Contains(err.Error(), "wrong last sequence")
}

func (r *reads) beats(ctx context.Context, session, listID string) (stands bool, err error) {
	if r.isOff.Load() {
		return false, errStopped
	}
	stores, err := present(ctx, r.api)
	if err != nil {
		return false, err
	}
	entry, err := lastList(ctx, r.api, session)
	if err != nil {
		return false, err
	}
	stored, _, err := readRecord(ctx, r.api, session)
	if err != nil {
		return false, err
	}
	if err := r.hears(ctx, session); err != nil {
		return false, err
	}
	return entry.ListID == listID && !entry.Ended && entry.LeadsTo == "" && entry.StatedLogID == stores.Log &&
		stored.StatedRecordsID == stores.Records && stored.Mailbox == stores.Mailbox, nil
}

type page struct {
	texts     []string
	upTo      map[string]uint64
	isMissing bool
}

func (r *reads) mail(ctx context.Context, session string) (page, error) {
	if r.isOff.Load() {
		return page{}, errStopped
	}
	stored, _, err := readRecord(ctx, r.api, session)
	if err != nil {
		return page{}, err
	}
	names, err := unfinished(ctx, r.api, session, stored)
	if err != nil {
		return page{}, err
	}
	given := page{upTo: map[string]uint64{}}
	for _, from := range append(names, session) {
		handled := stored.Place
		if from != session {
			if handled, err = handledOf(ctx, r.api, from); err != nil {
				return page{}, err
			}
		}
		newest, err := newestOf(ctx, r.api, from)
		if err != nil {
			return page{}, err
		}
		place := handled
		for {
			next, err := bus.NextValue(ctx, r.api, mailboxStore, mailboxPrefix+from, place+1)
			if errors.Is(err, bus.ErrNoMessage) {
				break
			}
			if err != nil {
				return page{}, err
			}
			place = next.Seq
			given.texts, given.upTo[from] = append(given.texts, string(next.Data)), next.Seq
		}
		first, err := r.firstHeld(ctx)
		if err != nil {
			return page{}, err
		}
		if newest > handled && first > handled+1 {
			given.isMissing, given.upTo[from] = true, max(newest, place)
		}
	}
	return given, nil
}

func (r *reads) firstHeld(ctx context.Context) (uint64, error) {
	mailbox, err := r.w.js.Stream(ctx, mailboxStore)
	if err != nil {
		return 0, err
	}
	return mailbox.CachedInfo().State.FirstSeq, nil
}

func newestOf(ctx context.Context, api bus.JetStreamAPI, session string) (uint64, error) {
	stores, err := present(ctx, api)
	if err != nil {
		return 0, err
	}
	var last newestCopy
	if _, err := read(ctx, api, key{fanoutStore, "newest." + session}, &last); err != nil || last.Mailbox != stores.Mailbox {
		return 0, err
	}
	return last.Number, nil
}

func (r *reads) receipt(ctx context.Context, session string, given page) error {
	if len(given.upTo) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	stores, err := present(ctx, r.api)
	if err != nil {
		return err
	}
	for from, number := range given.upTo {
		stored, revision, err := readRecord(ctx, r.api, from)
		if err != nil {
			return err
		}
		if from == session {
			stored.Place = max(stored.Place, number)
		} else {
			stored = stored.in(stores.Mailbox)
			stored.OthersPlace = max(stored.OthersPlace, number)
		}
		if _, err := write(ctx, r.conn, recordKey(from), stored, revision); err != nil {
			return err
		}
	}
	return nil
}

func (r *reads) ends(ctx context.Context, session, listID, leftBy string) error {
	if r.isOff.Load() {
		return errStopped
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, err := lastList(ctx, r.api, session)
	if err != nil || entry.ListID != listID || entry.Ended || entry.LeadsTo != "" {
		return err
	}
	stores, err := present(ctx, r.api)
	if err != nil {
		return err
	}
	return r.log(ctx, session, listEntry{ListID: listID, Owner: entry.Owner, StatedLogID: stores.Log, Ended: true, LeftBy: leftBy})
}

func (r *reads) pass(ctx context.Context) error {
	if r.isOff.Load() {
		return nil
	}
	subjects, err := bus.ListSubjects(ctx, r.api, recordsStore, recordKey(">").subject())
	if err != nil {
		return err
	}
	var failures []error
	for _, subject := range subjects {
		session := strings.TrimPrefix(subject, recordKey("").subject())
		if err := r.keeps(ctx, session); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (r *reads) keeps(ctx context.Context, session string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, revision, err := readRecord(ctx, r.api, session)
	if err != nil {
		return err
	}
	for _, former := range stored.Unfinished {
		if err := r.handsOver(ctx, former, session); err != nil {
			return err
		}
	}
	if time.Since(stored.Written) < r.w.ages.renew {
		return nil
	}
	if isKept, err := r.isKept(ctx, stored.Owner, session); !isKept || err != nil {
		return err
	}
	entry, err := lastList(ctx, r.api, session)
	if err != nil || entry.ListID == "" || entry.Ended || entry.LeadsTo != "" {
		return err
	}
	if err := r.log(ctx, session, entry); err != nil {
		return err
	}
	stored.Written = time.Now()
	_, err = write(ctx, r.conn, recordKey(session), stored, revision)
	return err
}

// handsOver has the log lead the mail of former to session once former is gone. The record of session names former before
// that. The handover repeats an end that former wrote itself.
func (r *reads) handsOver(ctx context.Context, former, session string) error {
	entry, err := lastList(ctx, r.api, former)
	if err != nil || entry.LeadsTo != "" {
		return err
	}
	if isKept, err := r.isKept(ctx, entry.Owner, former); isKept || err != nil {
		return err
	}
	entry.LeadsTo, entry.First = session, 0
	entry.Ended, entry.LeftBy = entry.Ended && entry.LeftBy == "", ""
	return r.log(ctx, former, entry)
}

// handledOf returns the place up to which the mail of a replaced session was handled, by itself or by another.
func handledOf(ctx context.Context, api bus.JetStreamAPI, former string) (uint64, error) {
	stores, err := present(ctx, api)
	if err != nil {
		return 0, err
	}
	stored, _, err := readRecord(ctx, api, former)
	stored = stored.in(stores.Mailbox)
	return max(stored.Place, stored.OthersPlace), err
}

// unfinished returns each session whose mailbox is not finished for session, as fanoutmarks.Record says it.
func unfinished(ctx context.Context, api bus.JetStreamAPI, session string, stored record) (names []string, err error) {
	if len(stored.Unfinished) == 0 {
		return nil, nil
	}
	own, err := lastList(ctx, api, session)
	if err != nil {
		return nil, err
	}
	stores, err := present(ctx, api)
	if err != nil {
		return nil, err
	}
	for _, former := range stored.Unfinished {
		end, handover, err := chain(ctx, api, former)
		if err != nil {
			return nil, err
		}
		if end != session {
			continue
		}
		var at, behind cursor
		if _, err := read(ctx, api, (&slice{index: sliceOf(former)}).cursorKey(), &at); err != nil {
			return nil, err
		}
		if _, err := read(ctx, api, behindKey(former), &behind); err != nil {
			return nil, err
		}
		if behind.Log == at.Log {
			at.Number = min(at.Number, behind.Number)
		}
		newest, err := newestOf(ctx, api, former)
		if err != nil {
			return nil, err
		}
		handled, err := handledOf(ctx, api, former)
		if err != nil {
			return nil, err
		}
		if at.Log != stores.Log || at.Number < max(handover, own.First) || newest > handled {
			names = append(names, former)
		}
	}
	return names, nil
}

func (r *reads) isKept(ctx context.Context, owner, session string) (bool, error) {
	reading, err := r.store.Read(ctx, owner, session)
	if err != nil {
		return false, err
	}
	if standing, _ := reading.Judge(bothOwners); standing.Counts() {
		return true, nil
	}
	heard, err := silentSince(ctx, r.api, session)
	return time.Since(heard) < r.w.ages.silence, err
}

type agent struct {
	*process
	w       *world
	reads   *reads
	session string
	said    statement

	mu       sync.Mutex
	isFrozen bool
	isAway   bool
	hasMoved bool
	leaves   bool
	listID   string
	starts   int
	// asked counts the owner's requests for a report, and back is the last one that a heartbeat has followed. question is
	// the id of the last one in the owner's record.
	asked, back int
	question    string
	got         []string
	atFreeze    []string
	gaps        int
}

func (w *world) startAgent(r *reads, session string, said statement) *agent {
	w.t.Helper()
	if said.owner == "" {
		said.owner = ownerA
	}
	a := &agent{w: w, reads: r, session: session, said: said}
	ctx, cancel := w.context()
	defer cancel()
	var err error
	a.listID, err = r.states(ctx, session, said)
	require.NoError(w.t, err)
	a.process = w.start(5*w.ages.tick, a.works)
	return a
}

func (a *agent) works(ctx context.Context) error {
	a.mu.Lock()
	isIdle, listID, asked := a.isFrozen || a.isAway, a.listID, a.asked
	if a.hasMoved && !isIdle {
		a.back, isIdle = asked, true
	}
	a.mu.Unlock()
	if isIdle {
		return nil
	}
	stands, err := a.reads.beats(ctx, a.session, listID)
	if err != nil {
		return err
	}
	if !stands {
		if listID, err = a.reads.states(ctx, a.session, a.said); err != nil {
			return err
		}
	}
	a.mu.Lock()
	if !stands {
		a.listID = listID
		a.gaps++
	}
	if a.isFrozen {
		a.mu.Unlock()
		return nil
	}
	a.back = max(a.back, asked)
	leaves := a.leaves
	a.mu.Unlock()
	if leaves {
		return nil
	}
	given, err := a.reads.mail(ctx, a.session)
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.isFrozen || a.leaves {
		a.mu.Unlock()
		return nil
	}
	a.got = append(a.got, given.texts...)
	if given.isMissing || slices.Contains(given.texts, gap) {
		a.gaps++
	}
	a.mu.Unlock()
	return a.reads.receipt(ctx, a.session, given)
}

func (a *agent) freezes() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.isFrozen = true
	a.atFreeze = slices.Clone(a.got)
}

// startsAgain starts an agent that is frozen, and nothing where it runs. Its next heartbeat answers question.
func (a *agent) startsAgain(question string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.isFrozen {
		a.starts++
	}
	a.isFrozen = false
	a.asks(question)
}

// isAsked makes the next heartbeat of the agent, which runs, the answer to question, unless that is what it was asked last.
func (a *agent) isAsked(question string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.question != question {
		a.asks(question)
	}
}

func (a *agent) asks(question string) { a.asked, a.question = a.asked+1, question }

func (a *agent) endsSession() {
	a.w.t.Helper()
	ctx, cancel := a.w.context()
	defer cancel()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.isAway = true
	require.NoError(a.w.t, a.reads.ends(ctx, a.session, a.listID, ""))
}

func (a *agent) follows(topics ...string) {
	a.w.t.Helper()
	ctx, cancel := a.w.context()
	defer cancel()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.said.topics = topics
	var err error
	a.listID, err = a.reads.states(ctx, a.session, a.said)
	require.NoError(a.w.t, err)
}

func (a *agent) lastQuestion() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.question
}

// lastReport is the question that the agent has answered last, empty until it has answered the last one, and while it sleeps.
func (a *agent) lastReport() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.isFrozen || a.back < a.asked {
		return ""
	}
	return a.question
}

func (a *agent) frozen() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.isFrozen
}

func (a *agent) has(text string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Contains(a.got, text)
}

func (a *agent) set(change func(*agent)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change(a)
}

func (a *agent) heardOfGaps() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gaps
}

func (w *world) standing(owner, session string) (marks.Standing, native.Mark) {
	w.t.Helper()
	store, err := markstore.New(w.admin, "markcheck", nil)
	require.NoError(w.t, err)
	var reading markstore.Reading
	w.asks(func(ctx context.Context) (err error) {
		reading, err = store.Read(ctx, owner, session)
		return err
	})
	return reading.Judge(bothOwners)
}

// asks makes a test's own read again where a server gives no answer, as while a leader changes.
func (w *world) asks(read func(ctx context.Context) error) {
	w.t.Helper()
	var err error
	for range 3 {
		ctx, cancel := w.context()
		err = read(ctx)
		cancel()
		if err == nil {
			return
		}
	}
	require.NoError(w.t, err)
}
