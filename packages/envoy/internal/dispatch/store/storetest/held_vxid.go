package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A held call's write witness. Every moved lock wait has to show that the request that waited and
// the writes the lock protects ran in different transactions. The witness reads pg_locks every
// LockTransactionInterval on a connection of its own, from before the holder takes the lock until
// the call has answered, and records each backend's lock requests that wait: an advisory or a
// relation lock request a holder blocks, with the key it waits on (a relation's key is
// relation/<oid>), and a ROW EXCLUSIVE request on any table, with the keys of the advisory and the
// relation locks the same virtualtransaction holds granted. Both carry the request's
// virtualtransaction.
//
// A write can be shorter than any sampling period, so the witness holds writes back while it
// looks: once the waiter is queued and before the holder lets the lock go, a blocker of its own
// takes SHARE on every table of the database (or on the one table HeldWaitLock.Writes names),
// which conflicts with ROW EXCLUSIVE alone, so reads and row locks go on and every insert, update
// and delete waits, carrying its transaction's virtualtransaction, until the witness has sampled
// the first of the waiting backend's and the blocker lets go. A write counts as protected only where
// it is the waiting backend's own and its virtualtransaction holds the very key that backend
// waited on, the lock a protected write runs under: a held transaction keeps the connection it
// waited on, and a transaction that waited inside itself is on it already. A write of that backend
// whose transaction does not hold the key is recorded apart (Other) and fails the proof with the
// annotation it needs; another backend's write under the same key, a background writer's, is never
// taken for the call's, and where it stands while the waiting backend writes nothing the witness
// gives up and says so. The blocker takes SHARE with NOWAIT, so it never waits on, and never
// deadlocks with, a writer: it tries again until no such table is held.
//
// A few calls read under their lock and write nothing in the transaction that reads, and prove
// their wait by that read in place of a protected write, by name (readWitnessSites,
// HeldWaitLock.ReadingOnly): docs.historyReplacedUnderLock's SELECT on doc_updates (Verification
// v10) and the SELECTs on issues of api.respondWithExistingExternalIssue and
// api.planParentStatusFixUnderLocks. For them the blocker also takes ACCESS EXCLUSIVE on that
// table, so the SELECT's ACCESS SHARE request waits too, carrying its virtualtransaction, the keys
// that transaction holds and the statement pg_stat_activity shows; once a sample has seen it, the
// blocker lets reads of the table go and goes on holding back every write, that table's too, until
// the call answers or writes, while the samples follow the reading transaction until its commit or
// rollback has taken it from pg_locks. Their proof is SeparateRead, never Separate.

// LockTransactionInterval is how often a write witness samples pg_locks.
const LockTransactionInterval = 20 * time.Millisecond

// holdWritesWithin bounds how long the blocker tries to take SHARE on every table before the
// witness gives up: a transaction that already wrote a table before its wait keeps that table from
// it for as long as the wait lasts.
const holdWritesWithin = 2 * time.Second

// LockTransactions is what a write witness saw of the backend that waited behind its holder: the
// key it waited on, the virtualtransaction of each sample of its waiting lock request, and the
// virtualtransaction of each of its own held-back writes after the release whose transaction held
// that key. Other is the virtualtransaction of a held-back write of that backend whose transaction
// held no such key, and Problem why no write could be witnessed. Each list holds every
// virtualtransaction once, in the order first seen.
//
// Reads is set for a call whose witness is a read (HeldWaitLock.ReadingOnly), ReadSite its name: the
// table its protected SELECT reads. Reading is then the virtualtransaction of that backend's
// held-back read of it whose transaction held the key, OtherReads one whose transaction held it
// not, ReadQuery the statement pg_stat_activity showed the backend running while that read was held
// back, ReadHeld how many samples saw the read's transaction hold its lock on the table granted once
// it was let through, and ReadEnded whether a later sample saw every such transaction gone from
// pg_locks, ended by its rollback or commit. Refused is set for a call annotated as refused under
// the lock (HeldWaitLock.Refusing), which writes nothing and has no protected access at all.
type LockTransactions struct {
	PID        uint32
	Key        string
	Waiting    []string
	Writing    []string
	Other      []string
	ReadSite   string
	Reads      string
	Reading    []string
	OtherReads []string
	ReadQuery  string
	ReadHeld   int
	ReadEnded  bool
	Problem    string
	Refused    bool
	Samples    int
	Span       time.Duration
}

func (l LockTransactions) String() string {
	read := ""
	if l.Reads != "" {
		read = fmt.Sprintf("; %s read %s in %v (other reads %v), running %q, its lock held granted in %d samples, ended %t",
			l.ReadSite, l.Reads, l.Reading, l.OtherReads, strings.TrimSpace(l.ReadQuery), l.ReadHeld, l.ReadEnded)
	}
	return fmt.Sprintf("backend %d waited on key %s in virtualtransactions %v and wrote under it in %v (other writes %v%s; refused %t; %d samples over %v)",
		l.PID, l.Key, l.Waiting, l.Writing, l.Other, read, l.Refused, l.Samples, l.Span)
}

// notWriteProof is why l, a read witness's or a refused call's, proves no write identity, or nil
// for a write witness's.
func (l LockTransactions) notWriteProof() error {
	switch {
	case l.Reads != "":
		return fmt.Errorf("backend %d is witnessed by its protected read of %s (HeldWaitLock.ReadingOnly), not by a write: a read witness is no write proof; judge it with SeparateRead or SharedRead", l.PID, l.Reads)
	case l.Refused:
		return fmt.Errorf("backend %d is annotated as refused under its lock (HeldWaitLock.Refusing): it has no protected write, so no virtualtransaction identity of a protected write is proven", l.PID)
	}
	return nil
}

