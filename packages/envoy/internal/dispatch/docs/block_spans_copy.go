package docs

// The copy of the old block texts into document_block_spans: the arm of the block-index
// reconciliation (ReconcileBlockIndex) that copies every row of document_block_texts that a build
// of an earlier release wrote into document_block_spans, stored by the rule this build's writer
// stores by (refs.HoldTexts), and deletes none. It runs under the reconciliation's own lease
// (BlockIndexLease), so it adds no lease name. Each tick it copies the documents
// document_block_spans_owed names, then, while the copy row (document_block_spans_copy) is
// sweeping, the next documents of document_block_texts keyset on artifact_id, each given its owed
// entry first, and then, while it is verifying, checks document_block_texts against the spans in
// key ranges. Where document_block_texts is gone, as after the contract migration of
// dispatch://INFRA-7288's pull request, it does nothing and logs nothing; on a server below
// PostgreSQL 17, which lacks the transaction_timeout its bounds set, it copies nothing and logs one
// line a tick that says so.
//
// Every transaction of the copy that takes a document's owner lock begins with the server bounds
// statement (copyBoundsStatement), each setting local to the transaction, so the server ends the
// session, and with it every lock, once the transaction passes its bound or waits between two
// statements, whatever the client does. A batch reads, holds and writes under the lock; a version
// over the cap, and a repaired version and its stored form, are planned outside the lock in a
// read-only REPEATABLE READ transaction, and each of their locked batches first checks that the
// document's owed generation is the one the plan read, which every write of either build raises.
// A key whose own text or whose holder's text is over the byte cap is read and written in a
// transaction of its own, whose limits grow with that text (oversizedCopyBytesPerSecond).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The copy's limits. copyBatchRows is the most rows one locked batch writes or reads, dependents
// included, and copyByteCap the most bytes of text it does: a document within both is copied in
// one transaction, a larger one a version a transaction, and a version over either from a plan in
// sub-batches of them. copyByteCap is also the size past which a key is a large key: one whose own
// text or whose holder's text passes it is copied, detached, compared and held in a transaction
// of its own. One comparison of a key at the cap fits the locked statement_timeout
// (TestOneComparisonAtTheByteCapFitsTheLockedDeadline: 74 ms of copyStatementBound's 500 ms for a
// short text at the end of a multibyte holder of 8 MiB, on 2026-12-03 in the issue pod, Postgres
// 18.7). copyRowsPerTick is the most rows one tick writes and the verification sweep checks;
// verifyBatchKeys the most keys of one document a check range compares; copyBatchDeadline the Go
// deadline of a locked batch, which only stops its work early, since the server's bounds
// (copyStatementBound, copyTransactionBound) are the ones that hold. oversizedCopyBytesPerSecond
// is the rate a large key's limits are scaled at (copyLimits.scaled), with a margin of two:
// TestAnOversizedTextIsCopiedInATransactionOfItsOwn measured, in three runs on 2026-12-03 in the
// issue pod, the copy of a 20 MB text at 130 to 175 MB a second, and its slowest transaction of a
// large key, a 9 MB span checked and read back through a 9 MB multibyte holder (substr), at 43 to
// 46 MB a second; one rate scales every step, so it is the slowest, rounded down to 32 MiB a
// second, which gives a 20 MB text limits of 1.19 s and that slowest step 2.6 times its time.
const (
	copyBatchRows                     = 2000
	copyByteCap                 int64 = 8 << 20
	copyRowsPerTick                   = 20000
	verifyBatchKeys                   = 2000
	copyBatchDeadline                 = 500 * time.Millisecond
	oversizedCopyBytesPerSecond int64 = 32 << 20
)

// copyStatementBound, copyTransactionBound and copyIdleBound are a locked batch's server bounds:
// each statement at most 500 ms, the whole transaction at most 800 ms, and at most 200 ms idle
// between two statements. copyListBatch is how many owed entries, and how many documents of the
// sweep, one read lists. copyServerVersion is the least server_version_num the copy runs on:
// PostgreSQL 17, the first release that knows transaction_timeout, which copyBoundsStatement sets
// first, so on an earlier one every transaction of the copy would fail at that statement.
const (
	copyStatementBound   = 500 * time.Millisecond
	copyTransactionBound = 800 * time.Millisecond
	copyIdleBound        = 200 * time.Millisecond
	copyListBatch        = 20
	copyServerVersion    = 170000
)

// copyBoundsStatement is the first statement of every transaction of the copy that writes or takes
// a document's owner lock (dispatch://INFRA-7336/comment/10aed022-050a-4c1c-a672-2792afe9d1b6):
// Postgres ends the session once the transaction passes $1 or waits $3 (copyIdleBound) between two
// statements, a lock wait ends at 500 ms and each statement at $2. transaction_timeout starts its
// timer when it is set, so it is set first. Each setting is local to the transaction (is_local
// true), so a later transaction on the same pool connection gets none of them.
const copyBoundsStatement = `select set_config('transaction_timeout', $1, true),
	set_config('idle_in_transaction_session_timeout', $3, true),
	set_config('lock_timeout', '500ms', true),
	set_config('statement_timeout', $2, true)`

// copyPlanBoundsStatement is the first statement of a plan's read-only transaction, which takes no
// owner lock: each statement at most 30 s, and a lock wait, which only an ACCESS EXCLUSIVE lock
// such as the contract migration's drop can make it, at most 5 s.
const copyPlanBoundsStatement = `select set_config('statement_timeout', '30s', true),
	set_config('lock_timeout', '5s', true),
	set_config('idle_in_transaction_session_timeout', '30s', true)`

// spansReadText is the text a row s of document_block_spans reads as: the contract view's text
// expression (store/testdata/block_texts_contract_2_drop.sql), its own text or the characters of
// its holder's text that its span names; spansReadJoinedText is the same where the statement has
// joined s's holder as hs, which it then reads once. spansDiffer holds for an old row t whose key
// the spans lack, or hold present where t is a deletion or the other way round, or read as another
// text; spansDifferJoined is the same through spansReadJoinedText.
const (
	spansReadText = `coalesce(s.text, (select substr(h.text, s.start + 1, s.length) from document_block_spans h
		where h.artifact_id = s.artifact_id and h.block_id = s.held_in and h.version = s.version))`
	spansReadJoinedText = `coalesce(s.text, substr(hs.text, s.start + 1, s.length))`
	spansDifferPrefix   = `(s.block_id is null
		or (t.text is not null) <> (s.text is not null or s.held_in is not null)
		or t.text is distinct from `
	spansDiffer       = spansDifferPrefix + spansReadText + `)`
	spansDifferJoined = spansDifferPrefix + spansReadJoinedText + `)`
)

// The statements of the copy's batches. Each writes from the old row itself, read in the same
// statement, so no text passes through the server process twice and the old row wins. A statement
// over a batch's keys reaches each key's old row, its spans row and the rows held in it through a
// subquery behind an offset 0, which the planner cannot turn into a join, so it probes each by its
// index and its work is its keys, whatever plan the table's statistics give: joined plainly, the
// planner read every spans row of the document, or every one held in a row of it, for each batch
// (TestEveryCopyStepIsBoundedOnALargeDocument), work that grows with the document.
const (
	// copyVersionRowsStatement reads every key of document $1's versions $2 from
	// document_block_texts, with how document_block_spans stores the same key.
	copyVersionRowsStatement = `
		select t.version, t.block_id, t.text, s.block_id is not null, s.text,
		       coalesce(s.held_in, ''), coalesce(s.start, 0), coalesce(s.length, 0)
		from document_block_texts t
		left join document_block_spans s on s.artifact_id = t.artifact_id and s.block_id = t.block_id and s.version = t.version
		where t.artifact_id = $1 and t.version = any($2::integer[])
		order by t.version, t.block_id`
	// copyOwnStatement stores each key ($2, $3) of document $1 as its own text, its old row's,
	// leaving a key some row of the spans is held in as it is.
	copyOwnStatement = `
		insert into document_block_spans (artifact_id, block_id, version, text)
		select $1::uuid, k.id, k.version, t.text
		from unnest($2::text[], $3::integer[]) as k (id, version)
		cross join lateral (
			select t.text from document_block_texts t
			where t.artifact_id = $1 and t.block_id = k.id and t.version = k.version
			offset 0
		) t
		where not exists (
			select from document_block_spans d where d.artifact_id = $1 and d.version = k.version and d.held_in = k.id
			offset 0
		)
		on conflict (artifact_id, block_id, version) do update set
			text = excluded.text, held_in = null, start = null, length = null`
	// copySpanStatement stores each key ($2, $3) of document $1 as its span ($4, $5, $6), only where
	// the holder's text in the spans, its own, still holds the key's old text at that place.
	copySpanStatement = `
		insert into document_block_spans (artifact_id, block_id, version, held_in, start, length)
		select $1::uuid, r.id, r.version, r.held_in, r.start, r.length
		from unnest($2::text[], $3::integer[], $4::text[], $5::integer[], $6::integer[]) as r (id, version, held_in, start, length)
		cross join lateral (
			select t.text from document_block_texts t
			where t.artifact_id = $1 and t.block_id = r.id and t.version = r.version and t.text is not null
			offset 0
		) t
		cross join lateral (
			select h.text from document_block_spans h
			where h.artifact_id = $1 and h.block_id = r.held_in and h.version = r.version and h.held_in is null and h.text is not null
			offset 0
		) h
		where substr(h.text, r.start + 1, r.length) = t.text
		  and not exists (
			select from document_block_spans d where d.artifact_id = $1 and d.version = r.version and d.held_in = r.id
			offset 0
		  )
		on conflict (artifact_id, block_id, version) do update set
			text = null, held_in = excluded.held_in, start = excluded.start, length = excluded.length
		returning block_id, version`
	// copyDetachSet is the start of copyDetachStatement and copyDetachKeyStatement, up to the
	// condition that chooses their rows: each row of version $2 of document $1 it updates, held in
	// $3, takes a text of its own, its old row's, where one exists, else the text it holds.
	copyDetachSet = `
		update document_block_spans s set
			text = (
				select case when t.block_id is not null then t.text else substr(h.text, s.start + 1, s.length) end
				from document_block_spans h
				left join document_block_texts t on t.artifact_id = $1 and t.block_id = s.block_id and t.version = $2
				where h.artifact_id = $1 and h.block_id = $3 and h.version = $2
			),
			held_in = null, start = null, length = null
		where s.artifact_id = $1 and s.version = $2 and `
	// copyDetachStatement gives at most $4 rows of version $2 of document $1 held in $3 a text of
	// their own (copyDetachSet). The rows are chosen once, in the subquery the array holds, and
	// each is then reached by the primary key, its old row and its holder read for it by theirs, so
	// the statement's work is its rows whatever plan the table's statistics give. Joined to the rows
	// it chose, the update was planned, where the statistics counted the holder's dependents as
	// one, from every row of the version, each compared with every chosen row
	// (TestEveryCopyStepIsBoundedOnALargeDocument). The foreign key of held_in keeps the holder
	// there while a row is held in it.
	copyDetachStatement = copyDetachSet + `s.block_id = any(array(
			select d.block_id from document_block_spans d
			where d.artifact_id = $1 and d.version = $2 and d.held_in = $3
			order by d.block_id limit $4
		))
		returning s.block_id`
	// copyDetachKeyStatement gives row $4 of version $2 of document $1, where it is held in $3, a
	// text of its own (copyDetachSet), reached by the primary key: a dependent whose old text is
	// over the byte cap, which a repair detaches alone.
	copyDetachKeyStatement = copyDetachSet + `s.block_id = $4 and s.held_in = $3
		returning s.block_id`
	// copyHeldCountStatement counts the rows of version $2 of document $1 held in $3, through
	// document_block_spans_held_in.
	copyHeldCountStatement = `
		select count(*) from document_block_spans where artifact_id = $1 and version = $2 and held_in = $3`
	// copyClearReholdStatement sets rehold null on document $1's owed entry where it names version
	// $2, whose stored form is set.
	copyClearReholdStatement = `
		update document_block_spans_owed set rehold = null, rehold_since = null
		where artifact_id = $1 and rehold = $2`
	// copyVerifyCursorStatement moves the verification sweep's cursor to key ($2, $3) of document
	// $1.
	copyVerifyCursorStatement = `
		update document_block_spans_copy set verify_artifact = $1, verify_block = $2, verify_version = $3 where verifying`
	// copyMismatchesStatement adds $1 keys to the copy row's mismatches.
	copyMismatchesStatement = `update document_block_spans_copy set mismatches = mismatches + $1`
	// copyReadBackStatement answers each key ($2, $3) of document $1 whose old row the spans read
	// otherwise, through the contract view's text expression.
	copyReadBackStatement = `
		select k.id, k.version from unnest($2::text[], $3::integer[]) as k (id, version)
		cross join lateral (
			select t.text from document_block_texts t
			where t.artifact_id = $1 and t.block_id = k.id and t.version = k.version
			offset 0
		) t
		left join lateral (
			select s.artifact_id, s.block_id, s.version, s.text, s.held_in, s.start, s.length from document_block_spans s
			where s.artifact_id = $1 and s.block_id = k.id and s.version = k.version
			offset 0
		) s on true
		where ` + spansDiffer
	// copyRangeStatement reads at most $4 keys of document $1's old rows past ($2, $3), each with
	// its own text's bytes and its holder's in the spans, and whether the spans read it otherwise,
	// answered only for a key within the byte cap $5: a large key is compared in a transaction of
	// its own. octet_length reads a stored value's size without reading the value.
	copyRangeStatement = `
		select t.block_id, t.version, coalesce(octet_length(t.text), 0)::bigint, coalesce(octet_length(hs.text), 0)::bigint,
		       case when coalesce(octet_length(t.text), 0) <= $5 and coalesce(octet_length(hs.text), 0) <= $5
		            then ` + spansDifferJoined + ` end
		from document_block_texts t
		left join document_block_spans s on s.artifact_id = t.artifact_id and s.block_id = t.block_id and s.version = t.version
		left join document_block_spans hs on hs.artifact_id = s.artifact_id and hs.block_id = s.held_in and hs.version = s.version
		where t.artifact_id = $1 and (t.block_id, t.version) > ($2::text, $3::integer)
		order by t.block_id, t.version
		limit $4`
)

