//go:build natslive

package markcheck_test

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

// record is what the read service stores of one session.
type record struct {
	Owner           string    `json:"owner"`
	Place           uint64    `json:"place"`
	Mailbox         string    `json:"mailbox"`
	Replaced        []string  `json:"replaced"`
	Unfinished      []string  `json:"unfinished"`
	TakenAt         cursor    `json:"taken_at"`
	StatedRecordsID string    `json:"stated_records_id"`
	Written         time.Time `json:"written"`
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

// silentSince reads when the session was last heard, at the store's leader.
func silentSince(ctx context.Context, api bus.JetStreamAPI, session string) (time.Time, error) {
	var heard time.Time
	_, err := read(ctx, api, presenceKey(session), &heard)
	return heard, err
}

var errStopped = errors.New("the service is stopped")

// reads stands in for the read service (INFRA-8632): it states and renews lists, gives an agent its mail,
// and keeps each session's record and presence.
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

// statement is what a session says at its sign-in.
type statement struct {
	owner            string
	projects, topics []string
	replaces         []string
}

// states writes the session's list and record, and its presence before it answers. It is the answer to
// the call list with start.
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
	end, err := bus.ReadStreamSummary(ctx, r.api, logStore)
	if err != nil {
		return "", err
	}
	stored, revision, err := readRecord(ctx, r.api, session)
	if err != nil {
		return "", err
	}
	stored.Owner, stored.StatedRecordsID, stored.Written = said.owner, stores.Records, time.Now()
	if stored.Mailbox != stores.Mailbox {
		stored.Place, stored.Mailbox = 0, stores.Mailbox
	}
	if len(said.replaces) > 0 {
		stored.Replaced, stored.TakenAt = said.replaces, cursor{stores.Log, end.LastSeq}
	}
	stored.Unfinished = stored.Replaced
	if _, err := write(ctx, r.conn, recordKey(session), stored, revision); err != nil {
		return "", err
	}
	entry := listEntry{ListID: newID(), Owner: said.owner, Projects: said.projects, Topics: said.topics, StatedLogID: stores.Log}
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

// beats is the answer to a heartbeat: whether the list that the session stated stands in the present
// stores. The session states it again where it does not, and hears that mail may be missing.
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
	return entry.ListID == listID && !entry.Ended && entry.StatedLogID == stores.Log &&
		stored.StatedRecordsID == stores.Records && stored.Mailbox == stores.Mailbox, nil
}