// Separate is nil when the witness saw the waiting request and a write under the waited key, and no
// virtualtransaction in both: the wait ran outside the transaction that writes. Otherwise it says
// what was missing or which virtualtransaction both ran in. A read witness's run or a refused call's
// (HeldWaitLock.ReadingOnly, Refusing) proves no write identity, so Separate always refuses it,
// saying so.
func (l LockTransactions) Separate() error {
	if err := l.notWriteProof(); err != nil {
		return err
	}
	if err := l.seen(); err != nil {
		return err
	}
	for _, vxid := range l.Waiting {
		if slices.Contains(l.Writing, vxid) {
			return fmt.Errorf("backend %d waited for key %s and wrote under it in one virtualtransaction, %s: it waited inside the transaction that writes (waiting %v, writing %v)",
				l.PID, l.Key, vxid, l.Waiting, l.Writing)
		}
	}
	return nil
}

// WroteNothing is nil when the witness saw the waiting request and no write of the waiting
// backend's at all before its call answered, every write held back: what a run of a call annotated
// as refused under its lock (HeldWaitLock.Refusing) proves, beside its age and its hold statement.
// It is no proof of where the call's reads ran.
func (l LockTransactions) WroteNothing() error {
	switch {
	case l.Problem != "":
		return fmt.Errorf("the write witness of backend %d: %s", l.PID, l.Problem)
	case len(l.Waiting) == 0:
		return fmt.Errorf("no sample of %d over %v saw backend %d wait for the held lock", l.Samples, l.Span, l.PID)
	case len(l.Writing)+len(l.Other) > 0:
		return fmt.Errorf("backend %d, which must write nothing under key %s, wrote in %v under it and in %v beside it",
			l.PID, l.Key, l.Writing, l.Other)
	}
	return nil
}

// Shared is nil when the witness saw the waiting request and a write under the waited key, and the
// write's virtualtransaction among the waiting request's: the wait ran inside the transaction that
// writes, the control a build that waits inside BEGIN answers. Otherwise it says what it saw.
func (l LockTransactions) Shared() error {
	if err := l.notWriteProof(); err != nil {
		return err
	}
	if err := l.seen(); err != nil {
		return err
	}
	for _, vxid := range l.Writing {
		if slices.Contains(l.Waiting, vxid) {
			return nil
		}
	}
	return fmt.Errorf("backend %d waited in %v and wrote in %v: no virtualtransaction in both", l.PID, l.Waiting, l.Writing)
}

func (l LockTransactions) seen() error {
	switch {
	case l.Problem != "":
		return fmt.Errorf("the write witness of backend %d: %s", l.PID, l.Problem)
	case len(l.Waiting) == 0:
		return fmt.Errorf("no sample of %d over %v saw backend %d wait for the held lock", l.Samples, l.Span, l.PID)
	case len(l.Writing) == 0 && len(l.Other) > 0:
		return fmt.Errorf("backend %d's first write after the release ran in virtualtransaction %v, which did not hold the key %s it waited on: "+
			"its transaction writes another table before it takes that key; name the table it writes once it holds the key (HeldWaitLock.Writing)",
			l.PID, l.Other, l.Key)
	case len(l.Writing) == 0:
		return fmt.Errorf("no sample of %d over %v saw backend %d write under the key %s it waited on before its call answered", l.Samples, l.Span, l.PID, l.Key)
	}
	return nil
}

// SeparateRead is nil for a read witness's run (HeldWaitLock.ReadingOnly) that saw the waiting
// request; the waiting backend's own SELECT of Reads held back, in a transaction that held the key it
// waited on; that transaction gone from pg_locks before the call answered; no write of the backend
// in it, and none at all unless its site writes later (readWitnessSites); and no virtualtransaction
// both waiting and reading: the wait ran outside the transaction that reads. Otherwise it says what
// was missing or which virtualtransaction both ran in. It refuses a write witness's run, whose proof
// is Separate.
func (l LockTransactions) SeparateRead() error {
	if err := l.readSeen(); err != nil {
		return err
	}
	if !readWitnessSites[l.ReadSite].writesLater {
		if err := l.WroteNothing(); err != nil {
			return err
		}
	}
	for _, vxid := range slices.Concat(l.Writing, l.Other) {
		if slices.Contains(l.Reading, vxid) {
			return fmt.Errorf("backend %d wrote in %s, the transaction it read %s in under key %s: its read is no read-only witness (writing %v, other writes %v, reading %v)",
				l.PID, vxid, l.Reads, l.Key, l.Writing, l.Other, l.Reading)
		}
	}
	if !l.ReadEnded {
		return fmt.Errorf("no sample saw backend %d's reading transaction %v end before its call answered", l.PID, l.Reading)
	}
	for _, vxid := range l.Waiting {
		if slices.Contains(l.Reading, vxid) {
			return fmt.Errorf("backend %d waited for key %s and read %s under it in one virtualtransaction, %s: it waited inside the transaction that reads (waiting %v, reading %v)",
				l.PID, l.Key, l.Reads, vxid, l.Waiting, l.Reading)
		}
	}
	return nil
}

// SharedRead is nil for a read witness's run that saw the waiting request and the backend's SELECT
// of Reads under the waited key, the read's virtualtransaction among the waiting request's: the wait
// ran inside the transaction that reads, the control a build that waits inside BEGIN answers.
// Otherwise it says what it saw.
func (l LockTransactions) SharedRead() error {
	if err := l.readSeen(); err != nil {
		return err
	}
	for _, vxid := range l.Reading {
		if slices.Contains(l.Waiting, vxid) {
			return nil
		}
	}
	return fmt.Errorf("backend %d waited in %v and read %s in %v: no virtualtransaction in both", l.PID, l.Waiting, l.Reads, l.Reading)
}