// The steps of the copy, as copyEvent names them to a test hook and a log line names them.
const (
	copyStepOwedEntry  = "owed entry"
	copyStepCopy       = "copy"
	copyStepSubBatch   = "sub-batch"
	copyStepDetach     = "detach"
	copyStepReplace    = "replace"
	copyStepRepair     = "repair"
	copyStepForm       = "stored form"
	copyStepRehold     = "rehold"
	copyStepCheck      = "check"
	copyStepVerify     = "verify"
	copyStepOwedDelete = "owed delete"
)

// checkStep is the step of a check range or of a large key's comparison: the verification
// sweep's (sweep), or a document's own check before the delete of its entry.
func checkStep(sweep bool) string {
	if sweep {
		return copyStepVerify
	}
	return copyStepCheck
}

// The stages of a step at which it calls its hook: locked once its transaction holds the owner
// lock (or, for the owed entry's, has begun), written once it has written and before its
// read-back, marked once a verification range has marked its document owed, committed and rolled
// back once its transaction has ended; rows read between a plan's read of the rows and its read of
// the generation, planned once a plan is made and before its first batch, and checked once a
// document's last check has passed and before the delete of its entry.
const (
	copyStageLocked     = "locked"
	copyStageWritten    = "written"
	copyStageMarked     = "marked"
	copyStageCommitted  = "committed"
	copyStageRolledBack = "rolled back"
	copyStageRowsRead   = "rows read"
	copyStagePlanned    = "planned"
	copyStageChecked    = "checked"
)

// copyEvent is what the copy hands a test hook: the step and its stage, the document and the
// version (0 for a batch of several), the key of a large key's transaction (for a large holder's
// detach, the holder until it has detached a dependent, and that dependent from then on) and the
// bytes that scale its limits, the rows the step wrote, Held of them as spans, or the keys it
// compared, and the transaction while one is open.
type copyEvent struct {
	Step, Stage string
	Artifact    string
	Version     int
	Block       string
	Bytes       int64
	Rows, Held  int
	Tx          pgx.Tx
}

// blockTextsCopy is the copy arm's own part of the document service: its limits, the test hooks,
// which only a test sets, and the caps it halves after a missed deadline. The zero value copies by
// the constants above.
type blockTextsCopy struct {
	limits copyLimits
	// hold is refs.HoldTexts where it is nil; a test sets one that stores every row as its own
	// text (TestTheBlockTextRuleHoldsTheStatedBytesPerItem's -block-texts-rule-off).
	hold func(ids []string, texts []*string) []refs.BlockSpan
	// now is the clock rehold_since is set from and the age of the oldest is read on; the
	// service's clock where it is nil.
	now func() time.Time
	// duringCopyBatch runs in each locked batch that writes (a copy, a sub-batch, a detach, a
	// replacement, a repair, a stored form batch, the naming of a version in rehold) at each of
	// its stages; an error from it at an open stage rolls the batch back.
	duringCopyBatch func(ctx context.Context, event copyEvent) error
	// duringVerifyRange runs in each check range, the verification sweep's and a document's own
	// check before the delete of its entry, as duringCopyBatch runs in a batch.
	duringVerifyRange func(ctx context.Context, event copyEvent) error
	// duringOversizedCopy runs in each transaction of a large key in place of duringCopyBatch or
	// duringVerifyRange, from its lock to its commit or rollback.
	duringOversizedCopy func(ctx context.Context, event copyEvent) error
	// oversizedGoDeadline is given a large key's scaled Go deadline and answers the one its
	// transaction runs under; the scaled one where it is nil.
	oversizedGoDeadline func(scaled time.Duration) time.Duration
	// duringCopyPlan runs in a plan's read-only transaction between its read of the rows and its
	// read of the generation.
	duringCopyPlan func(ctx context.Context, event copyEvent)
	// duringOwedEntry runs in the sweep's transaction that gives a document its owed entry and in
	// the guarded delete of an entry, as duringCopyBatch runs in a batch, and once before the
	// delete's transaction begins (copyStageChecked).
	duringOwedEntry func(ctx context.Context, event copyEvent) error
	// stopCopy is given each step once its transaction has committed and each plan once it is
	// made; where it answers true, the tick ends there, as a stop of the process would end it.
	stopCopy func(event copyEvent) bool
	// serverVersion is given the server_version_num a tick read and answers the one the tick goes
	// by; the read one where it is nil.
	serverVersion func(read int) int

	mu sync.Mutex
	// sizes is, by document, the cap of its batches and the keys of its check ranges that a
	// missed deadline halved; a document holds none until one does.
	sizes map[string]copySizes
}

// copyLimits is the copy's limits, each the constant of the same name where it is zero. Only a
// test sets one.
type copyLimits struct {
	batchRows               int
	byteCap                 int64
	rowsPerTick             int
	verifyKeys              int
	deadline                time.Duration
	rangeDeadline           time.Duration
	oversizedBytesPerSecond int64
}

func (l copyLimits) rows() int                    { return cmp.Or(l.batchRows, copyBatchRows) }
func (l copyLimits) cap() int64                   { return cmp.Or(l.byteCap, copyByteCap) }
func (l copyLimits) perTick() int                 { return cmp.Or(l.rowsPerTick, copyRowsPerTick) }
func (l copyLimits) keys() int                    { return cmp.Or(l.verifyKeys, verifyBatchKeys) }
func (l copyLimits) batchDeadline() time.Duration { return cmp.Or(l.deadline, copyBatchDeadline) }
func (l copyLimits) checkDeadline() time.Duration {
	return cmp.Or(l.rangeDeadline, l.deadline, copyBatchDeadline)
}

// scaled is a large key's limit for bytes of text: twice the time oversizedCopyBytesPerSecond
// gives it.
func (l copyLimits) scaled(bytes int64) time.Duration {
	rate := cmp.Or(l.oversizedBytesPerSecond, oversizedCopyBytesPerSecond)
	return time.Duration(2 * bytes * int64(time.Second) / rate)
}

// copySizes is one document's halved cap of batch rows and of check keys, 0 for the full one.
type copySizes struct{ rows, keys int }

// capOf is the rows one batch of document writes: copyBatchRows, or what a missed deadline halved
// it to, and never more than one tick copies.
func (c *blockTextsCopy) capOf(document string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return min(cmp.Or(c.sizes[document].rows, c.limits.rows()), c.limits.perTick())
}

// keysOf is the keys one check range of document compares.
func (c *blockTextsCopy) keysOf(document string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cmp.Or(c.sizes[document].keys, c.limits.keys())
}

// halve halves document's cap of batch rows (keys false) or of check keys (keys true), down to
// one, after a batch or a range of it passed its deadline.
func (c *blockTextsCopy) halve(document string, keys bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sizes == nil {
		c.sizes = map[string]copySizes{}
	}
	sizes := c.sizes[document]
	if keys {
		sizes.keys = max(1, cmp.Or(sizes.keys, c.limits.keys())/2)
		c.sizes[document] = sizes
		return sizes.keys
	}
	sizes.rows = max(1, min(cmp.Or(sizes.rows, c.limits.rows()), c.limits.perTick())/2)
	c.sizes[document] = sizes
	return sizes.rows
}

// forget drops what a missed deadline halved for document, once its copy is done.
func (c *blockTextsCopy) forget(document string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.sizes, document)
}

// forgetKeys drops what a missed deadline halved of document's check ranges, once the
// verification sweep has passed the document. What one halved of its batches stays until its copy
// is done (forget): the sweep passes an owed document without checking it, and the copy's next
// tick must still retry that document at the halved cap.
func (c *blockTextsCopy) forgetKeys(document string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch sizes, found := c.sizes[document]; {
	case !found:
	case sizes.rows == 0:
		delete(c.sizes, document)
	default:
		sizes.keys = 0
		c.sizes[document] = sizes
	}
}

func (c *blockTextsCopy) holdTexts(ids []string, texts []*string) []refs.BlockSpan {
	if c.hold != nil {
		return c.hold(ids, texts)
	}
	return refs.HoldTexts(ids, texts)
}