// page is what one call for mail gives: the copies above the places of the session and of those that it
// replaced, and whether a copy above a place has gone unread.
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
	given := page{upTo: map[string]uint64{}}
	for _, from := range append(slices.Clone(stored.Unfinished), session) {
		held, _, err := readRecord(ctx, r.api, from)
		if err != nil {
			return page{}, err
		}
		place := held.Place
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
		newest, err := r.newest(ctx, from)
		if err != nil {
			return page{}, err
		}
		first, err := r.firstHeld(ctx)
		if err != nil {
			return page{}, err
		}
		if newest > held.Place && first > held.Place+1 {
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

// newest is fan-out's newest number of the session in the present mailbox.
func (r *reads) newest(ctx context.Context, session string) (uint64, error) {
	stores, err := present(ctx, r.api)
	if err != nil {
		return 0, err
	}
	var last newestCopy
	if _, err := read(ctx, r.api, key{fanoutStore, "newest." + session}, &last); err != nil || last.Mailbox != stores.Mailbox {
		return 0, err
	}
	return last.Number, nil
}

// receipt says that everything of given is handled.
func (r *reads) receipt(ctx context.Context, given page) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for session, number := range given.upTo {
		stored, revision, err := readRecord(ctx, r.api, session)
		if err != nil {
			return err
		}
		stored.Place = max(stored.Place, number)
		if _, err := write(ctx, r.conn, recordKey(session), stored, revision); err != nil {
			return err
		}
	}
	return nil
}

// ends writes the end of the session's list, while the last list is the one that listID names.
func (r *reads) ends(ctx context.Context, session, listID, leftBy string) error {
	if r.isOff.Load() {
		return errStopped
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, err := lastList(ctx, r.api, session)
	if err != nil || entry.ListID != listID || entry.Ended {
		return err
	}
	stores, err := present(ctx, r.api)
	if err != nil {
		return err
	}
	return r.log(ctx, session, listEntry{ListID: listID, Owner: entry.Owner, StatedLogID: stores.Log, Ended: true, LeftBy: leftBy})
}

// pass judges which replaced sessions are finished, and renews each list whose session is heard or marked.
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
	unfinished, err := r.unfinished(ctx, stored)
	if err != nil {
		return err
	}
	if !slices.Equal(unfinished, stored.Unfinished) {
		stored.Unfinished = unfinished
		if revision, err = write(ctx, r.conn, recordKey(session), stored, revision); err != nil {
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
	if err != nil || entry.ListID == "" || entry.Ended {
		return err
	}
	if err := r.log(ctx, session, entry); err != nil {
		return err
	}
	stored.Written = time.Now()
	_, err = write(ctx, r.conn, recordKey(session), stored, revision)
	return err
}

// unfinished are the replaced sessions for which fan-out can still copy, or of which a copy waits.
func (r *reads) unfinished(ctx context.Context, stored record) ([]string, error) {
	var unfinished []string
	for _, former := range stored.Replaced {
		var at cursor
		if _, err := read(ctx, r.api, (&slice{index: sliceOf(former)}).cursorKey(), &at); err != nil {
			return nil, err
		}
		newest, err := r.newest(ctx, former)
		if err != nil {
			return nil, err
		}
		held, _, err := readRecord(ctx, r.api, former)
		if err != nil {
			return nil, err
		}
		if at.Log != stored.TakenAt.Log || at.Number < stored.TakenAt.Number || newest > held.Place {
			unfinished = append(unfinished, former)
		}
	}
	return unfinished, nil
}

func (r *reads) isKept(ctx context.Context, owner, session string) (bool, error) {
	reading, err := r.store.Read(ctx, owner, session)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if standing, _ := reading.Judge(bothOwners); standing.Counts() {
		return true, nil
	}
	heard, err := silentSince(ctx, r.api, session)
	return time.Since(heard) < r.w.ages.silence, err
}

// agent is one session's program. While it is frozen it does nothing.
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
	back     int
	got      []string
	atFreeze []string
	gaps     int
}

// startAgent signs a session in and runs its agent.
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
	isIdle, listID, start := a.isFrozen || a.isAway, a.listID, a.starts
	if a.hasMoved && !isIdle {
		a.back, isIdle = start, true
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
	a.back = max(a.back, start)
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
	return a.reads.receipt(ctx, given)
}

// freezes, starts again and hasReportedBack are what the owner does with its agent.
func (a *agent) freezes() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.isFrozen = true
	a.atFreeze = slices.Clone(a.got)
}

func (a *agent) startsAgain() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.isFrozen = false
	a.starts++
}

// endsSession is the session's own end, which its program sends.
func (a *agent) endsSession() {
	a.w.t.Helper()
	ctx, cancel := a.w.context()
	defer cancel()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.isAway = true
	require.NoError(a.w.t, a.reads.ends(ctx, a.session, a.listID, ""))
}

// follows has the running session state other topics.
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

func (a *agent) hasReportedBack() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.isFrozen && a.back >= a.starts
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

// standing reads the mark of the session under owner.
func (w *world) standing(owner, session string) (marks.Standing, native.Mark) {
	w.t.Helper()
	ctx, cancel := w.context()
	defer cancel()
	store, err := markstore.New(w.admin, "markcheck", nil)
	require.NoError(w.t, err)
	reading, err := store.Read(ctx, owner, session)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		return marks.Unknown, native.Mark{}
	}
	require.NoError(w.t, err)
	return reading.Judge(bothOwners)
}