func (l LockTransactions) readSeen() error {
	switch {
	case l.Reads == "":
		return fmt.Errorf("backend %d has a write witness, not a read witness: judge it with Separate or Shared", l.PID)
	case l.Problem != "":
		return fmt.Errorf("the read witness of backend %d: %s", l.PID, l.Problem)
	case len(l.Waiting) == 0:
		return fmt.Errorf("no sample of %d over %v saw backend %d wait for the held lock", l.Samples, l.Span, l.PID)
	case len(l.Reading) == 0 && len(l.OtherReads) > 0:
		return fmt.Errorf("backend %d read %s in virtualtransaction %v, which did not hold the key %s it waited on: that read is not the one the lock protects",
			l.PID, l.Reads, l.OtherReads, l.Key)
	case len(l.Reading) == 0:
		return fmt.Errorf("no sample of %d over %v saw backend %d read %s under the key %s it waited on before its call answered", l.Samples, l.Span, l.PID, l.Reads, l.Key)
	case !strings.HasPrefix(strings.ToLower(strings.TrimSpace(l.ReadQuery)), "select"):
		return fmt.Errorf("backend %d's held-back read of %s ran %q, not a SELECT", l.PID, l.Reads, l.ReadQuery)
	}
	return nil
}

// RequireSeparate logs what the witness saw and fails t unless Separate is nil.
func (l LockTransactions) RequireSeparate(t testing.TB) {
	t.Helper()
	t.Logf("%s", l)
	if err := l.Separate(); err != nil {
		t.Error(err)
	}
}

// pidLocks is what the witness's samples saw of one backend: the key its waiting lock requests
// waited on, the virtualtransactions of those requests, and those of its held-back writes whose
// transaction held that key (writing) or held it not (other). For a read witness it also keeps those
// of its held-back reads of the read table, split the same way (reading, otherReads), the statement
// the first of them ran (readQuery), how many samples saw a reading transaction hold its lock on the
// table granted (readHeld), and each reading transaction a later sample saw gone (readEnded).
type pidLocks struct {
	key        string
	waiting    []string
	writing    []string
	other      []string
	reading    []string
	otherReads []string
	readQuery  string
	readHeld   int
	readEnded  map[string]bool
}

// writeWitness samples pg_locks for every backend but its own and the holders' (above): what each
// waiter waited on, wrote and, for a read witness, read (pids), and, for each advisory or relation
// key a held-back write's transaction held, when a sample first saw each backend's such write
// (keyWriters). under, where it is set (HeldWaitLock.Under), is the key a protected write's
// transaction holds in place of the key the waiter waited on. readRelation, where it is set
// (HeldWaitLock.ReadingOnly), is the oid of the table whose reads the witness holds back and
// records.
type writeWitness struct {
	blocker      *pgx.Conn
	holders      []uint32
	mu           sync.Mutex
	pids         map[uint32]*pidLocks
	keyWriters   map[string]map[uint32]time.Time
	under        string
	readRelation uint32
	samples      int
	err          error
	started      time.Time
	span         time.Duration
	stop         chan struct{}
	ended        chan struct{}
	// stopping stops the sampler once, whichever of end and the test's cleanup comes first
	// (stopSampling).
	stopping sync.Once
}

// witnessRead is one sample: each lock request that waits of a backend other than the sampler's,
// the holders' ($1) and the blocker's ($2): an advisory, relation or row lock request a holder
// blocks, with its key - a row's is row, since a row wait waits on the holder's transactionid, or on
// a tuple lock behind an earlier waiter - or a ROW EXCLUSIVE request on a table, or an ACCESS SHARE
// request on the read table ($3, 0 where none), with the keys of the advisory and relation locks its
// virtualtransaction holds granted, whether it is such a read, and then the statement its backend
// runs. A transactionid lock names no database, so it alone is read across databases; the holders
// bound it to this test's.
const witnessRead = `
	select l.pid, l.virtualtransaction, b.waits,
	       case when b.waits then array[case l.locktype when 'advisory' then concat_ws('/', l.classid, l.objid, l.objsubid)
	                                                    when 'relation' then 'relation/' || l.relation
	                                                    else 'row' end]
	            else array(select case when k.locktype = 'advisory' then concat_ws('/', k.classid, k.objid, k.objsubid)
	                                   else 'relation/' || k.relation end
	                       from pg_locks k
	                       where k.pid = l.pid and k.virtualtransaction = l.virtualtransaction and k.granted
	                         and k.locktype in ('advisory', 'relation') and k.database = l.database) end,
	       r.reads,
	       case when r.reads then coalesce((select a.query from pg_stat_activity a where a.pid = l.pid), '') else '' end
	from pg_locks l,
	     lateral (select pg_blocking_pids(l.pid) && $1::int[] as waits) b,
	     lateral (select not b.waits and l.locktype = 'relation' and l.relation = $3::oid and l.mode = 'AccessShareLock' as reads) r
	where l.pid is not null and l.pid <> pg_backend_pid() and l.pid <> all($1::int[]) and l.pid <> $2 and not l.granted
	  and (l.database = (select oid from pg_database where datname = current_database()) or l.locktype = 'transactionid')
	  and l.locktype in ('advisory', 'relation', 'transactionid', 'tuple')
	  and (b.waits or (l.locktype = 'relation' and l.mode = 'RowExclusiveLock') or r.reads)`