// BlockTextsCopied is what one tick of the copy arm did (copyBlockTexts), as its log line gives
// it. Absent is a tick that found document_block_texts gone and did nothing.
type BlockTextsCopied struct {
	Absent bool
	// Documents is how many documents' owed entries it deleted, each copied and checked whole;
	// Rows how many rows of document_block_spans it wrote, and Held how many of those as a span;
	// Mismatches how many keys a read-back or the verification sweep found the spans read
	// otherwise; Checked how many keys the verification sweep compared; RolledBack how many of its
	// transactions rolled back.
	Documents, Rows, Held int
	Mismatches            int64
	Checked               int
	RolledBack            int
	// LeftToCopy is how many documents are owed a copy after the tick, ReholdVersions how many of
	// them name a version in rehold, and ReholdOldestAge the age of the oldest rehold_since.
	LeftToCopy      int
	ReholdVersions  int
	ReholdOldestAge time.Duration
	// LockHeldMax is the longest any of its transactions held a document's owner lock.
	LockHeldMax time.Duration
	// OversizedTexts is how many large keys its transactions of their own held, each once however
	// many of them it ran, OversizedLargestBytes the largest text among them and
	// OversizedLockHeldMax the longest one of those transactions held the owner lock.
	OversizedTexts        int
	OversizedLargestBytes int64
	OversizedLockHeldMax  time.Duration
	// Sweeping and Verifying are the copy row's after the tick; Full that the tick ran out of its
	// rows or missed a deadline, so the next tick should come soon.
	Sweeping, Verifying bool
	Full                bool
}

// errCopyStale is a planned batch that found the owed generation raised since its plan, or the
// entry gone: it writes nothing, and the next tick plans again. errCopyDocumentGone is a document
// removed under the copy. errCopyHeld is a holder some row of the spans is still held in, left for
// the next tick. errCopyDeadline wraps a batch that passed its deadline.
var (
	errCopyStale        = errors.New("the document was written since the copy's plan")
	errCopyDocumentGone = errors.New("the document is gone")
	errCopyHeld         = errors.New("a row of the spans is still held in the holder")
	errCopyDeadline     = errors.New("the copy's batch passed its deadline")
)

// copyMismatch is a batch whose read-back found keys the spans read otherwise than the old table.
type copyMismatch struct{ keys []copyKeyRef }

func (m *copyMismatch) Error() string {
	return fmt.Sprintf("the spans read %d keys otherwise than document_block_texts, first %s@v%d", len(m.keys), m.keys[0].id, m.keys[0].version)
}

// copyKeyRef is one key of a document's block-text history: a block at a version.
type copyKeyRef struct {
	id      string
	version int
}

// copyKey is one key of a version as a batch or a plan reads it: its old row's text (nil for a
// deletion), and how the spans store it, where they do: its own text, or a span of heldIn; reads
// is what the spans read it as, nil for a deletion and for a span whose holder is absent, held or
// a deletion.
type copyKey struct {
	id            string
	text          *string
	stored        bool
	own           *string
	heldIn        string
	start, length int
	reads         *string
}

// present reports whether the spans hold the key with a text.
func (k copyKey) present() bool { return k.own != nil || k.heldIn != "" }

// differs reports whether the spans hold the key and read it otherwise than its old row: present
// where it is a deletion or the other way round, or another text.
func (k copyKey) differs() bool {
	if !k.stored {
		return false
	}
	if k.present() != (k.text != nil) {
		return true
	}
	return k.text != nil && (k.reads == nil || *k.reads != *k.text)
}

// storedAs reports whether the spans store the key as span says: in the same holder at the same
// place, or as its own text.
func (k copyKey) storedAs(span refs.BlockSpan) bool {
	if span.HeldIn != "" {
		return k.heldIn == span.HeldIn && k.start == span.Start && k.length == span.Length
	}
	return k.heldIn == ""
}

// textBytes is the bytes of text, 0 for none.
func textBytes(text *string) int64 {
	if text == nil {
		return 0
	}
	return int64(len(*text))
}

// copyVersion is one version's keys, by block id, with their stored form (HoldTexts over the old
// texts), each key's index (at) and the indexes of the keys the spans hold in each holder (deps).
type copyVersion struct {
	number int
	keys   []copyKey
	form   []refs.BlockSpan
	at     map[string]int
	deps   map[string][]int
}

// newCopyVersion reads keys as one version: what the spans read each held key as, from its
// holder's own text, and the version's stored form.
func (c *blockTextsCopy) newCopyVersion(number int, keys []copyKey) *copyVersion {
	v := &copyVersion{number: number, keys: keys, at: make(map[string]int, len(keys)), deps: map[string][]int{}}
	ids, texts := make([]string, len(keys)), make([]*string, len(keys))
	for index, key := range keys {
		v.at[key.id] = index
		ids[index], texts[index] = key.id, key.text
	}
	runes := map[string]*runeIndex{}
	for index := range v.keys {
		key := &v.keys[index]
		if !key.stored {
			continue
		}
		if key.heldIn == "" {
			key.reads = key.own
			continue
		}
		v.deps[key.heldIn] = append(v.deps[key.heldIn], index)
		at, found := v.at[key.heldIn]
		if !found || !v.keys[at].stored || v.keys[at].heldIn != "" || v.keys[at].own == nil {
			continue
		}
		holder := runes[key.heldIn]
		if holder == nil {
			holder = newRuneIndex(*v.keys[at].own)
			runes[key.heldIn] = holder
		}
		read := holder.slice(key.start, key.length)
		key.reads = &read
	}
	v.form = c.holdTexts(ids, texts)
	return v
}

// copyKind is what a version owes the copy: nothing; an initial copy, none of its keys in the
// spans yet; the rest of one, its keys in the spans stored as its stored form and some missing;
// or a repair, some key in the spans reading otherwise than its old row or stored otherwise than
// the stored form, which names the version in rehold.
type copyKind int

const (
	copyDone copyKind = iota
	copyInitial
	copyContinue
	copyRepair
)

func (v *copyVersion) kind() copyKind {
	stored, missing := false, false
	for index, key := range v.keys {
		if !key.stored {
			missing = true
			continue
		}
		stored = true
		if key.differs() || !key.storedAs(v.form[index]) {
			return copyRepair
		}
	}
	switch {
	case !stored:
		return copyInitial
	case missing:
		return copyContinue
	}
	return copyDone
}

// copyOp is one key a batch writes: as its own text, or as span; bytes is its own text's, and
// reads the larger of those and the holder's text it reads, which makes it a large key past the
// byte cap.
type copyOp struct {
	copyKeyRef
	span         refs.BlockSpan
	bytes, reads int64
}

// holderBytes is the bytes of the old text of the version's key id, 0 where it holds none.
func (v *copyVersion) holderBytes(id string) int64 {
	if at, found := v.at[id]; found {
		return textBytes(v.keys[at].text)
	}
	return 0
}

// storedHolderBytes is the bytes of the spans' own text of the version's key id.
func (v *copyVersion) storedHolderBytes(id string) int64 {
	if at, found := v.at[id]; found {
		return textBytes(v.keys[at].own)
	}
	return 0
}

// copyOps is what an initial copy, or the rest of one, writes: each key the spans lack, as the
// stored form stores it, in HoldTexts' own order (refs.HoldOrder: longest first, then by block
// id), so each holder comes before every key held in it; a deletion and an empty text last.
func (v *copyVersion) copyOps() []copyOp {
	var order []int
	for index, key := range v.keys {
		if !key.stored {
			order = append(order, index)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return refs.HoldOrder(v.keys[a].id, stringOf(v.keys[a].text), v.keys[b].id, stringOf(v.keys[b].text))
	})
	ops := make([]copyOp, 0, len(order))
	for _, index := range order {
		key, span := v.keys[index], v.form[index]
		op := copyOp{copyKeyRef: copyKeyRef{key.id, v.number}, span: span, bytes: textBytes(key.text)}
		op.reads = op.bytes
		if span.HeldIn != "" {
			op.reads = max(op.reads, v.holderBytes(span.HeldIn))
		}
		ops = append(ops, op)
	}
	return ops
}

// repairOps is what a repair writes before the version's stored form: each holder in the spans
// whose text differs from its old row's, whose dependents first take a text of their own and which
// is then replaced, and each other key the spans lack or read otherwise, stored as its own text.
func (v *copyVersion) repairOps() (holders []string, others []copyOp) {
	skip := make([]bool, len(v.keys))
	for index, key := range v.keys {
		if deps := v.deps[key.id]; key.differs() && key.heldIn == "" && len(deps) > 0 {
			holders = append(holders, key.id)
			skip[index] = true
			for _, dep := range deps {
				skip[dep] = true
			}
		}
	}
	for index, key := range v.keys {
		if skip[index] || key.stored && !key.differs() {
			continue
		}
		op := copyOp{copyKeyRef: copyKeyRef{key.id, v.number}, bytes: textBytes(key.text)}
		op.reads = max(op.bytes, v.storedHolderBytes(key.heldIn))
		others = append(others, op)
	}
	return holders, others
}

// formOps is what sets the stored form of a version whose keys all read as their old rows: first
// each held key the form stores otherwise takes its own text, then each key the form holds is made
// its span. So every held row's holder stores its own text at every commit between them.
func (v *copyVersion) formOps() (unhold, hold []copyOp) {
	for index, key := range v.keys {
		span := v.form[index]
		if !key.stored || key.storedAs(span) {
			continue
		}
		ref := copyKeyRef{key.id, v.number}
		if key.heldIn != "" {
			unhold = append(unhold, copyOp{copyKeyRef: ref, bytes: textBytes(key.text),
				reads: max(textBytes(key.text), v.storedHolderBytes(key.heldIn))})
		}
		if span.HeldIn != "" {
			hold = append(hold, copyOp{copyKeyRef: ref, span: span, bytes: textBytes(key.text),
				reads: max(textBytes(key.text), v.holderBytes(span.HeldIn))})
		}
	}
	return unhold, hold
}

// chunkOps splits ops, in order, into batches of at most rows keys and byteCap bytes of text, each
// large key (its reads past byteCap) a batch of its own.
func chunkOps(ops []copyOp, rows int, byteCap int64) [][]copyOp {
	var chunks [][]copyOp
	var chunk []copyOp
	var bytes int64
	flush := func() {
		if len(chunk) > 0 {
			chunks = append(chunks, chunk)
		}
		chunk, bytes = nil, 0
	}
	for _, op := range ops {
		if op.reads > byteCap {
			flush()
			chunks = append(chunks, []copyOp{op})
			continue
		}
		if len(chunk) == rows || len(chunk) > 0 && bytes+op.bytes > byteCap {
			flush()
		}
		chunk = append(chunk, op)
		bytes += op.bytes
	}
	flush()
	return chunks
}

// runeIndex finds the byte offset of a character of a text, as Postgres's substr counts the
// characters of a UTF-8 database, from a mark every runeIndexStep characters.
type runeIndex struct {
	text  string
	marks []int
}

const runeIndexStep = 256

func newRuneIndex(text string) *runeIndex {
	index := &runeIndex{text: text, marks: []int{0}}
	count := 0
	for offset := range text {
		if count > 0 && count%runeIndexStep == 0 {
			index.marks = append(index.marks, offset)
		}
		count++
	}
	return index
}

