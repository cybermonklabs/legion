package docs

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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	copyBatchRows                     = 2000
	copyByteCap                 int64 = 8 << 20
	copyRowsPerTick                   = 20000
	verifyBatchKeys                   = 2000
	copyBatchDeadline                 = 500 * time.Millisecond
	oversizedCopyBytesPerSecond int64 = 32 << 20
)

const (
	copyStatementBound   = 500 * time.Millisecond
	copyTransactionBound = 800 * time.Millisecond
	copyIdleBound        = 200 * time.Millisecond
	copyListBatch        = 20
	copyServerVersion    = 170000
)

const copyBoundsStatement = `select set_config('transaction_timeout', $1, true),
	set_config('idle_in_transaction_session_timeout', $3, true),
	set_config('lock_timeout', '500ms', true),
	set_config('statement_timeout', $2, true)`

const copyPlanBoundsStatement = `select set_config('statement_timeout', '30s', true),
	set_config('lock_timeout', '5s', true),
	set_config('idle_in_transaction_session_timeout', '30s', true)`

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

const (
	copyVersionRowsStatement = `
		select t.version, t.block_id, t.text, s.block_id is not null, s.text,
		       coalesce(s.held_in, ''), coalesce(s.start, 0), coalesce(s.length, 0)
		from document_block_texts t
		left join document_block_spans s on s.artifact_id = t.artifact_id and s.block_id = t.block_id and s.version = t.version
		where t.artifact_id = $1 and t.version = any($2::integer[])
		order by t.version, t.block_id`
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
	copyDetachStatement = `
		update document_block_spans s set
			text = (
				select case when t.block_id is not null then t.text else substr(h.text, s.start + 1, s.length) end
				from document_block_spans h
				left join document_block_texts t on t.artifact_id = $1 and t.block_id = s.block_id and t.version = $2
				where h.artifact_id = $1 and h.block_id = $3 and h.version = $2
			),
			held_in = null, start = null, length = null
		where s.artifact_id = $1 and s.version = $2 and s.block_id = any(array(
			select d.block_id from (
				select d.block_id, d.held_in from document_block_spans d
				where d.artifact_id = $1 and d.version = $2 and d.block_id = any($4::text[])
				offset 0
			) d
			where d.held_in = $3
		))
		returning s.block_id`
	copyHeldCountStatement = `
		select count(*) from document_block_spans where artifact_id = $1 and version = $2 and held_in = $3`
	copyClearReholdStatement = `
		update document_block_spans_owed set rehold = null, rehold_since = null
		where artifact_id = $1 and rehold = $2`
	copyVerifyCursorStatement = `
		update document_block_spans_copy set verify_artifact = $1, verify_block = $2, verify_version = $3 where verifying`
	copyMismatchesStatement = `update document_block_spans_copy set mismatches = mismatches + $1`
	copyReadBackStatement   = `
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

func checkStep(sweep bool) string {
	if sweep {
		return copyStepVerify
	}
	return copyStepCheck
}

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

type copyEvent struct {
	Step, Stage string
	Artifact    string
	Version     int
	Block       string
	Bytes       int64
	Rows, Held  int
	Tx          pgx.Tx
}

type blockTextsCopy struct {
	limits              copyLimits
	hold                func(ids []string, texts []*string) []refs.BlockSpan
	now                 func() time.Time
	duringCopyBatch     func(ctx context.Context, event copyEvent) error
	duringVerifyRange   func(ctx context.Context, event copyEvent) error
	duringOversizedCopy func(ctx context.Context, event copyEvent) error
	oversizedGoDeadline func(scaled time.Duration) time.Duration
	duringCopyPlan      func(ctx context.Context, event copyEvent)
	duringOwedEntry     func(ctx context.Context, event copyEvent) error
	stopCopy            func(event copyEvent) bool
	serverVersion       func(read int) int

	mu    sync.Mutex
	sizes map[string]copySizes
}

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

func (l copyLimits) scaled(bytes int64) time.Duration {
	rate := cmp.Or(l.oversizedBytesPerSecond, oversizedCopyBytesPerSecond)
	return time.Duration(2 * bytes * int64(time.Second) / rate)
}

type copySizes struct{ rows, keys int }

func (c *blockTextsCopy) capOf(document string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return min(cmp.Or(c.sizes[document].rows, c.limits.rows()), c.limits.perTick())
}

func (c *blockTextsCopy) keysOf(document string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cmp.Or(c.sizes[document].keys, c.limits.keys())
}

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

func (c *blockTextsCopy) forget(document string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.sizes, document)
}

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
	Absent                bool
	Documents, Rows, Held int
	Mismatches            int64
	Checked               int
	RolledBack            int
	LeftToCopy            int
	ReholdVersions        int
	ReholdOldestAge       time.Duration
	LockHeldMax           time.Duration
	OversizedTexts        int
	OversizedLargestBytes int64
	OversizedLockHeldMax  time.Duration
	Sweeping, Verifying   bool
	Full                  bool
}

var (
	errCopyStale        = errors.New("the document was written since the copy's plan")
	errCopyDocumentGone = errors.New("the document is gone")
	errCopyHeld         = errors.New("a row of the spans is still held in the holder")
	errCopyDeadline     = errors.New("the copy's batch passed its deadline")
)

type copyMismatch struct{ keys []copyKeyRef }

func (m *copyMismatch) Error() string {
	return fmt.Sprintf("the spans read %d keys otherwise than document_block_texts, first %s@v%d", len(m.keys), m.keys[0].id, m.keys[0].version)
}

type copyKeyRef struct {
	id      string
	version int
}

type copyKey struct {
	id            string
	text          *string
	stored        bool
	own           *string
	heldIn        string
	start, length int
	reads         *string
}

func (k copyKey) present() bool { return k.own != nil || k.heldIn != "" }

func (k copyKey) differs() bool {
	if !k.stored {
		return false
	}
	if k.present() != (k.text != nil) {
		return true
	}
	return k.text != nil && (k.reads == nil || *k.reads != *k.text)
}

func (k copyKey) storedAs(span refs.BlockSpan) bool {
	if span.HeldIn != "" {
		return k.heldIn == span.HeldIn && k.start == span.Start && k.length == span.Length
	}
	return k.heldIn == ""
}

func textBytes(text *string) int64 {
	if text == nil {
		return 0
	}
	return int64(len(*text))
}

type copyVersion struct {
	number int
	keys   []copyKey
	form   []refs.BlockSpan
	at     map[string]int
	deps   map[string][]int
}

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

type copyOp struct {
	copyKeyRef
	span         refs.BlockSpan
	bytes, reads int64
}

func (v *copyVersion) holderBytes(id string) int64 {
	if at, found := v.at[id]; found {
		return textBytes(v.keys[at].text)
	}
	return 0
}

func (v *copyVersion) storedHolderBytes(id string) int64 {
	if at, found := v.at[id]; found {
		return textBytes(v.keys[at].own)
	}
	return 0
}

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

func (v *copyVersion) detachOps(holder string) []copyOp {
	holderBytes := max(v.storedHolderBytes(holder), v.holderBytes(holder))
	deps := v.deps[holder]
	ops := make([]copyOp, len(deps))
	for index, dep := range deps {
		key := v.keys[dep]
		ops[index] = copyOp{copyKeyRef: copyKeyRef{key.id, v.number}, bytes: textBytes(key.text)}
		ops[index].reads = max(ops[index].bytes, holderBytes)
	}
	return ops
}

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

func (r *runeIndex) offset(n int) int {
	mark := min(n/runeIndexStep, len(r.marks)-1)
	at := r.marks[mark]
	for left := n - mark*runeIndexStep; left > 0 && at < len(r.text); left-- {
		_, size := utf8.DecodeRuneInString(r.text[at:])
		at += size
	}
	return at
}

func (r *runeIndex) slice(start, length int) string {
	return r.text[r.offset(start):r.offset(start+length)]
}

type copyTick struct {
	s         *Service
	c         *blockTextsCopy
	budget    int
	stats     BlockTextsCopied
	largeKeys map[copyLargeKey]bool
	stopped   bool
	missed    bool
}

type copyLargeKey struct {
	document string
	copyKeyRef
}

func (tick *copyTick) over() bool { return tick.stopped || tick.budget <= 0 }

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

func uuidAfter(after string) string {
	return cmp.Or(after, "00000000-0000-0000-0000-000000000000")
}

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

type copyEntry struct {
	found      bool
	generation int64
	rehold     *int
}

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

func readEntry(ctx context.Context, q store.Queryer, document string) (copyEntry, error) {
	entry := copyEntry{found: true}
	err := q.QueryRow(ctx, `
		select generation, rehold from document_block_spans_owed where artifact_id = $1
	`, document).Scan(&entry.generation, &entry.rehold)
	if errors.Is(err, pgx.ErrNoRows) {
		return copyEntry{}, nil
	}
	return entry, err
}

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

func (s copySurvey) numbers(rehold *int) []int {
	numbers := make([]int, 0, len(s.versions))
	for _, version := range s.versions {
		if rehold == nil || version.number != *rehold {
			numbers = append(numbers, version.number)
		}
	}
	return numbers
}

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

func (tick *copyTick) planned(document string, number int, step string) bool {
	if tick.c.stopCopy != nil && tick.c.stopCopy(copyEvent{Step: step, Stage: copyStagePlanned, Artifact: document, Version: number}) {
		tick.stopped = true
	}
	return tick.stopped
}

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

func (tick *copyTick) runRepair(ctx context.Context, document string, v *copyVersion, generation int64, holders []string, others []copyOp) (bool, error) {
	capRows, byteCap := tick.c.capOf(document), tick.c.limits.cap()
	for _, holder := range holders {
		for _, chunk := range chunkOps(v.detachOps(holder), capRows, byteCap) {
			if !tick.fits(len(chunk)) {
				return false, nil
			}
			spec := copyTx{step: copyStepDetach, document: document, version: v.number}
			if len(chunk) == 1 && chunk[0].reads > byteCap {
				spec.oversized, spec.bytes, spec.block = true, chunk[0].reads, chunk[0].id
			}
			if err := tick.detach(ctx, spec, generation, holder, chunk); err != nil || tick.stopped {
				return false, err
			}
		}
		if tick.over() {
			return false, nil
		}
		spec := copyTx{step: copyStepReplace, document: document, version: v.number}
		if holderBytes := max(v.storedHolderBytes(holder), v.holderBytes(holder)); holderBytes > byteCap {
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
	for _, chunk := range chunkOps(others, capRows, byteCap) {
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

func (tick *copyTick) detach(ctx context.Context, spec copyTx, generation int64, holder string, chunk []copyOp) error {
	ids := make([]string, len(chunk))
	for index, op := range chunk {
		ids[index] = op.id
	}
	return tick.inTx(ctx, spec, func(ctx context.Context, tx pgx.Tx, event *copyEvent, stage func(string) error) error {
		if err := tick.nameReholdAt(ctx, tx, spec.document, spec.version, generation); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, copyDetachStatement, spec.document, spec.version, holder, ids)
		if err != nil {
			return err
		}
		detached, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		event.wrote(len(detached), 0)
		if err := stage(copyStageWritten); err != nil {
			return err
		}
		keys := make([]copyKeyRef, len(detached))
		for index, id := range detached {
			keys[index] = copyKeyRef{id, spec.version}
		}
		return readBack(ctx, tx, spec.document, keys)
	})
}

func (tick *copyTick) nameReholdAt(ctx context.Context, tx pgx.Tx, document string, number int, generation int64) error {
	if err := requireGeneration(ctx, tx, document, generation); err != nil {
		return err
	}
	return nameRehold(ctx, tx, document, number, tick.now())
}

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

func refsOf(ops []copyOp) []copyKeyRef {
	keys := make([]copyKeyRef, len(ops))
	for index, op := range ops {
		keys[index] = op.copyKeyRef
	}
	return keys
}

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

func collectKeys(rows pgx.Rows) ([]copyKeyRef, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (copyKeyRef, error) {
		var key copyKeyRef
		err := row.Scan(&key.id, &key.version)
		return key, err
	})
}

func (event *copyEvent) wrote(own, held int) {
	event.Rows, event.Held = own+held, held
}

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

type checkResult struct {
	compared, mismatched int
	last                 copyKeyRef
	large                *copyKeyRef
	largeBytes           int64
	end, skipped         bool
}

var startKey = copyKeyRef{version: -1}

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

type copyTx struct {
	step      string
	document  string
	version   int
	block     string
	bytes     int64
	oversized bool
	unlocked  bool
}

const oversizedLine = "dispatch: block text over the byte cap held in a transaction of its own"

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
		tick.largeKeys[copyLargeKey{spec.document, copyKeyRef{spec.block, spec.version}}] = true
		tick.stats.OversizedTexts = len(tick.largeKeys)
		tick.stats.OversizedLargestBytes = max(tick.stats.OversizedLargestBytes, spec.bytes)
		tick.stats.OversizedLockHeldMax = max(tick.stats.OversizedLockHeldMax, held)
		tick.s.log().Info(oversizedLine,
			"artifact", spec.document, "block", spec.block, "version", spec.version, "step", spec.step,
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

func copyWrites(step string) bool {
	switch step {
	case copyStepCopy, copyStepSubBatch, copyStepDetach, copyStepReplace, copyStepRepair, copyStepForm:
		return true
	}
	return false
}

func serverEndedOnTime(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "25P04" || pgErr.Code == "25P03")
}

func connectionLost(err error) bool {
	var netErr net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, pgconn.ErrConnClosed) ||
		errors.As(err, &netErr)
}

func milliseconds(d time.Duration) string {
	return fmt.Sprintf("%dms", d.Milliseconds())
}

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