// readTransactions is what a sample reads of the reading transactions not yet seen to end, the
// virtualtransactions $1 of the backends $2: each one still in pg_locks, and whether it holds its
// lock on the read table ($3) granted. One missing is a transaction that has ended.
const readTransactions = `
	select virtualtransaction, bool_or(locktype = 'relation' and relation = $3::oid and granted)
	from pg_locks where virtualtransaction = any($1::text[]) and pid = any($2::int[])
	group by virtualtransaction`

// startWriteWitness opens the witness's blocker connection and takes its first sample before it
// returns, so sampling starts before the holders, the backends of the connections a test holds the
// lock on, take anything; a goroutine then samples every LockTransactionInterval.
func startWriteWitness(t testing.TB, database *store.Store, holders ...uint32) *writeWitness {
	t.Helper()
	sampler := heldWaitConnection(t, database)
	w := &writeWitness{
		blocker: heldWaitConnection(t, database), holders: holders,
		pids: map[uint32]*pidLocks{}, keyWriters: map[string]map[uint32]time.Time{}, started: time.Now(), stop: make(chan struct{}), ended: make(chan struct{}),
	}
	w.read(sampler)
	go func() {
		defer close(w.ended)
		tick := time.NewTicker(LockTransactionInterval)
		defer tick.Stop()
		for {
			select {
			case <-w.stop:
				w.read(sampler)
				w.mu.Lock()
				w.span = time.Since(w.started)
				w.mu.Unlock()
				return
			case <-tick.C:
				w.read(sampler)
			}
		}
	}()
	// A test that fails before it ends the witness leaves no sampler running past its end: the
	// cleanup, registered after the connections' own, stops it before they close.
	testcleanup.Add(t, func() { w.stopSampling(t) })
	return w
}

// stopSampling stops the sampler after one last sample and waits for it, once: end calls it, and
// so does the test's cleanup.
func (w *writeWitness) stopSampling(t testing.TB) {
	t.Helper()
	w.stopping.Do(func() {
		close(w.stop)
		testwait.Receive(t, "the write witness's sampler to stop", w.ended)
	})
}

func (w *writeWitness) read(conn *pgx.Conn) {
	type lockRow struct {
		pid   uint32
		vxid  string
		waits bool
		keys  []string
		reads bool
		query string
	}
	w.mu.Lock()
	relation := w.readRelation
	w.mu.Unlock()
	rows, err := conn.Query(context.Background(), witnessRead, w.holders, w.blocker.PgConn().PID(), relation)
	var read []lockRow
	if err == nil {
		read, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (lockRow, error) {
			var r lockRow
			err := row.Scan(&r.pid, &r.vxid, &r.waits, &r.keys, &r.reads, &r.query)
			return r, err
		})
	}
	if err == nil && relation != 0 {
		err = w.readEnds(conn, relation)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		if w.err == nil {
			w.err = fmt.Errorf("sample pg_locks: %w", err)
		}
		return
	}
	w.samples++
	for _, r := range read {
		if !r.waits {
			continue
		}
		p := w.pids[r.pid]
		if p == nil {
			p = &pidLocks{readEnded: map[string]bool{}}
			w.pids[r.pid] = p
		}
		if p.key == "" && len(r.keys) == 1 {
			p.key = r.keys[0]
		}
		if !slices.Contains(p.waiting, r.vxid) {
			p.waiting = append(p.waiting, r.vxid)
		}
	}
	for _, r := range read {
		if r.waits {
			continue
		}
		if p := w.pids[r.pid]; p != nil && w.writeKey(p) != "" {
			under := slices.Contains(r.keys, w.writeKey(p))
			into := &p.other
			switch {
			case r.reads && under:
				into = &p.reading
			case r.reads:
				into = &p.otherReads
			case under:
				into = &p.writing
			}
			if r.reads && p.readQuery == "" {
				p.readQuery = r.query
			}
			if !slices.Contains(*into, r.vxid) {
				*into = append(*into, r.vxid)
			}
		}
		if r.reads {
			continue
		}
		for _, key := range r.keys {
			if w.keyWriters[key] == nil {
				w.keyWriters[key] = map[uint32]time.Time{}
			}
			if _, seen := w.keyWriters[key][r.pid]; !seen {
				w.keyWriters[key][r.pid] = time.Now()
			}
		}
	}
}

// writeKey is the key a protected access of p's backend holds: under where it is set, else the key
// p waited on. w.mu is held.
func (w *writeWitness) writeKey(p *pidLocks) string {
	if w.under != "" {
		return w.under
	}
	return p.key
}

// readEnds reads, on the sampler's connection, each reading transaction of a waiting backend not yet
// seen to end (readTransactions): one gone from pg_locks has ended, and one holding its lock on the
// read table granted counts a sample of that lock.
func (w *writeWitness) readEnds(conn *pgx.Conn, relation uint32) error {
	w.mu.Lock()
	var vxids []string
	var pids []uint32
	for pid, p := range w.pids {
		for _, vxid := range slices.Concat(p.reading, p.otherReads) {
			if !p.readEnded[vxid] {
				vxids, pids = append(vxids, vxid), append(pids, pid)
			}
		}
	}
	w.mu.Unlock()
	if len(vxids) == 0 {
		return nil
	}
	rows, err := conn.Query(context.Background(), readTransactions, vxids, pids, relation)
	if err != nil {
		return err
	}
	open := map[string]bool{}
	var vxid string
	var held bool
	if _, err := pgx.ForEachRow(rows, []any{&vxid, &held}, func() error {
		open[vxid] = held
		return nil
	}); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, vxid := range vxids {
		p := w.pids[pids[i]]
		held, still := open[vxid]
		switch {
		case !still:
			p.readEnded[vxid] = true
		case held && slices.Contains(p.reading, vxid):
			p.readHeld++
		}
	}
	return nil
}