// offset is the byte offset of character n, or the text's length past its end.
func (r *runeIndex) offset(n int) int {
	mark := min(n/runeIndexStep, len(r.marks)-1)
	at := r.marks[mark]
	for left := n - mark*runeIndexStep; left > 0 && at < len(r.text); left-- {
		_, size := utf8.DecodeRuneInString(r.text[at:])
		at += size
	}
	return at
}

// slice is substr(text, start + 1, length).
func (r *runeIndex) slice(start, length int) string {
	return r.text[r.offset(start):r.offset(start+length)]
}

// copyTick is one tick of the copy: its budget of rows left, what it did, the large keys its
// transactions of their own held, and whether a hook stopped it.
type copyTick struct {
	s         *Service
	c         *blockTextsCopy
	budget    int
	stats     BlockTextsCopied
	largeKeys map[copyLargeKey]bool
	stopped   bool
	missed    bool
}

// copyLargeKey is a large key of a document, which a tick counts once.
type copyLargeKey struct {
	document string
	copyKeyRef
}

// over reports that the tick has no rows left or was stopped.
func (tick *copyTick) over() bool { return tick.stopped || tick.budget <= 0 }

// fits reports whether the tick has the rows left for a batch of rows. A tick that has not, and
// is not over, ends here, so the next tick takes the batch whole from where this one stopped.
func (tick *copyTick) fits(rows int) bool {
	if tick.over() {
		return false
	}
	if rows > tick.budget {
		tick.budget = 0
		return false
	}
	return true
}

func (tick *copyTick) now() time.Time {
	if tick.c.now != nil {
		return tick.c.now()
	}
	return tick.s.clock.Now()
}

// copyBlockTexts runs one tick of the copy arm, from after in the owed entries (empty: the start),
// and answers what it did and where the next tick's owed entries start. It does nothing at all
// where document_block_texts is gone. On a server below PostgreSQL 17 (copyServerVersion), whose
// version it reads in the same statement, it copies nothing, runs no transaction of the copy, and
// logs one line that says why. A document it cannot copy is logged and left owed; the error it
// answers is the context's or one of its own reads'.
func (s *Service) copyBlockTexts(ctx context.Context, after string) (BlockTextsCopied, string, error) {
	var present bool
	var version int
	if err := s.store.Pool.QueryRow(ctx, `
		select to_regclass('public.document_block_texts') is not null, current_setting('server_version_num')::integer
	`).Scan(&present, &version); err != nil {
		return BlockTextsCopied{}, after, fmt.Errorf("read whether document_block_texts is there, and the server's version: %w", err)
	}
	if !present {
		return BlockTextsCopied{Absent: true}, "", nil
	}
	if hook := s.blockTextsCopy.serverVersion; hook != nil {
		version = hook(version)
	}
	if version < copyServerVersion {
		s.log().Warn("dispatch: block texts copy copies nothing: the server lacks transaction_timeout, which PostgreSQL 17 added and every transaction of the copy sets first, so the copy, and the contract migration C1 that waits for it, wait for PostgreSQL 17 or later",
			"server_version_num", version)
		return BlockTextsCopied{}, after, nil
	}
	tick := &copyTick{s: s, c: &s.blockTextsCopy}
	tick.budget = tick.c.limits.perTick()
	next, err := tick.copyOwed(ctx, after)
	if err == nil && !tick.over() {
		err = tick.sweep(ctx)
	}
	if err == nil && !tick.over() {
		err = tick.verify(ctx)
	}
	if ctx.Err() != nil {
		return tick.stats, next, ctx.Err()
	}
	if summary := tick.summarize(ctx); summary != nil && err == nil {
		err = summary
	}
	tick.log()
	return tick.stats, next, err
}

// copyOwed copies the documents document_block_spans_owed names, in artifact_id order past after,
// and answers where the next tick starts: past the last document it finished with rows left, and
// at the start again once it listed fewer than a full batch.
func (tick *copyTick) copyOwed(ctx context.Context, after string) (string, error) {
	rows, err := tick.s.store.Pool.Query(ctx, `
		select artifact_id::text from document_block_spans_owed
		where artifact_id > $1::uuid order by artifact_id limit $2
	`, uuidAfter(after), copyListBatch)
	if err != nil {
		return after, fmt.Errorf("list the documents owed a copy of their block texts: %w", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return after, fmt.Errorf("list the documents owed a copy of their block texts: %w", err)
	}
	next := after
	for _, document := range owed {
		if tick.over() {
			return next, nil
		}
		if err := tick.copyDocument(ctx, document); err != nil {
			return next, err
		}
		if !tick.over() {
			next = document
		}
	}
	if len(owed) < copyListBatch && !tick.over() {
		next = ""
	}
	return next, nil
}

// uuidAfter is the uuid a keyset read starts after: after, or the least uuid for the start.
func uuidAfter(after string) string {
	return cmp.Or(after, "00000000-0000-0000-0000-000000000000")
}

// sweep gives the next documents of document_block_texts past the copy row's cursor their owed
// entries, each in a transaction of its own, and copies each, until the tick's rows run out; once
// it lists fewer than a full batch it sets copied_at, clears sweeping and sets verifying.
func (tick *copyTick) sweep(ctx context.Context) error {
	pool := tick.s.store.Pool
	for !tick.over() {
		var cursor *string
		var sweeping bool
		err := pool.QueryRow(ctx, `select cursor::text, sweeping from document_block_spans_copy`).Scan(&cursor, &sweeping)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !sweeping {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the block texts copy's sweep: %w", err)
		}
		rows, err := pool.Query(ctx, `
			with recursive next (artifact_id, n) as (
				(select t.artifact_id, 1 from document_block_texts t where t.artifact_id > $1::uuid order by t.artifact_id limit 1)
				union all
				select (select t.artifact_id from document_block_texts t where t.artifact_id > next.artifact_id order by t.artifact_id limit 1), next.n + 1
				from next where next.artifact_id is not null and next.n < $2
			)
			select artifact_id::text from next where artifact_id is not null
		`, uuidAfter(stringOf(cursor)), copyListBatch)
		if err != nil {
			return fmt.Errorf("list the documents the block texts copy sweeps next: %w", err)
		}
		documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("list the documents the block texts copy sweeps next: %w", err)
		}
		for _, document := range documents {
			if tick.over() {
				return nil
			}
			if err := tick.oweDocument(ctx, document); err != nil {
				return tick.fail(ctx, document, copyStepOwedEntry, err)
			}
			if _, err := pool.Exec(ctx, `update document_block_spans_copy set cursor = $1::uuid where sweeping`, document); err != nil {
				return fmt.Errorf("move the block texts copy's sweep past %s: %w", document, err)
			}
			if err := tick.copyDocument(ctx, document); err != nil {
				return err
			}
		}
		if len(documents) < copyListBatch && !tick.over() {
			if _, err := pool.Exec(ctx, `
				update document_block_spans_copy set sweeping = false, copied_at = now(), verifying = true,
				       verify_artifact = null, verify_block = null, verify_version = null
				where sweeping
			`); err != nil {
				return fmt.Errorf("end the block texts copy's sweep: %w", err)
			}
			return nil
		}
	}
	return nil
}

// oweDocument gives document its owed entry, where it has none, in a transaction of its own that
// begins with the server bounds and holds the one insert, so a legacy write of the document, whose
// trigger upserts the same entry, waits for it at most until the server ends it.
func (tick *copyTick) oweDocument(ctx context.Context, document string) error {
	return tick.inTx(ctx, copyTx{step: copyStepOwedEntry, document: document, unlocked: true},
		func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
			tag, err := tx.Exec(ctx, `
				insert into document_block_spans_owed (artifact_id) select id from artifacts where id = $1
				on conflict (artifact_id) do nothing
			`, document)
			if err != nil {
				return err
			}
			event.Rows = int(tag.RowsAffected())
			return stage(copyStageWritten)
		})
}

// copyEntry is a document's owed entry as a read found it.
type copyEntry struct {
	found      bool
	generation int64
	rehold     *int
}

// copyDocument copies one owed document: first the version its entry names in rehold, to its
// stored form; then each other version, the whole document in one batch where it is within the
// cap, else a version a batch, and a version over the cap from a plan in sub-batches; then each
// version that is a repair, one after the other, each to its stored form; then a fresh storage
// decision of each version it wrote, its own check of every key in ranges, and the delete of its
// entry, guarded by the generation it read first. A document it cannot finish this tick stays
// owed, and the next tick copies it again from what the spans then hold.
func (tick *copyTick) copyDocument(ctx context.Context, document string) error {
	entry, err := readEntry(ctx, tick.s.store.Pool, document)
	if err != nil {
		return tick.fail(ctx, document, "read the entry", err)
	}
	if !entry.found {
		return nil
	}
	survey, err := tick.survey(ctx, document)
	if err != nil {
		return tick.fail(ctx, document, "survey", err)
	}
	var written []int
	if entry.rehold != nil {
		done, err := tick.repairVersion(ctx, document, *entry.rehold)
		if err != nil || !done {
			return tick.fail(ctx, document, copyStepRepair, err)
		}
		written = append(written, *entry.rehold)
	}
	capRows, byteCap := tick.c.capOf(document), tick.c.limits.cap()
	var repairs []int
	copyVersions := func(numbers []int, rows int, planned bool) (bool, error) {
		if planned {
			wrote, repair, done, err := tick.plannedCopy(ctx, document, numbers[0])
			if wrote {
				written = append(written, numbers[0])
			}
			if repair {
				repairs = append(repairs, numbers[0])
			}
			return done, err
		}
		wrote, repair, done, err := tick.lockedCopy(ctx, document, numbers, rows)
		written, repairs = append(written, wrote...), append(repairs, repair...)
		return done, err
	}
	if survey.rows <= capRows && survey.bytes <= byteCap && !survey.large {
		numbers, rows := survey.numbers(entry.rehold), survey.rows
		if entry.rehold != nil {
			// The reheld version is no part of this batch: repairVersion copied it above, and its
			// rows already counted against the tick.
			rows -= survey.rowsOf[*entry.rehold]
		}
		if len(numbers) > 0 {
			if done, err := copyVersions(numbers, rows, false); err != nil || !done {
				return tick.fail(ctx, document, copyStepCopy, err)
			}
		}
	} else {
		for _, version := range survey.versions {
			if entry.rehold != nil && version.number == *entry.rehold {
				continue
			}
			if tick.over() {
				return nil
			}
			planned := version.rows > capRows || version.bytes > byteCap || version.large
			if done, err := copyVersions([]int{version.number}, version.rows, planned); err != nil || !done {
				return tick.fail(ctx, document, copyStepCopy, err)
			}
		}
	}
	for _, number := range repairs {
		if tick.over() {
			return nil
		}
		done, err := tick.repairVersion(ctx, document, number)
		if err != nil || !done {
			return tick.fail(ctx, document, copyStepRepair, err)
		}
		written = append(written, number)
	}
	if tick.over() {
		return nil
	}
	slices.Sort(written)
	if clean, err := tick.freshDecision(ctx, document, slices.Compact(written), survey); err != nil || !clean {
		return tick.fail(ctx, document, copyStepRehold, err)
	}
	if clean, err := tick.checkDocument(ctx, document); err != nil || !clean {
		return tick.fail(ctx, document, copyStepCheck, err)
	}
	if tick.stopped {
		return nil
	}
	if hook := tick.c.duringOwedEntry; hook != nil {
		if err := hook(ctx, copyEvent{Step: copyStepOwedDelete, Stage: copyStageChecked, Artifact: document}); err != nil {
			return tick.fail(ctx, document, copyStepOwedDelete, err)
		}
	}
	deleted := false
	err = tick.inTx(ctx, copyTx{step: copyStepOwedDelete, document: document},
		func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
			tag, err := tx.Exec(ctx, `
				delete from document_block_spans_owed where artifact_id = $1 and generation = $2 and rehold is null
			`, document, entry.generation)
			if err != nil {
				return err
			}
			deleted, event.Rows = tag.RowsAffected() == 1, int(tag.RowsAffected())
			return stage(copyStageWritten)
		})
	if err != nil {
		return tick.fail(ctx, document, copyStepOwedDelete, err)
	}
	if deleted {
		tick.stats.Documents++
		tick.c.forget(document)
	}
	return nil
}

// fail logs err, a step of document's copy that left it owed, and answers the context's error
// where the context ended. A batch that passed its deadline halves the document's cap for the next
// tick; a plan made stale by a write, or a document gone, is no failure; a read-back that found
// another text adds to mismatches and names each key.
func (tick *copyTick) fail(ctx context.Context, document, step string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var mismatch *copyMismatch
	switch {
	case err == nil, errors.Is(err, errCopyStale), errors.Is(err, errCopyDocumentGone), errors.Is(err, errCopyHeld):
		return nil
	case errors.As(err, &mismatch):
		tick.mismatched(ctx, document, step, mismatch.keys)
		return nil
	}
	tick.s.log().Warn("dispatch: block texts copy left a document owed", "artifact", document, "step", step, "error", err)
	return nil
}

// mismatched adds keys, which a read-back of document's step found the spans read otherwise, to
// the copy row's mismatches, and names each.
func (tick *copyTick) mismatched(ctx context.Context, document, step string, keys []copyKeyRef) {
	tick.stats.Mismatches += int64(len(keys))
	for _, key := range keys {
		tick.s.log().Error("dispatch: block texts copy read back another text, and rolled its batch back",
			"artifact", document, "block", key.id, "version", key.version, "step", step)
	}
	if _, err := tick.s.store.Pool.Exec(ctx, copyMismatchesStatement, len(keys)); err != nil {
		tick.s.log().Warn("dispatch: block texts copy could not count its mismatches", "artifact", document, "error", err)
	}
}

// readEntry reads document's owed entry on q: the pool, or a transaction of the copy.
func readEntry(ctx context.Context, q refs.Queryer, document string) (copyEntry, error) {
	entry := copyEntry{found: true}
	err := q.QueryRow(ctx, `
		select generation, rehold from document_block_spans_owed where artifact_id = $1
	`, document).Scan(&entry.generation, &entry.rehold)
	if errors.Is(err, pgx.ErrNoRows) {
		return copyEntry{}, nil
	}
	return entry, err
}

// copySurvey is a document's versions in document_block_texts, read with no lock: each one's
// rows, its bytes of text and whether any text of it, old or in the spans, passes the byte cap,
// and the same for the whole document; rowsOf is each version's rows, by its number.
type copySurvey struct {
	versions []surveyVersion
	rowsOf   map[int]int
	rows     int
	bytes    int64
	large    bool
}

type surveyVersion struct {
	number, rows int
	bytes        int64
	large        bool
}

// numbers is the survey's version numbers but rehold's.
func (s copySurvey) numbers(rehold *int) []int {
	numbers := make([]int, 0, len(s.versions))
	for _, version := range s.versions {
		if rehold == nil || version.number != *rehold {
			numbers = append(numbers, version.number)
		}
	}
	return numbers
}