// waiting is the first backend in pid order whose waiting request the samples saw, and whether one.
func (w *writeWitness) waiting() (uint32, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var first uint32
	for pid, p := range w.pids {
		if len(p.waiting) > 0 && (first == 0 || pid < first) {
			first = pid
		}
	}
	return first, first != 0
}

// sawWaiting reports whether the samples saw pid wait on the holder.
func (w *writeWitness) sawWaiting(pid uint32) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.pids[pid]
	return p != nil && len(p.waiting) > 0
}

// wrote reports whether the samples saw a held-back write of pid's own since it waited.
func (w *writeWitness) wrote(pid uint32) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.pids[pid]
	return p != nil && len(p.writing)+len(p.other) > 0
}

// readSeen reports whether the samples saw a held-back read of the read table of pid's own since it
// waited.
func (w *writeWitness) readSeen(pid uint32) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.pids[pid]
	return p != nil && len(p.reading)+len(p.otherReads) > 0
}

// stranger is a backend other than pid whose held-back write holds the key a protected write of
// pid's holds (writeKey), and how long ago a sample first saw it, or zero where there is none.
func (w *writeWitness) stranger(pid uint32) (uint32, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.pids[pid]
	if p == nil || w.writeKey(p) == "" {
		return 0, 0
	}
	for other, since := range w.keyWriters[w.writeKey(p)] {
		if other != pid {
			return other, time.Since(since)
		}
	}
	return 0, 0
}

// holdWrites takes SHARE on table, or on every table of the database where table is empty, on the
// blocker's connection, with NOWAIT, again until no such table is held or holdWritesWithin has
// passed, and answers the blocker's transaction, or why it could not take it. Where reads is set, a
// read witness's table, it takes ACCESS EXCLUSIVE on reads instead of SHARE, after a savepoint
// (heldReadSavepoint) that lets it go again (letReadsThrough): every read of that table waits too.
func (w *writeWitness) holdWrites(ctx context.Context, table, reads string) (pgx.Tx, error) {
	tables := pgx.Identifier{table}.Sanitize()
	if table == "" {
		if err := w.blocker.QueryRow(ctx, `
			select coalesce(string_agg(format('%I.%I', schemaname, tablename), ', '), '')
			from pg_tables where schemaname not like 'pg\_%' and schemaname <> 'information_schema'
			  and format('%I.%I', schemaname, tablename)::regclass is distinct from to_regclass(nullif($1::text, ''))
		`, reads).Scan(&tables); err != nil {
			return nil, fmt.Errorf("list the tables to hold the writes of: %w", err)
		}
		if tables == "" {
			return nil, errors.New("the database holds no table")
		}
	}
	hold := `lock table ` + tables + ` in share mode nowait`
	if reads != "" {
		hold += `; savepoint ` + heldReadSavepoint + `; lock table ` + pgx.Identifier{reads}.Sanitize() + ` in access exclusive mode nowait`
	}
	deadline := time.Now().Add(holdWritesWithin)
	var held pgx.Tx
	var failed error
	if err := testwait.InHelper("holdWrites", "the write witness's blocker to hold back every write", func() bool {
		tx, err := w.blocker.Begin(ctx)
		if err != nil {
			failed = fmt.Errorf("begin the write witness's blocker: %w", err)
			return true
		}
		_, err = tx.Exec(ctx, hold)
		if err == nil {
			held = tx
			return true
		}
		_ = tx.Rollback(ctx)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			failed = fmt.Errorf("hold back every write: %w", err)
			return true
		}
		if !time.Now().Before(deadline) {
			failed = fmt.Errorf("a table stayed written for %v, so no write could be held back: %w", holdWritesWithin, err)
			return true
		}
		return false
	}); err != nil {
		return nil, err
	}
	return held, failed
}

// heldReadSavepoint is the savepoint of a read witness's blocker before it takes ACCESS EXCLUSIVE on
// the read table (holdWrites).
const heldReadSavepoint = "witness_held_read"

// letReadsThrough lets the held-back reads of reads go, rolling blocker back to heldReadSavepoint,
// and then holds back that table's writes alone, taking SHARE on it with NOWAIT, again until no
// writer holds it or holdWritesWithin has passed, so a write of the read's own after it is held back
// as every other table's is.
func letReadsThrough(ctx context.Context, blocker pgx.Tx, reads string) error {
	if _, err := blocker.Exec(ctx, `rollback to savepoint `+heldReadSavepoint); err != nil {
		return fmt.Errorf("let the held-back reads of %s through: %w", reads, err)
	}
	hold := `savepoint ` + heldReadSavepoint + `; lock table ` + pgx.Identifier{reads}.Sanitize() + ` in share mode nowait`
	deadline := time.Now().Add(holdWritesWithin)
	var failed error
	if err := testwait.InHelper("letReadsThrough", "the writes of "+reads+" to be held back after its read", func() bool {
		_, err := blocker.Exec(ctx, hold)
		if err == nil {
			return true
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			failed = fmt.Errorf("hold back the writes of %s after its read: %w", reads, err)
			return true
		}
		if _, err := blocker.Exec(ctx, `rollback to savepoint `+heldReadSavepoint); err != nil {
			failed = fmt.Errorf("hold back the writes of %s after its read: %w", reads, err)
			return true
		}
		if !time.Now().Before(deadline) {
			failed = fmt.Errorf("%s stayed written for %v after its read, so its writes could not be held back: %w", reads, holdWritesWithin, err)
			return true
		}
		return false
	}); err != nil {
		return err
	}
	return failed
}