// survey reads document's versions as copySurvey says, in one statement of a read-only transaction.
func (tick *copyTick) survey(ctx context.Context, document string) (copySurvey, error) {
	var survey copySurvey
	byteCap := tick.c.limits.cap()
	err := tick.readOnly(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			select t.version, t.rows, t.bytes, t.largest > $2 or coalesce(s.largest, 0) > $2
			from (
				select version, count(*)::integer as rows, coalesce(sum(octet_length(text)), 0)::bigint as bytes,
				       coalesce(max(octet_length(text)), 0)::bigint as largest
				from document_block_texts where artifact_id = $1 group by version
			) t
			left join (
				select version, coalesce(max(octet_length(text)), 0)::bigint as largest
				from document_block_spans where artifact_id = $1 group by version
			) s on s.version = t.version
			order by t.version
		`, document, byteCap)
		if err != nil {
			return err
		}
		survey.versions, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (surveyVersion, error) {
			var version surveyVersion
			err := row.Scan(&version.number, &version.rows, &version.bytes, &version.large)
			return version, err
		})
		return err
	})
	survey.rowsOf = make(map[int]int, len(survey.versions))
	for _, version := range survey.versions {
		survey.rowsOf[version.number] = version.rows
		survey.rows += version.rows
		survey.bytes += version.bytes
		survey.large = survey.large || version.large
	}
	return survey, err
}

// readOnly runs work in a read-only REPEATABLE READ transaction that takes no owner lock: its
// first statement sets its bounds (copyPlanBoundsStatement) and takes its snapshot, which every
// statement after it reads.
func (tick *copyTick) readOnly(ctx context.Context, work func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := tick.s.store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, copyPlanBoundsStatement); err != nil {
		return err
	}
	if err := work(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// readVersions is the plan's read of document's versions numbers: their keys with how the spans
// store each, and then the owed entry, both from one REPEATABLE READ snapshot, so a write that
// commits between the two reads is seen by neither and raises the generation a batch checks.
func (tick *copyTick) readVersions(ctx context.Context, document string, numbers []int, step string) (map[int]*copyVersion, copyEntry, error) {
	var versions map[int]*copyVersion
	var entry copyEntry
	err := tick.readOnly(ctx, func(ctx context.Context, tx pgx.Tx) error {
		read, _, _, err := tick.readKeys(ctx, tx, document, numbers)
		if err != nil {
			return err
		}
		versions = read
		if hook := tick.c.duringCopyPlan; hook != nil {
			hook(ctx, copyEvent{Step: step, Stage: copyStageRowsRead, Artifact: document, Version: numbers[0]})
		}
		entry, err = readEntry(ctx, tx, document)
		return err
	})
	return versions, entry, err
}

// readKeys reads the keys of document's versions numbers in tx (copyVersionRowsStatement), each
// version with its stored form, and answers how many keys and bytes of old text it read.
func (tick *copyTick) readKeys(ctx context.Context, tx pgx.Tx, document string, numbers []int) (map[int]*copyVersion, int, int64, error) {
	rows, err := tx.Query(ctx, copyVersionRowsStatement, document, numbers)
	if err != nil {
		return nil, 0, 0, err
	}
	defer rows.Close()
	keys := map[int][]copyKey{}
	count, bytes := 0, int64(0)
	for rows.Next() {
		var number int
		var key copyKey
		if err := rows.Scan(&number, &key.id, &key.text, &key.stored, &key.own, &key.heldIn, &key.start, &key.length); err != nil {
			return nil, 0, 0, err
		}
		keys[number] = append(keys[number], key)
		count, bytes = count+1, bytes+textBytes(key.text)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, err
	}
	versions := make(map[int]*copyVersion, len(keys))
	for number, versionKeys := range keys {
		versions[number] = tick.c.newCopyVersion(number, versionKeys)
	}
	return versions, count, bytes, nil
}

// lockedCopy copies document's versions numbers, rows keys in all by the survey, in one locked
// batch that reads, holds and writes under the owner lock: each version none of whose keys the
// spans hold, or whose keys they hold as its stored form, gets every key they lack as the stored
// form stores it. It answers the versions it wrote and those that are repairs, which it leaves to
// repairVersion, and whether it ran: a tick without the rows left for it ends, and a batch that
// finds more than the cap under the lock writes nothing, so the next tick surveys the document
// again.
func (tick *copyTick) lockedCopy(ctx context.Context, document string, numbers []int, rows int) (written, repairs []int, done bool, err error) {
	if !tick.fits(rows) {
		return nil, nil, false, nil
	}
	version := 0
	if len(numbers) == 1 {
		version = numbers[0]
	}
	capRows, byteCap := tick.c.capOf(document), tick.c.limits.cap()
	err = tick.inTx(ctx, copyTx{step: copyStepCopy, document: document, version: version},
		func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
			written, repairs = nil, nil
			versions, count, bytes, err := tick.readKeys(ctx, tx, document, numbers)
			if err != nil {
				return err
			}
			if count > capRows || bytes > byteCap {
				return errCopyStale
			}
			var ops []copyOp
			for _, number := range numbers {
				v := versions[number]
				if v == nil {
					continue
				}
				switch v.kind() {
				case copyInitial, copyContinue:
					ops = append(ops, v.copyOps()...)
					written = append(written, number)
				case copyRepair:
					repairs = append(repairs, number)
				}
			}
			own, held, failed, err := writeOps(ctx, tx, document, ops)
			if err != nil {
				return err
			}
			if len(failed) > 0 {
				return &copyMismatch{keys: refsOf(failed)}
			}
			event.wrote(own, held)
			if err := stage(copyStageWritten); err != nil {
				return err
			}
			return readBack(ctx, tx, document, refsOf(ops))
		})
	return written, repairs, err == nil, err
}

// plannedCopy copies one version of document over the cap from a plan made outside the lock
// (readVersions): its keys the spans lack, in HoldTexts' order, in sub-batches of the cap, each
// locked and first checking the plan's generation (runPlanned). It answers whether it wrote, and
// whether the version is a repair, which it leaves to repairVersion.
func (tick *copyTick) plannedCopy(ctx context.Context, document string, number int) (wrote, repair, done bool, err error) {
	versions, entry, err := tick.readVersions(ctx, document, []int{number}, copyStepSubBatch)
	if err != nil || !entry.found {
		return false, false, false, err
	}
	v := versions[number]
	if v == nil {
		return false, false, true, nil
	}
	switch v.kind() {
	case copyDone:
		return false, false, true, nil
	case copyRepair:
		return false, true, true, nil
	}
	if tick.planned(document, number, copyStepSubBatch) {
		return false, false, false, nil
	}
	chunks := chunkOps(v.copyOps(), tick.c.capOf(document), tick.c.limits.cap())
	done, err = tick.runPlanned(ctx, document, number, entry.generation, chunks, copyStepSubBatch, false)
	return true, false, done, err
}

// planned hands a plan of document's version to the stop hook, and reports whether it stopped the
// tick there.
func (tick *copyTick) planned(document string, number int, step string) bool {
	if tick.c.stopCopy != nil && tick.c.stopCopy(copyEvent{Step: step, Stage: copyStagePlanned, Artifact: document, Version: number}) {
		tick.stopped = true
	}
	return tick.stopped
}

// repairVersion repairs one version of document whose spans read some key otherwise than its old
// row, or store it otherwise than the stored form, and sets the version's stored form, each from a
// plan made outside the lock: it names the version in rehold in its first batch that writes a row
// of it; copies each key that differs from its old row, the old row winning, each holder's
// dependents first taking a text of their own (runRepair); and once no key differs, sets the
// stored form in batches, the last of which sets rehold null. It answers whether the version
// reached its stored form.
func (tick *copyTick) repairVersion(ctx context.Context, document string, number int) (bool, error) {
	for range 3 {
		if tick.over() {
			return false, nil
		}
		versions, entry, err := tick.readVersions(ctx, document, []int{number}, copyStepForm)
		if err != nil || !entry.found {
			return false, err
		}
		if entry.rehold != nil && *entry.rehold != number {
			return false, nil
		}
		v := versions[number]
		if v == nil {
			v = tick.c.newCopyVersion(number, nil)
		}
		holders, others := v.repairOps()
		if len(holders) == 0 && len(others) == 0 {
			if tick.planned(document, number, copyStepForm) {
				return false, nil
			}
			unhold, hold := v.formOps()
			capRows, byteCap := tick.c.capOf(document), tick.c.limits.cap()
			chunks := append(chunkOps(unhold, capRows, byteCap), chunkOps(hold, capRows, byteCap)...)
			if len(chunks) == 0 {
				return tick.clearRehold(ctx, document, number, entry.generation)
			}
			return tick.runPlanned(ctx, document, number, entry.generation, chunks, copyStepForm, true)
		}
		if done, err := tick.runRepair(ctx, document, v, entry.generation, holders, others); err != nil || !done {
			return false, err
		}
	}
	return false, nil
}

// runRepair copies what repairOps found in a plan made at generation: for each holder, its
// dependents' own texts, then, in a batch of its own that first counts again the rows held in it,
// the holder; then the other keys in batches. A dependent takes its old row's text, so one whose
// old text is over the cap is a large key, which takes it alone, in a transaction of its own
// scaled to the larger of that text and its holder's. The other dependents take theirs in batches
// of the cap; a large holder's are each a large key too, and take their texts one a transaction,
// as many as the plan read held in it, so no transaction of a large key detaches nothing, and the
// replacement's count finds any held since. Every batch first checks that the owed entry still
// holds generation and names the version in rehold (nameReholdAt), so a write since the plan
// leaves it writing nothing. It answers whether every batch committed.
func (tick *copyTick) runRepair(ctx context.Context, document string, v *copyVersion, generation int64, holders []string, others []copyOp) (bool, error) {
	byteCap := tick.c.limits.cap()
	for _, holder := range holders {
		holderBytes := max(v.storedHolderBytes(holder), v.holderBytes(holder))
		left := 0
		for _, dep := range v.deps[holder] {
			bytes := textBytes(v.keys[dep].text)
			if bytes <= byteCap {
				left++
				continue
			}
			if tick.over() {
				return false, nil
			}
			spec := copyTx{step: copyStepDetach, document: document, version: v.number, block: v.keys[dep].id, bytes: max(bytes, holderBytes), oversized: true}
			if _, err := tick.detach(ctx, spec, generation, holder, v.keys[dep].id, 1); err != nil || tick.stopped {
				return false, err
			}
		}
		large := holderBytes > byteCap
		for !large || left > 0 {
			if tick.over() {
				return false, nil
			}
			limit := min(tick.c.capOf(document), tick.budget)
			spec := copyTx{step: copyStepDetach, document: document, version: v.number}
			if large {
				limit, spec.oversized, spec.bytes, spec.block = 1, true, holderBytes, holder
			}
			detached, err := tick.detach(ctx, spec, generation, holder, "", limit)
			if err != nil || tick.stopped {
				return false, err
			}
			left -= detached
			if detached < limit {
				break
			}
		}
		if tick.over() {
			return false, nil
		}
		spec := copyTx{step: copyStepReplace, document: document, version: v.number}
		if holderBytes > byteCap {
			spec.oversized, spec.bytes, spec.block = true, holderBytes, holder
		}
		err := tick.inTx(ctx, spec, func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
			if err := tick.nameReholdAt(ctx, tx, document, v.number, generation); err != nil {
				return err
			}
			var held int
			if err := tx.QueryRow(ctx, copyHeldCountStatement, document, v.number, holder).Scan(&held); err != nil {
				return err
			}
			if held > 0 {
				return errCopyHeld
			}
			ops := []copyOp{{copyKeyRef: copyKeyRef{holder, v.number}}}
			own, _, _, err := writeOps(ctx, tx, document, ops)
			if err != nil {
				return err
			}
			event.wrote(own, 0)
			if err := stage(copyStageWritten); err != nil {
				return err
			}
			return readBack(ctx, tx, document, refsOf(ops))
		})
		if err != nil || tick.stopped {
			return false, err
		}
	}
	for _, chunk := range chunkOps(others, tick.c.capOf(document), byteCap) {
		if !tick.fits(len(chunk)) {
			return false, nil
		}
		spec := copyTx{step: copyStepRepair, document: document, version: v.number}
		if len(chunk) == 1 && chunk[0].reads > byteCap {
			spec.oversized, spec.bytes, spec.block = true, chunk[0].reads, chunk[0].id
		}
		err := tick.inTx(ctx, spec, func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
			if err := tick.nameReholdAt(ctx, tx, document, v.number, generation); err != nil {
				return err
			}
			own, _, _, err := writeOps(ctx, tx, document, chunk)
			if err != nil {
				return err
			}
			event.wrote(own, 0)
			if err := stage(copyStageWritten); err != nil {
				return err
			}
			return readBack(ctx, tx, document, refsOf(chunk))
		})
		if err != nil || tick.stopped {
			return false, err
		}
	}
	return true, nil
}

// detach runs one detach batch, spec, of a repair planned at generation: it gives rows of the
// version held in holder a text of their own, dependent alone where it names one
// (copyDetachKeyStatement), else at most limit of them (copyDetachStatement), reads them back, and
// answers how many it detached.
func (tick *copyTick) detach(ctx context.Context, spec copyTx, generation int64, holder, dependent string, limit int) (int, error) {
	detached := 0
	err := tick.inTx(ctx, spec, func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
		if err := tick.nameReholdAt(ctx, tx, spec.document, spec.version, generation); err != nil {
			return err
		}
		statement, chosen := copyDetachStatement, any(limit)
		if dependent != "" {
			statement, chosen = copyDetachKeyStatement, dependent
		}
		rows, err := tx.Query(ctx, statement, spec.document, spec.version, holder, chosen)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		detached = len(ids)
		if spec.oversized && detached == 1 {
			event.Block = ids[0]
		}
		event.wrote(len(ids), 0)
		if err := stage(copyStageWritten); err != nil {
			return err
		}
		keys := make([]copyKeyRef, len(ids))
		for index, id := range ids {
			keys[index] = copyKeyRef{id, spec.version}
		}
		return readBack(ctx, tx, spec.document, keys)
	})
	return detached, err
}

// nameReholdAt is the first work of a repair's locked batch planned at generation: it answers
// errCopyStale where a write has raised document's owed generation since the plan
// (requireGeneration), and otherwise names version number in rehold (nameRehold).
func (tick *copyTick) nameReholdAt(ctx context.Context, tx pgx.Tx, document string, number int, generation int64) error {
	if err := requireGeneration(ctx, tx, document, generation); err != nil {
		return err
	}
	return nameRehold(ctx, tx, document, number, tick.now())
}

// runPlanned applies chunks, a plan of version number of document made at generation: each a
// locked batch that first checks the owed entry still holds that generation, and writes nothing
// where it does not (errCopyStale); a stored form's batch (form) also names the version in rehold
// first, and its last batch sets rehold null where every row of the plan was written as planned. A
// span whose holder no longer holds its text there is stored as its own text instead, and the
// version is named in rehold, so no read depends on a stale plan. It answers whether every row was
// written as planned.
func (tick *copyTick) runPlanned(ctx context.Context, document string, number int, generation int64, chunks [][]copyOp, step string, form bool) (bool, error) {
	complete := true
	byteCap := tick.c.limits.cap()
	for index, chunk := range chunks {
		if !tick.fits(len(chunk)) {
			return false, nil
		}
		last := index == len(chunks)-1
		spec := copyTx{step: step, document: document, version: number}
		if len(chunk) == 1 && chunk[0].reads > byteCap {
			spec.oversized, spec.bytes, spec.block = true, chunk[0].reads, chunk[0].id
		}
		err := tick.inTx(ctx, spec, func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
			if err := requireGeneration(ctx, tx, document, generation); err != nil {
				return err
			}
			if form {
				if err := nameRehold(ctx, tx, document, number, tick.now()); err != nil {
					return err
				}
			}
			own, held, failed, err := writeOps(ctx, tx, document, chunk)
			if err != nil {
				return err
			}
			if len(failed) > 0 {
				whole := make([]copyOp, len(failed))
				for at, op := range failed {
					whole[at] = copyOp{copyKeyRef: op.copyKeyRef, bytes: op.bytes}
				}
				more, _, _, err := writeOps(ctx, tx, document, whole)
				if err != nil {
					return err
				}
				own += more
				if err := nameRehold(ctx, tx, document, number, tick.now()); err != nil {
					return err
				}
				complete = false
			}
			event.wrote(own, held)
			if err := stage(copyStageWritten); err != nil {
				return err
			}
			if err := readBack(ctx, tx, document, refsOf(chunk)); err != nil {
				return err
			}
			if form && last && complete {
				_, err := tx.Exec(ctx, copyClearReholdStatement, document, number)
				return err
			}
			return nil
		})
		if err != nil || tick.stopped {
			return false, err
		}
	}
	return complete, nil
}

// clearRehold sets rehold null on document's entry where it names version number and still holds
// generation, in a locked batch of its own: the stored form of a version that already has it.
func (tick *copyTick) clearRehold(ctx context.Context, document string, number int, generation int64) (bool, error) {
	err := tick.inTx(ctx, copyTx{step: copyStepForm, document: document, version: number},
		func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
			if err := requireGeneration(ctx, tx, document, generation); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, copyClearReholdStatement, document, number)
			return err
		})
	return err == nil, err
}

// requireGeneration answers errCopyStale where document's owed entry is gone or no longer holds
// generation: a write of either build changed the document since the plan.
func requireGeneration(ctx context.Context, tx pgx.Tx, document string, generation int64) error {
	entry, err := readEntry(ctx, tx, document)
	if err != nil {
		return err
	}
	if !entry.found || entry.generation != generation {
		return errCopyStale
	}
	return nil
}

// nameRehold names version number of document in its owed entry's rehold, with rehold_since now,
// where it names none; one that names it already keeps its rehold_since. It answers errCopyStale
// where the entry is gone or names another version.
func nameRehold(ctx context.Context, tx pgx.Tx, document string, number int, now time.Time) error {
	tag, err := tx.Exec(ctx, `
		update document_block_spans_owed
		set rehold = $2, rehold_since = case when rehold = $2 then rehold_since else $3 end
		where artifact_id = $1 and (rehold is null or rehold = $2)
	`, document, number, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errCopyStale
	}
	return nil
}

// writeOps writes ops in tx: those as their own text in one statement, then the spans in one, and
// answers how many of each it wrote and the spans whose holder did not hold their text, which it
// did not write.
func writeOps(ctx context.Context, tx pgx.Tx, document string, ops []copyOp) (own, held int, failed []copyOp, err error) {
	var ownIDs, spanIDs, holders []string
	var ownVersions, spanVersions, starts, lengths []int
	for _, op := range ops {
		if op.span.HeldIn == "" {
			ownIDs, ownVersions = append(ownIDs, op.id), append(ownVersions, op.version)
			continue
		}
		spanIDs, spanVersions = append(spanIDs, op.id), append(spanVersions, op.version)
		holders, starts, lengths = append(holders, op.span.HeldIn), append(starts, op.span.Start), append(lengths, op.span.Length)
	}
	if len(ownIDs) > 0 {
		tag, err := tx.Exec(ctx, copyOwnStatement, document, ownIDs, ownVersions)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("store %d block texts of %s as their own: %w", len(ownIDs), document, err)
		}
		own = int(tag.RowsAffected())
	}
	if len(spanIDs) > 0 {
		rows, err := tx.Query(ctx, copySpanStatement, document, spanIDs, spanVersions, holders, starts, lengths)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("store %d block texts of %s as spans: %w", len(spanIDs), document, err)
		}
		stored, err := collectKeys(rows)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("store %d block texts of %s as spans: %w", len(spanIDs), document, err)
		}
		held = len(stored)
		wrote := make(map[copyKeyRef]bool, len(stored))
		for _, key := range stored {
			wrote[key] = true
		}
		for _, op := range ops {
			if op.span.HeldIn != "" && !wrote[op.copyKeyRef] {
				failed = append(failed, op)
			}
		}
	}
	return own, held, failed, nil
}

// refsOf is the keys of ops.
func refsOf(ops []copyOp) []copyKeyRef {
	keys := make([]copyKeyRef, len(ops))
	for index, op := range ops {
		keys[index] = op.copyKeyRef
	}
	return keys
}

// readBack reads keys of document back through the spans reconstruction, the contract view's text
// expression, and answers a copyMismatch naming each the spans read otherwise than its old row.
func readBack(ctx context.Context, tx pgx.Tx, document string, keys []copyKeyRef) error {
	if len(keys) == 0 {
		return nil
	}
	ids, versions := make([]string, len(keys)), make([]int, len(keys))
	for index, key := range keys {
		ids[index], versions[index] = key.id, key.version
	}
	rows, err := tx.Query(ctx, copyReadBackStatement, document, ids, versions)
	if err != nil {
		return fmt.Errorf("read back %d block texts of %s: %w", len(keys), document, err)
	}
	mismatched, err := collectKeys(rows)
	if err != nil {
		return fmt.Errorf("read back %d block texts of %s: %w", len(keys), document, err)
	}
	if len(mismatched) > 0 {
		return &copyMismatch{keys: mismatched}
	}
	return nil
}

// collectKeys reads rows of (block_id, version) as keys.
func collectKeys(rows pgx.Rows) ([]copyKeyRef, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (copyKeyRef, error) {
		var key copyKeyRef
		err := row.Scan(&key.id, &key.version)
		return key, err
	})
}

// wrote records on the event of a batch that writes the rows it wrote, own of them as their own
// text and held as spans, which inTx counts on the tick once the batch commits.
func (event *copyEvent) wrote(own, held int) {
	event.Rows, event.Held = own+held, held
}

// freshDecision plans, outside the lock, the stored form of each version of document written
// numbers and compares it with the version's storage: a version stored otherwise is named in
// rehold, and one whose keys the spans lack is left for the next tick, so the document stays owed
// either way. It answers whether every version has its stored form.
func (tick *copyTick) freshDecision(ctx context.Context, document string, written []int, survey copySurvey) (bool, error) {
	capRows := tick.c.capOf(document)
	for start := 0; start < len(written); {
		end, rows := start+1, survey.rowsOf[written[start]]
		for end < len(written) && rows+survey.rowsOf[written[end]] <= capRows {
			rows += survey.rowsOf[written[end]]
			end++
		}
		group := written[start:end]
		start = end
		versions, entry, err := tick.readVersions(ctx, document, group, copyStepRehold)
		if err != nil || !entry.found {
			return false, err
		}
		for _, number := range group {
			v := versions[number]
			if v == nil {
				continue
			}
			switch v.kind() {
			case copyDone:
				continue
			case copyRepair:
				err := tick.inTx(ctx, copyTx{step: copyStepRehold, document: document, version: number},
					func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
						return nameRehold(ctx, tx, document, number, tick.now())
					})
				return false, err
			default:
				return false, nil
			}
		}
	}
	return true, nil
}

// checkResult is what one check range found: how many keys it compared and how many of them the
// spans read otherwise, the last key it compared, the large key it stopped at, if any, with the
// larger of its text's bytes and its holder's, whether it reached the document's end, and, for the
// sweep, whether it skipped a document that is owed.
type checkResult struct {
	compared, mismatched int
	last                 copyKeyRef
	large                *copyKeyRef
	largeBytes           int64
	end, skipped         bool
}

// startKey is the key every key of a document is past.
var startKey = copyKeyRef{version: -1}

// checkDocument is a document's own check before the delete of its entry: every key of its old
// rows compared with the spans in ranges of at most keysOf keys, each range in a locked batch of
// its own, and each large key in a transaction of its own. It answers whether every range and
// every large key's comparison counted 0.
func (tick *copyTick) checkDocument(ctx context.Context, document string) (bool, error) {
	from := startKey
	for {
		result, err := tick.checkRange(ctx, document, from, tick.c.keysOf(document), false)
		if err != nil || result.mismatched > 0 || tick.stopped {
			return false, err
		}
		from = result.last
		if result.large != nil {
			mismatched, err := tick.compareAlone(ctx, document, *result.large, result.largeBytes, false)
			if err != nil || mismatched || tick.stopped {
				return false, err
			}
			from = *result.large
		} else if result.end {
			return true, nil
		}
	}
}

// checkRange compares at most limit keys of document past from with the spans, under the owner
// lock in a locked batch of its own, up to its first large key: one statement, an anti-join of the
// range's old rows against the spans rows of the same keys, by key and by text. For the sweep, a
// key the spans lack or read otherwise adds to mismatches, is named, and marks the document owed in
// the same transaction, which also moves the sweep's cursor past the keys it compared; a document
// already owed is skipped whole, since its copy checks it before its entry goes.
func (tick *copyTick) checkRange(ctx context.Context, document string, from copyKeyRef, limit int, sweep bool) (checkResult, error) {
	step := checkStep(sweep)
	var result checkResult
	byteCap := tick.c.limits.cap()
	err := tick.inTx(ctx, copyTx{step: step, document: document},
		func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
			result = checkResult{}
			if sweep {
				var owed bool
				if err := tx.QueryRow(ctx, `select exists (select from document_block_spans_owed where artifact_id = $1)`, document).Scan(&owed); err != nil {
					return err
				}
				if owed {
					result.skipped = true
					_, err := tx.Exec(ctx, `
						update document_block_spans_copy c set verify_artifact = t.artifact_id, verify_block = t.block_id, verify_version = t.version
						from (select artifact_id, block_id, version from document_block_texts where artifact_id = $1
						      order by block_id desc, version desc limit 1) t
						where c.verifying
					`, document)
					return err
				}
			}
			rows, err := tx.Query(ctx, copyRangeStatement, document, from.id, from.version, limit, byteCap)
			if err != nil {
				return err
			}
			defer rows.Close()
			var mismatched []copyKeyRef
			read := 0
			for rows.Next() {
				var key copyKeyRef
				var bytes, holderBytes int64
				var differs *bool
				if err := rows.Scan(&key.id, &key.version, &bytes, &holderBytes, &differs); err != nil {
					return err
				}
				read++
				if result.large != nil {
					continue
				}
				if bytes > byteCap || holderBytes > byteCap {
					result.large, result.largeBytes = &key, max(bytes, holderBytes)
					continue
				}
				result.compared++
				result.last = key
				if differs != nil && *differs {
					mismatched = append(mismatched, key)
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			rows.Close()
			if result.compared == 0 {
				result.last = from
			}
			result.end = result.large == nil && read < limit
			if result.large == nil && read == limit {
				// A full range is the document's last where no key follows it, which one probe of
				// the key tells, so a document of three full ranges is checked in three.
				var more bool
				if err := tx.QueryRow(ctx, `
					select exists (select from document_block_texts where artifact_id = $1 and (block_id, version) > ($2::text, $3::integer))
				`, document, result.last.id, result.last.version).Scan(&more); err != nil {
					return err
				}
				result.end = !more
			}
			result.mismatched = len(mismatched)
			event.Rows = result.compared
			if !sweep || result.compared == 0 {
				return nil
			}
			if len(mismatched) > 0 {
				if err := tick.markOwed(ctx, tx, document, mismatched); err != nil {
					return err
				}
				if err := stage(copyStageMarked); err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, copyVerifyCursorStatement, document, result.last.id, result.last.version)
			return err
		})
	if err != nil {
		if errors.Is(err, errCopyDeadline) {
			tick.c.halve(document, true)
		}
		return checkResult{}, err
	}
	if sweep && result.mismatched > 0 {
		tick.stats.Mismatches += int64(result.mismatched)
	}
	return result, nil
}

// markOwed counts keys, which the verification found the spans lack or read otherwise, in the
// copy row's mismatches, names each, and marks document owed, in the range's transaction tx.
func (tick *copyTick) markOwed(ctx context.Context, tx pgx.Tx, document string, keys []copyKeyRef) error {
	for _, key := range keys {
		tick.s.log().Error("dispatch: block texts verification found a key the spans lack or read otherwise",
			"artifact", document, "block", key.id, "version", key.version)
	}
	if _, err := tx.Exec(ctx, copyMismatchesStatement, len(keys)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		insert into document_block_spans_owed (artifact_id) values ($1) on conflict (artifact_id) do nothing
	`, document)
	return err
}