// end stops the sampler after one last sample and answers what it saw of pid, with problem, why no
// access could be witnessed, where there is one, and lock's annotations (ReadingOnly, Refusing).
func (w *writeWitness) end(t testing.TB, pid uint32, problem string, lock HeldWaitLock) *LockTransactions {
	t.Helper()
	w.stopSampling(t)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil && problem == "" {
		problem = w.err.Error()
	}
	l := &LockTransactions{PID: pid, Problem: problem, ReadSite: lock.ReadSite, Reads: lock.Reads, Refused: lock.Refused, Samples: w.samples, Span: w.span}
	if p := w.pids[pid]; p != nil {
		l.Key, l.Waiting, l.Writing, l.Other = w.writeKey(p), p.waiting, p.writing, p.other
		l.Reading, l.OtherReads, l.ReadQuery, l.ReadHeld = p.reading, p.otherReads, p.readQuery, p.readHeld
		l.ReadEnded = len(p.reading) > 0
		for _, vxid := range p.reading {
			l.ReadEnded = l.ReadEnded && p.readEnded[vxid]
		}
	}
	return l
}

// strangerGrace is how long a held-back write of another backend under the waited key may stand
// while the waiting backend has written nothing, before the witness gives up on the call's own
// write: the call that waited does not write there, or writes through another backend, and the
// writes are let through so neither waits on the witness for ever.
const strangerGrace = 500 * time.Millisecond

// releaseWitnessed lets holder's lock go with the writes of lock.Writes, or of every table where it
// is empty, held back, waits until the witness has sampled pid's own first such write since its
// wait, call has answered, or another backend's write under the waited key has stood
// strangerGrace, lets the writes through, and answers call's answer with what the witness saw.
// Only pid's own writes count: a transaction that held its connection from its wait (a held
// transaction, or one that waited inside itself) writes there, and another backend's write under
// the same key is no proof of this call's. A call annotated as refused (lock.Refused) is waited
// for until it answers, and any write of pid's meanwhile is recorded against it. pid's wait must
// already be sampled.
//
// A read witness (lock.Reads, of a site readWitnessSites names) holds back every read of that table
// as well as every write: it waits until the witness has sampled pid's own read of it, then lets the
// reads go and goes on holding back every write, that table's too (letReadsThrough), until the call
// answers or writes, so a write of the call's after its read is recorded against it.
func releaseWitnessed[T any](t testing.TB, w *writeWitness, release func(), lock HeldWaitLock, pid uint32, answered <-chan T) (T, *LockTransactions) {
	t.Helper()
	ctx := context.Background()
	problem := ""
	w.mu.Lock()
	w.under = lock.UnderKey
	w.mu.Unlock()
	if lock.Reads != "" || lock.ReadSite != "" {
		site, named := readWitnessSites[lock.ReadSite]
		if !named || site.table != lock.Reads || lock.Writes != "" || lock.Refused {
			t.Fatalf("a read witness is for the calls readWitnessSites names alone, each reading its one table, with no table written (Writing) and no refusal (Refusing); lock names %q reading %q, writes %q, refused %t",
				lock.ReadSite, lock.Reads, lock.Writes, lock.Refused)
		}
		var relation uint32
		if err := w.blocker.QueryRow(ctx, `select $1::text::regclass::oid`, lock.Reads).Scan(&relation); err != nil {
			t.Fatalf("name the read witness's table %s: %v", lock.Reads, err)
		}
		w.mu.Lock()
		w.readRelation = relation
		w.mu.Unlock()
	}
	blocker, err := w.holdWrites(ctx, lock.Writes, lock.Reads)
	if err != nil {
		problem = err.Error()
	}
	release()
	var answer T
	early := false
	answeredNow := func() bool {
		select {
		case answer = <-answered:
			early = true
		default:
		}
		return early
	}
	switch {
	case blocker == nil:
	case lock.Reads != "":
		testwait.Until(t, fmt.Sprintf("backend %d's read of %s since its wait to be sampled, a write of its own, or its call to answer", pid, lock.Reads), func() (bool, bool) {
			done := answeredNow() || w.readSeen(pid) || w.wrote(pid)
			return done, done
		})
		if !early && !w.wrote(pid) {
			if err := letReadsThrough(ctx, blocker, lock.Reads); err != nil {
				problem = err.Error()
			} else {
				testwait.Until(t, fmt.Sprintf("backend %d's call to answer after its read of %s, or a write of its own", pid, lock.Reads), func() (bool, bool) {
					done := answeredNow() || w.wrote(pid)
					return done, done
				})
			}
		}
	default:
		testwait.Until(t, fmt.Sprintf("backend %d's first write since its wait to be sampled, or its call to answer", pid), func() (bool, bool) {
			if answeredNow() || w.wrote(pid) {
				return true, true
			}
			if other, since := w.stranger(pid); !lock.Refused && since >= strangerGrace {
				problem = fmt.Sprintf("backend %d wrote under the key backend %d waited on, which wrote nothing for %v: "+
					"the call does not write under the lock it waited for on the backend that waited, so this proves nothing of it", other, pid, since)
				return true, true
			}
			return false, false
		})
	}
	if blocker != nil {
		if err := blocker.Rollback(ctx); err != nil {
			t.Fatalf("let the held-back writes through: %v", err)
		}
	}
	if !early {
		answer = testwait.Receive(t, "the held call to answer after its lock was released", answered)
	}
	return answer, w.end(t, pid, problem, lock)
}

// ContendedWrite drives one successful call under contention and witnesses, in pg_locks, the
// virtualtransaction its wait ran in and the one its protected write ran in. On a connection of its
// own a holder takes lock (lock.Take); the write witness samples from before that. It starts call,
// waits until a sample sees a backend's advisory or relation lock request wait on the holder, holds
// every write back and releases the holder at once, long before any deadline of the call's own, and
// answers what call answered once the witness has sampled that backend's first write since its
// wait and let the writes through. A call that answers before its wait is sampled fails the test.
// The caller judges the answer with LockTransactions.Separate (the head: the wait ran outside the
// writing transaction) or Shared (a build that waits inside it), and checks the write committed.
func ContendedWrite[T any](t testing.TB, database *store.Store, lock HeldWaitLock, call func() T) (T, LockTransactions) {
	t.Helper()
	ctx := context.Background()
	holderConn := heldWaitConnection(t, database)
	witness := startWriteWitness(t, database, holderConn.PgConn().PID())
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the contended write's holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := lock.Take(ctx, holder); err != nil {
		t.Fatalf("take the contended write's lock: %v", err)
	}
	answered := make(chan T, 1)
	go func() { answered <- call() }()
	pid := testwait.Until(t, "a sample of pg_locks to see the call wait on the held lock", func() (uint32, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the call answered %+v before a sample saw it wait on the held lock", answer)
		default:
		}
		return witness.waiting()
	})
	answer, seen := releaseWitnessed(t, witness, rollingBack(t, holder), lock, pid, answered)
	return answer, *seen
}

// NamedHoldConnections is database's store over a pool of its own whose every connection shows
// application as its application_name, closed when t ends: a call handed it, or a pool copied from
// its configuration (processes.Register's registry pool), runs every backend under that name, which
// HoldPastTriesNamed samples.
func NamedHoldConnections(t testing.TB, database *store.Store, application string) *store.Store {
	t.Helper()
	config := database.Pool.Config()
	config.ConnConfig.RuntimeParams["application_name"] = application
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the pool named %s: %v", application, err)
	}
	testcleanup.Add(t, pool.Close)
	return &store.Store{Pool: store.NewPool(pool)}
}

// sampleNamedHeldWait is SampleHeldWait for every backend of database whose application_name is
// application, read every 50 ms on a connection of its own: each one's transaction age, and the
// statement each that waits on a lock waiting matches (a lockwaittest condition) waited in
// (HeldWaitSamples.read). It follows a call whose pool closes a connection and opens another
// between two tries, as one whose context ends a try does.
func sampleNamedHeldWait(t testing.TB, database *store.Store, application, waiting string) func() HeldWaitSamples {
	t.Helper()
	return sampleHeldWaiters(t, heldWaitConnection(t, database), "the backends named "+application,
		"application_name = $1", application, waiting, false)
}

// queuedNamed waits until a backend named application queues behind holder, whatever it runs, and
// answers it; a call that answers first fails the test.
func queuedNamed[T any](t testing.TB, database *store.Store, holder pgx.Tx, application string, answered <-chan T) uint32 {
	t.Helper()
	ctx := context.Background()
	return testwait.Until(t, fmt.Sprintf("a backend named %s to queue behind the held lock", application), func() (uint32, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the call answered %+v before a backend named %s queued behind the held lock", answer, application)
		default:
		}
		rows, err := database.Pool.Query(ctx, `
			select pid from pg_stat_activity where datname = current_database() and application_name = $1 order by pid
		`, application)
		if err != nil {
			t.Fatalf("read the sessions named %q: %v", application, err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the sessions named %q: %v", application, err)
		}
		for _, pid := range pids {
			behind, err := QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if behind {
				return pid, true
			}
		}
		return 0, false
	})
}

// HoldPastTriesNamed is HoldPastTries for a call whose backends all run under application
// (NamedHoldConnections) and whose pool may replace its connection between two tries, as a call
// whose deadline ends a try does: it holds lock on its own connection, the write witness sampling
// from before that, starts call, waits for a backend named application to queue behind the holder,
// whatever it runs, so the samples' check is what refuses a wait on another statement than
// lock.Statement, and keeps the lock for HeldWaitSpan while it samples every backend so named. It
// then waits for a backend so named to queue again, holds every write back, releases the lock, and
// answers call's answer once the witness has sampled that backend's first write.
func HoldPastTriesNamed[T any](t testing.TB, database *store.Store, application string, lock HeldWaitLock, call func() T) (T, HeldWaitSamples) {
	t.Helper()
	return holdPastTriesNamed(t, database, application, lockwaittest.WaitingOn("advisory"), lock, call)
}

// HoldPastTriesNamedAnyWait is HoldPastTriesNamed counting a backend so named as waiting where it
// waits for a lock of any kind (lockwaittest.Waiting): an owner's row beside an earlier build as
// well as an advisory key, for a call that waits for either.
func HoldPastTriesNamedAnyWait[T any](t testing.TB, database *store.Store, application string, lock HeldWaitLock, call func() T) (T, HeldWaitSamples) {
	t.Helper()
	return holdPastTriesNamed(t, database, application, lockwaittest.Waiting, lock, call)
}