// compareAlone compares one large key of document with the spans, in a transaction of its own
// under the owner lock, whose limits grow with bytes, and answers whether the spans read it
// otherwise. For the sweep, such a key marks the document owed, and the sweep's cursor moves past
// it, in the same transaction.
func (tick *copyTick) compareAlone(ctx context.Context, document string, key copyKeyRef, bytes int64, sweep bool) (bool, error) {
	step := checkStep(sweep)
	mismatched := false
	err := tick.inTx(ctx, copyTx{step: step, document: document, version: key.version, block: key.id, bytes: bytes, oversized: true},
		func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
			err := readBack(ctx, tx, document, []copyKeyRef{key})
			var mismatch *copyMismatch
			switch {
			case errors.As(err, &mismatch):
				mismatched = true
			case err != nil:
				return err
			}
			event.Rows = 1
			if !sweep {
				return nil
			}
			if mismatched {
				if err := tick.markOwed(ctx, tx, document, []copyKeyRef{key}); err != nil {
					return err
				}
				if err := stage(copyStageMarked); err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, copyVerifyCursorStatement, document, key.id, key.version)
			return err
		})
	if err == nil && sweep && mismatched {
		tick.stats.Mismatches++
	}
	return mismatched, err
}

// verify runs the verification sweep while the copy row is verifying: it walks
// document_block_texts in key ranges from the row's cursor, each range at most keysOf keys of one
// document (checkRange), until the tick's rows run out, and once it reaches the end it sets
// verified_at and clears verifying. A range that passes its deadline halves its document's keys
// for the next tick, until the sweep passes that document.
func (tick *copyTick) verify(ctx context.Context) error {
	pool := tick.s.store.Pool
	for !tick.over() {
		var verifying bool
		var cursorArtifact, cursorBlock *string
		var cursorVersion *int
		err := pool.QueryRow(ctx, `
			select verifying, verify_artifact::text, verify_block, verify_version from document_block_spans_copy
		`).Scan(&verifying, &cursorArtifact, &cursorBlock, &cursorVersion)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !verifying {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the block texts verification's cursor: %w", err)
		}
		after := copyKeyRef{id: stringOf(cursorBlock), version: -1}
		if cursorVersion != nil {
			after.version = *cursorVersion
		}
		var document string
		err = pool.QueryRow(ctx, `
			select artifact_id::text from document_block_texts
			where (artifact_id, block_id, version) > ($1::uuid, $2::text, $3::integer)
			order by artifact_id, block_id, version limit 1
		`, uuidAfter(stringOf(cursorArtifact)), after.id, after.version).Scan(&document)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("find the next key the block texts verification checks: %w", err)
		}
		from := startKey
		switch {
		case cursorArtifact == nil:
		case *cursorArtifact == document:
			from = after
		default:
			// The sweep has passed the cursor's document, so what a missed deadline halved of its
			// ranges goes, as it goes once a range reaches a document's end: a document whose last
			// key is a large key ends at no range.
			tick.c.forgetKeys(*cursorArtifact)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := pool.Exec(ctx, `update document_block_spans_copy set verifying = false, verified_at = now() where verifying`); err != nil {
				return fmt.Errorf("end the block texts verification: %w", err)
			}
			return nil
		}
		result, err := tick.checkRange(ctx, document, from, tick.c.keysOf(document), true)
		if err != nil {
			return tick.fail(ctx, document, copyStepVerify, err)
		}
		tick.stats.Checked += result.compared
		tick.budget -= max(1, result.compared)
		if tick.stopped {
			return nil
		}
		if result.large != nil {
			if _, err := tick.compareAlone(ctx, document, *result.large, result.largeBytes, true); err != nil {
				return tick.fail(ctx, document, copyStepVerify, err)
			}
			tick.stats.Checked++
		}
		if result.end || result.skipped {
			tick.c.forgetKeys(document)
		}
	}
	return nil
}