func holdPastTriesNamed[T any](t testing.TB, database *store.Store, application, waiting string, lock HeldWaitLock, call func() T) (T, HeldWaitSamples) {
	t.Helper()
	ctx := context.Background()
	conn := heldWaitConnection(t, database)
	witness := startWriteWitness(t, database, conn.PgConn().PID())
	holder, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the held-wait holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := lock.Take(ctx, holder); err != nil {
		t.Fatalf("take the held-wait lock: %v", err)
	}
	stop := sampleNamedHeldWait(t, database, application, waiting)
	answered := make(chan T, 1)
	go func() { answered <- call() }()
	pid := queuedNamed(t, database, holder, application, answered)
	t.Logf("backend %d named %s queued behind holder %d; want hold statement %q", pid, application, conn.PgConn().PID(), lock.Statement)
	timer := time.NewTimer(HeldWaitSpan)
	defer timer.Stop()
	select {
	case answer := <-answered:
		samples := stop()
		t.Fatalf("the call answered %+v while its lock was held (%+v)", answer, samples)
	case <-timer.C:
	}
	samples := stop()
	pid = queuedNamed(t, database, holder, application, answered)
	testwait.Until(t, fmt.Sprintf("a sample of pg_locks to see backend %d wait on the held lock", pid), func() (bool, bool) {
		seen := witness.sawWaiting(pid)
		return seen, seen
	})
	answer, seen := releaseWitnessed(t, witness, rollingBack(t, holder), lock, pid, answered)
	samples.Transactions = seen
	return answer, samples
}

// rollingBack is the release of holder's lock by its rollback, failing t where the rollback fails.
func rollingBack(t testing.TB, holder pgx.Tx) func() {
	return func() {
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("release the held lock: %v", err)
		}
	}
}

// WriteWitness is the write witness for a drive whose holders a test runs itself: several holders
// queued one behind another, or a holder that commits work of its own as it lets the lock go.
type WriteWitness struct{ w *writeWitness }

// StartWriteWitness starts sampling pg_locks before any of holders, the backends of the test's own
// holder connections, takes the lock. A request counts as waiting where one of holders blocks it
// (pg_blocking_pids), and a holder is never counted as a waiter, queued or not.
func StartWriteWitness(t testing.TB, database *store.Store, holders ...uint32) *WriteWitness {
	t.Helper()
	return &WriteWitness{startWriteWitness(t, database, holders...)}
}

// Waiting is the first backend, in pid order, that a sample saw wait on a holder, and whether one.
func (w *WriteWitness) Waiting() (uint32, bool) { return w.w.waiting() }

// SawWaiting reports whether a sample saw pid wait on a holder.
func (w *WriteWitness) SawWaiting(pid uint32) bool { return w.w.sawWaiting(pid) }

// WitnessRelease holds back the writes of lock.Writes, or of every table, runs release, the test's
// own step that lets the lock go to pid (the commit or rollback of its last holder), waits until
// the witness has sampled pid's own first held-back write since its wait, the call has answered on
// answered, or another backend's write under the waited key has stood strangerGrace, lets the
// writes through, and answers the call's answer with what the witness saw, ending the witness.
// lock.Take is not used: the test's holders hold the lock. pid's wait must already be sampled
// (SawWaiting).
func WitnessRelease[T any](t testing.TB, w *WriteWitness, lock HeldWaitLock, pid uint32, release func(), answered <-chan T) (T, LockTransactions) {
	t.Helper()
	answer, seen := releaseWitnessed(t, w.w, release, lock, pid, answered)
	return answer, *seen
}

// OwnerWitnessKey is owner's exclusive owner lock (store.LockOwner) as the write witness spells a
// key, pg_locks' classid/objid/objsubid: the lock's two int4 keys, store.OwnerLockNamespace and the
// hashtext of owner's lock key, read as unsigned, and 2 for a two-key lock. It is what
// HeldWaitLock.Under takes for a wait on an owner's row.
func OwnerWitnessKey(t testing.TB, database *store.Store, owner store.Owner) string {
	t.Helper()
	var key string
	if err := database.Pool.QueryRow(context.Background(),
		`select concat_ws('/', $1::int::bigint & 4294967295, hashtext($2::text)::bigint & 4294967295, 2)`,
		store.OwnerLockNamespace, owner.LockKey()).Scan(&key); err != nil {
		t.Fatalf("spell the owner lock of %s as the write witness does: %v", owner.LockKey(), err)
	}
	return key
}

// HeldOwnerRow is owner's row as a writer of a build before owner locks holds it (`for no key
// update`, taking no owner lock), for a waiter that waits for that row outside its transaction in
// statement, its row wait's spelling, and whose protected write holds owner's lock (Under).
func HeldOwnerRow(t testing.TB, database *store.Store, owner store.Owner, statement string) HeldWaitLock {
	t.Helper()
	var table, column string
	switch owner.Kind {
	case store.OwnerProject:
		table, column = "projects", "key"
	case store.OwnerIssue:
		table, column = "issues", "key"
	case store.OwnerArtifact:
		table, column = "artifacts", "id"
	default:
		t.Fatalf("owner %s has no row", owner.LockKey())
	}
	return HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 1 from `+table+` where `+column+`::text = $1 for no key update`, owner.Key)
			return err
		},
		Statement: statement,
	}.Under(OwnerWitnessKey(t, database, owner))
}

// EarlierBuildLive registers a live process of a build before owner locks in database's registry of
// server processes (no owner_lock_protocol), so every owner lock beside it takes the owner's row
// too, until t ends.
func EarlierBuildLive(t testing.TB, database *store.Store) {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, signing_keys, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', now()) returning instance::text
	`).Scan(&instance); err != nil {
		t.Fatalf("register a live process of an earlier build: %v", err)
	}
	testcleanup.Add(t, func() {
		_, _ = database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, instance)
	})
}