// copyTx is one transaction of the copy: its step, its document and version, and for a large key's
// transaction (oversized) the key and the larger of its own text's bytes and its holder's, which
// scale its limits. unlocked is the owed entry's transaction, which takes no owner lock.
type copyTx struct {
	step      string
	document  string
	version   int
	block     string
	bytes     int64
	oversized bool
	unlocked  bool
}

// oversizedLine is the message of the line each transaction of a large key logs (inTx).
const oversizedLine = "dispatch: block text over the byte cap held in a transaction of its own"

// inTx runs work in one transaction of the copy: it begins with the server bounds (its first
// statement), takes the document's owner lock (lockArtifactOwner) unless it is the owed entry's,
// runs work, which calls stage at its stages, and commits. Its Go deadline is copyBatchDeadline, a
// check range's the range deadline; a large key's limits, server and Go alike, grow with its bytes
// at oversizedCopyBytesPerSecond with a margin of two, and it logs a line of its own
// (oversizedLine) once it ends: its key (the event's Block, which a detach sets to the dependent
// it detached), its step, its bytes, how long it held the owner lock, to the microsecond, and how
// it ended. It hands each stage to its hook, and the step to the stop hook once it commits. A
// transaction that passes its Go deadline or a server bound (serverEndedOnTime), or whose
// connection is lost once it has held the owner lock for copyIdleBound (connectionLost), as the
// server's end of a session idle past that bound can reach the client, answers an error wrapping
// errCopyDeadline.
func (tick *copyTick) inTx(ctx context.Context, spec copyTx, work func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error) error {
	c := tick.c
	deadline := c.limits.batchDeadline()
	if spec.step == copyStepCheck || spec.step == copyStepVerify {
		deadline = c.limits.checkDeadline()
	}
	statement, transaction := copyStatementBound, copyTransactionBound
	hook := c.duringCopyBatch
	switch {
	case spec.oversized:
		scaled := c.limits.scaled(spec.bytes)
		statement, transaction, deadline = max(statement, scaled), max(transaction, scaled), max(deadline, scaled)
		if c.oversizedGoDeadline != nil {
			deadline = c.oversizedGoDeadline(deadline)
		}
		hook = c.duringOversizedCopy
	case spec.step == copyStepCheck || spec.step == copyStepVerify:
		hook = c.duringVerifyRange
	case spec.step == copyStepOwedEntry || spec.step == copyStepOwedDelete:
		hook = c.duringOwedEntry
	}
	event := copyEvent{Step: spec.step, Artifact: spec.document, Version: spec.version, Block: spec.block, Bytes: spec.bytes}
	call := func(ctx context.Context, stage string, tx pgx.Tx) error {
		event.Stage, event.Tx = stage, tx
		if hook == nil {
			return nil
		}
		return hook(ctx, event)
	}
	batchCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	var lockedAt time.Time
	err := func() error {
		tx, err := tick.s.store.Pool.Begin(batchCtx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(batchCtx, copyBoundsStatement, milliseconds(transaction), milliseconds(statement), milliseconds(copyIdleBound)); err != nil {
			return err
		}
		if !spec.unlocked {
			if _, _, err := lockArtifactOwner(batchCtx, tx, spec.document); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errCopyDocumentGone
				}
				return err
			}
			lockedAt = time.Now()
		}
		if err := call(batchCtx, copyStageLocked, tx); err != nil {
			return err
		}
		if err := work(batchCtx, tx, &event, func(stage string) error { return call(batchCtx, stage, tx) }); err != nil {
			return err
		}
		return tx.Commit(batchCtx)
	}()
	var held time.Duration
	if !lockedAt.IsZero() {
		held = time.Since(lockedAt)
		tick.stats.LockHeldMax = max(tick.stats.LockHeldMax, held)
	}
	ended := copyStageCommitted
	if copyWrites(spec.step) {
		tick.budget -= event.Rows
	}
	if err != nil {
		ended = copyStageRolledBack
		tick.stats.RolledBack++
	} else if copyWrites(spec.step) {
		tick.stats.Rows += event.Rows
		tick.stats.Held += event.Held
	}
	if spec.oversized {
		if tick.largeKeys == nil {
			tick.largeKeys = map[copyLargeKey]bool{}
		}
		tick.largeKeys[copyLargeKey{spec.document, copyKeyRef{event.Block, spec.version}}] = true
		tick.stats.OversizedTexts = len(tick.largeKeys)
		tick.stats.OversizedLargestBytes = max(tick.stats.OversizedLargestBytes, spec.bytes)
		tick.stats.OversizedLockHeldMax = max(tick.stats.OversizedLockHeldMax, held)
		tick.s.log().Info(oversizedLine,
			"artifact", spec.document, "block", event.Block, "version", spec.version, "step", spec.step,
			"bytes", spec.bytes, "lock_held_ms", float64(held.Microseconds())/1000, "outcome", ended)
	}
	_ = call(ctx, ended, nil)
	if err == nil {
		if c.stopCopy != nil && c.stopCopy(event) {
			tick.stopped = true
		}
		return nil
	}
	if ctx.Err() == nil && (batchCtx.Err() != nil || serverEndedOnTime(err) || held >= copyIdleBound && connectionLost(err)) {
		tick.missed = true
		if copyWrites(spec.step) {
			c.halve(spec.document, false)
		}
		return fmt.Errorf("%w: %s of %s: %w", errCopyDeadline, spec.step, spec.document, err)
	}
	return err
}

// copyWrites reports whether step is a batch that writes rows of document_block_spans, whose rows
// count against the tick's and whose missed deadline halves its document's cap.
func copyWrites(step string) bool {
	switch step {
	case copyStepCopy, copyStepSubBatch, copyStepDetach, copyStepReplace, copyStepRepair, copyStepForm:
		return true
	}
	return false
}

// serverEndedOnTime reports an error of the server's bounds: a statement over statement_timeout
// (57014), a transaction over transaction_timeout (25P04), or one idle between two statements past
// idle_in_transaction_session_timeout (25P03).
func serverEndedOnTime(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "25P04" || pgErr.Code == "25P03")
}

// connectionLost reports an error of a connection the server closed or the network lost: its end
// of file, a reset or a broken pipe (a net.Error), or a statement pgx refused on the connection it
// closed after one of those. The server can close the socket of a session it ends at a bound
// before the client reads the error that names the bound.
func connectionLost(err error) bool {
	var netErr net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, pgconn.ErrConnClosed) ||
		errors.As(err, &netErr)
}

// milliseconds is d as a setting's value in milliseconds.
func milliseconds(d time.Duration) string {
	return fmt.Sprintf("%dms", d.Milliseconds())
}

// summarize reads what the copy owes after the tick: the owed entries, those naming a version in
// rehold and the oldest rehold_since, and the copy row's sweeping and verifying.
func (tick *copyTick) summarize(ctx context.Context) error {
	var oldest *time.Time
	if err := tick.s.store.Pool.QueryRow(ctx, `
		select (select count(*) from document_block_spans_owed),
		       (select count(*) from document_block_spans_owed where rehold is not null),
		       (select min(rehold_since) from document_block_spans_owed),
		       coalesce((select sweeping from document_block_spans_copy), false),
		       coalesce((select verifying from document_block_spans_copy), false)
	`).Scan(&tick.stats.LeftToCopy, &tick.stats.ReholdVersions, &oldest, &tick.stats.Sweeping, &tick.stats.Verifying); err != nil {
		return fmt.Errorf("count what the block texts copy owes: %w", err)
	}
	if oldest != nil {
		tick.stats.ReholdOldestAge = max(0, tick.now().Sub(*oldest))
	}
	progressed := tick.stats.Rows > 0 || tick.stats.Documents > 0 || tick.stats.Checked > 0
	tick.stats.Full = tick.budget <= 0 || tick.missed ||
		progressed && (tick.stats.Sweeping || tick.stats.Verifying || tick.stats.LeftToCopy > 0)
	return nil
}

// log writes the tick's line, dispatch: block texts copied, unless the copy has nothing left and
// the tick did nothing.
func (tick *copyTick) log() {
	stats := tick.stats
	if stats.Documents == 0 && stats.Rows == 0 && stats.Mismatches == 0 && stats.Checked == 0 && stats.RolledBack == 0 &&
		stats.OversizedTexts == 0 && stats.LeftToCopy == 0 && stats.ReholdVersions == 0 && !stats.Sweeping && !stats.Verifying {
		return
	}
	tick.s.log().Info("dispatch: block texts copied", "documents", stats.Documents, "rows", stats.Rows,
		"held", stats.Held, "mismatches", stats.Mismatches, "checked", stats.Checked, "rolled_back", stats.RolledBack,
		"left_to_copy", stats.LeftToCopy, "lock_held_max_ms", stats.LockHeldMax.Milliseconds(),
		"rehold_versions", stats.ReholdVersions, "rehold_oldest_age_s", int64(stats.ReholdOldestAge.Seconds()),
		"oversized_texts", stats.OversizedTexts, "oversized_largest_bytes", stats.OversizedLargestBytes,
		"oversized_lock_held_max_ms", stats.OversizedLockHeldMax.Milliseconds(),
		"sweeping", stats.Sweeping, "verifying", stats.Verifying)
}
