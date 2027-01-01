package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	mixEditDepth     = 8
	mixEditConns     = 4
	mixEditWalkBytes = 1 << 20
	mixEditDiffMax   = 1 << 20
)

type mixEditBody struct {
	Ops            []replayEditOp `json:"ops"`
	Summary        string         `json:"summary,omitempty"`
	source, target string
}

type mixEditStep struct {
	undo, redo mixEditBody
}

type mixEditWalk struct {
	texts    []string
	steps    []mixEditStep
	fallback bool
	depth    int
	back     bool
}

func (w *mixEditWalk) next() (body mixEditBody, down bool) {
	switch w.depth {
	case 0:
		w.back = true
	case len(w.steps):
		w.back = false
	}
	if w.back {
		return w.steps[w.depth].undo, true
	}
	return w.steps[w.depth-1].redo, false
}

func (w *mixEditWalk) answered(down, landed bool) {
	switch {
	case !landed && !w.fallback:
		w.fallBack()
	case !landed:
		w.back = !down
	case down:
		w.depth++
	default:
		w.depth--
	}
}

type mixEditVersion struct {
	number  int
	text    string
	named   bool
	summary string
}

func (v mixEditVersion) summaryOf() string {
	if !v.named {
		return ""
	}
	return v.summary
}

func planEditWalk(newestFirst []mixEditVersion) *mixEditWalk {
	var vs []mixEditVersion
	for _, v := range newestFirst {
		if len(vs) > 0 && vs[len(vs)-1].text == v.text {
			continue
		}
		vs = append(vs, v)
	}
	w := &mixEditWalk{}
	for j := 0; j+1 < len(vs); j++ {
		newer, older := vs[j], vs[j+1]
		undo, ok := editOps(newer.text, older.text)
		if !ok {
			break
		}
		redo, ok := editOps(older.text, newer.text)
		if !ok {
			break
		}
		w.steps = append(w.steps, mixEditStep{
			undo: mixEditBody{Ops: undo, Summary: older.summaryOf(), source: newer.text, target: older.text},
			redo: mixEditBody{Ops: redo, Summary: newer.summaryOf(), source: older.text, target: newer.text},
		})
	}
	if len(w.steps) == 0 {
		return fallbackEditWalk(vs)
	}
	for _, v := range vs[:len(w.steps)+1] {
		w.texts = append(w.texts, v.text)
	}
	if slices.ContainsFunc(w.steps, func(step mixEditStep) bool { return max(len(step.undo.Ops), len(step.redo.Ops)) > mixEditOpsMax }) {
		w.fallBack()
	}
	return w
}

func fallbackEditWalk(vs []mixEditVersion) *mixEditWalk {
	if len(vs) < 2 {
		return nil
	}
	older, newer := vs[1], vs[0]
	removed, added := changedChunks(older.text, newer.text)
	if len(removed) == 0 && len(added) == 0 {
		return nil
	}
	w := &mixEditWalk{fallback: true, texts: []string{newer.text}}
	w.carryOver(mixEditStep{undo: mixEditBody{Summary: older.summaryOf()}, redo: mixEditBody{Summary: newer.summaryOf()}}, older.text)
	if len(w.steps) == 0 {
		return nil
	}
	return w
}

func (w *mixEditWalk) align(text string) bool {
	for depth, source := range w.texts {
		if strings.TrimRight(text, "\n") == strings.TrimRight(source, "\n") {
			w.depth = depth
			w.back = true
			return true
		}
	}
	return false
}

func changedChunks(older, newer string) (removed, added []string) {
	was, _ := mdChunkTexts(older)
	now, _ := mdChunkTexts(newer)
	encoded := chunkLines(was)
	diff, _ := dispatchtext.UnifiedDiffCut(encoded, chunkLines(now), math.MaxInt)
	runs, _ := diffRuns(strings.Split(encoded, "\n"), diff)
	for _, run := range runs {
		removed = append(removed, chunkTexts(run.removed)...)
		added = append(added, chunkTexts(run.added)...)
	}
	return removed, added
}

func mdChunkTexts(text string) ([]string, bool) {
	body := strings.TrimRight(text, "\n")
	if body == "" {
		return nil, true
	}
	lines := strings.Split(body, "\n")
	code := dispatchtext.CodeBlockLines(body)
	var chunks []string
	depth, start := 0, -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		inCode := i < len(code) && code[i]
		if !inCode && strings.HasPrefix(trimmed, ":::") {
			if closesTypedBlock(trimmed) {
				depth = max(0, depth-1)
			} else {
				depth++
			}
		}
		if trimmed == "" && !inCode && depth == 0 {
			if start >= 0 {
				chunks = append(chunks, strings.Join(lines[start:i], "\n"))
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		chunks = append(chunks, strings.Join(lines[start:], "\n"))
	}
	return chunks, depth == 0 && strings.Join(chunks, "\n\n") == body
}

const mixChunkJoint = "\x1f"

func chunkLines(chunks []string) string {
	encoded := make([]string, len(chunks))
	for i, c := range chunks {
		encoded[i] = strings.ReplaceAll(c, "\n", mixChunkJoint)
	}
	return strings.Join(encoded, "\n")
}

func chunkTexts(encoded []string) []string {
	out := make([]string, len(encoded))
	for i, c := range encoded {
		out[i] = strings.ReplaceAll(c, mixChunkJoint, "\n")
	}
	return out
}

func editOps(from, to string) ([]replayEditOp, bool) {
	cur, ok := mdChunkTexts(from)
	if !ok || strings.Contains(from, mixChunkJoint) {
		return nil, false
	}
	want, ok := mdChunkTexts(to)
	if !ok || strings.Contains(to, mixChunkJoint) {
		return nil, false
	}
	encoded := chunkLines(cur)
	diff, cut := dispatchtext.UnifiedDiffCut(encoded, chunkLines(want), mixEditDiffMax)
	if cut || diff == "" {
		return nil, false
	}
	runs, ok := diffRuns(strings.Split(encoded, "\n"), diff)
	if !ok {
		return nil, false
	}
	removed := 0
	for _, run := range runs {
		removed += len(run.removed)
	}
	if len(cur) >= 5 && removed*10 >= len(cur)*9 {
		return nil, false
	}
	var ops []replayEditOp
	shift := 0
	for _, run := range runs {
		at := run.at + shift
		old, added := chunkTexts(run.removed), chunkTexts(run.added)
		step, ok := chunkRunOps(cur, at, old, added)
		if !ok {
			return nil, false
		}
		ops = append(ops, step...)
		cur = slices.Concat(cur[:at], added, cur[at+len(old):])
		shift += len(added) - len(old)
	}
	if !slices.Equal(cur, want) || len(ops) == 0 {
		return nil, false
	}
	return ops, true
}

func chunkLine(chunks []string, idx int) int {
	line := 0
	for _, c := range chunks[:idx] {
		line += strings.Count(c, "\n") + 2
	}
	return line
}

func chunkDoc(chunks []string) *mdDoc {
	return scanMarkdown(strings.Join(chunks, "\n\n"))
}

func chunkRunOps(cur []string, at int, old, added []string) ([]replayEditOp, bool) {
	if len(old) == len(added) {
		if ops, ok := chunkLineOps(cur, at, old, added); ok {
			return ops, true
		}
	}
	work := slices.Clone(cur)
	var ops []replayEditOp
	for range old {
		del, ok := chunkDelete(chunkDoc(work), work, at)
		if !ok {
			return nil, false
		}
		ops = append(ops, del...)
		work = slices.Delete(work, at, at+1)
	}
	if len(added) == 0 {
		return ops, true
	}
	ins, ok := chunkInsert(chunkDoc(work), work, at, added)
	if !ok {
		return nil, false
	}
	return append(ops, ins), true
}

func chunkLineOps(cur []string, at int, old, added []string) ([]replayEditOp, bool) {
	work := slices.Clone(cur)
	var ops []replayEditOp
	for k := range old {
		if old[k] == added[k] {
			continue
		}
		was, now := strings.Split(old[k], "\n"), strings.Split(added[k], "\n")
		if len(was) != len(now) {
			return nil, false
		}
		first := chunkLine(work, at+k)
		for li := range was {
			if was[li] == now[li] {
				continue
			}
			find, with, ok := lineOp(chunkDoc(work), first+li, now[li])
			if !ok {
				return nil, false
			}
			ops = append(ops, replayEditOp{Op: "replace", Find: find, With: &with})
			lines := strings.Split(work[at+k], "\n")
			lines[li] = now[li]
			work[at+k] = strings.Join(lines, "\n")
		}
	}
	return ops, len(ops) > 0
}

var (
	typedBlockOpening = regexp.MustCompile(`^:{3,}[A-Za-z][\w-]*\{#([^\s}]+)`)
	headingLine       = regexp.MustCompile(`^#{1,6} +(\S.*)$`)
	topListItem       = regexp.MustCompile(`^(?:[-*+]|\d+[.)]) +(\S.*)$`)
)

func typedBlockID(chunk string) string {
	lines := strings.Split(chunk, "\n")
	if len(lines) < 2 || !closesTypedBlock(strings.TrimSpace(lines[len(lines)-1])) {
		return ""
	}
	if m := typedBlockOpening.FindStringSubmatch(lines[0]); m != nil {
		return m[1]
	}
	return ""
}

func renderedOnce(d *mdDoc, s string) bool {
	return s != "" && strings.Count(d.rendered, s) == 1
}

func chunkDelete(d *mdDoc, chunks []string, idx int) ([]replayEditOp, bool) {
	chunk := chunks[idx]
	if id := typedBlockID(chunk); id != "" {
		return []replayEditOp{{Op: "delete", Block: id}}, true
	}
	first := chunkLine(chunks, idx)
	lines := strings.Split(chunk, "\n")
	if len(lines) == 1 {
		op, ok := lineDelete(d, first, lines[0])
		return []replayEditOp{op}, ok
	}
	var ops []replayEditOp
	for i, l := range lines {
		m := topListItem.FindStringSubmatch(l)
		if m == nil || !d.lines[first+i].editable || !renderedOnce(d, renderedLine(m[1])) {
			return nil, false
		}
		ops = append(ops, replayEditOp{Op: "delete", Find: l})
	}
	return ops, true
}

func lineDelete(d *mdDoc, li int, line string) (replayEditOp, bool) {
	if !d.lines[li].editable {
		return replayEditOp{}, false
	}
	if _, plain := plainBytes(line); plain == nil {
		return replayEditOp{}, false
	}
	if m := headingLine.FindStringSubmatch(line); m != nil {
		return replayEditOp{Op: "delete", Find: "# " + m[1]}, renderedOnce(d, renderedLine(m[1]))
	}
	if m := topListItem.FindStringSubmatch(line); m != nil {
		return replayEditOp{Op: "delete", Find: line}, renderedOnce(d, renderedLine(m[1]))
	}
	if blockStart(line) > 0 || strings.HasPrefix(line, "|") {
		return replayEditOp{}, false
	}
	return replayEditOp{Op: "delete", Find: line}, strings.Count(d.text, line) == 1 && renderedOnce(d, renderedLine(line))
}

func chunkAnchor(d *mdDoc, chunks []string, idx int) (string, bool) {
	chunk := chunks[idx]
	if id := typedBlockID(chunk); id != "" {
		return "block:" + id, true
	}
	if strings.Contains(chunk, "\n") {
		return "", false
	}
	li := chunkLine(chunks, idx)
	if !d.lines[li].editable || strings.HasPrefix(chunk, "|") || (blockStart(chunk) > 0 && !headingLine.MatchString(chunk)) {
		return "", false
	}
	return d.anchorRun(li)
}

func listItemAt(chunk string, last bool) bool {
	lines := strings.Split(chunk, "\n")
	line := lines[0]
	if last {
		line = lines[len(lines)-1]
	}
	return topListItem.MatchString(line)
}

func chunkInsert(d *mdDoc, chunks []string, idx int, added []string) (replayEditOp, bool) {
	fragment := strings.Join(added, "\n\n")
	hasPrev, hasNext := idx > 0, idx < len(chunks)
	if hasPrev && (!listItemAt(chunks[idx-1], true) || !listItemAt(added[0], false)) {
		if quote, ok := chunkAnchor(d, chunks, idx-1); ok {
			return replayEditOp{Op: "insert", After: quote, Markdown: fragment}, true
		}
	}
	if hasNext && (!listItemAt(added[len(added)-1], true) || !listItemAt(chunks[idx], false)) {
		if quote, ok := chunkAnchor(d, chunks, idx); ok {
			return replayEditOp{Op: "insert", Before: quote, Markdown: fragment}, true
		}
	}
	switch {
	case !hasPrev:
		return replayEditOp{Op: "insert", Before: "start", Markdown: fragment}, true
	case !hasNext && (!listItemAt(chunks[idx-1], true) || !listItemAt(added[0], false)):
		return replayEditOp{Op: "insert", After: "end", Markdown: fragment}, true
	}
	return replayEditOp{}, false
}

type mixEditCounts struct {
	Walked            int64 `json:"walked"`
	Guarded           int64 `json:"guarded"`
	WalkedOps         int64 `json:"walked_ops"`
	Fallback          int64 `json:"fallback"`
	Refused           int64 `json:"refused"`
	NotLanded         int64 `json:"not_landed"`
	Unanswered        int64 `json:"unanswered"`
	Unread            int64 `json:"unread"`
	Unchanged         int64 `json:"unchanged"`
	Moved             int64 `json:"moved"`
	Documents         int64 `json:"documents"`
	FallbackDocuments int64 `json:"fallback_documents"`

	NoEditBy map[string]int64 `json:"no_edit_by,omitempty"`
}

type mixEditSlot struct {
	mu      sync.Mutex
	read    bool
	adrift  bool
	deletes int64
	walk    *mixEditWalk
	token   string
	holds   bool
	counted bool
	kept    bool
}

type mixEditWalks struct {
	pgURL          string
	open           sync.Mutex
	pool           *pgxpool.Pool
	form           versions.Form
	database       *store.Store
	documentsStore *docs.PgVersioned
	questions      bool

	mu       sync.Mutex
	slots    map[string]*mixEditSlot
	prepared []string
	cells    map[string][]string
	next     int
	noEdit   map[string]bool
	noEditBy map[string]int64
	turns    []editTurn

	moved     atomic.Int64
	keptBytes atomic.Int64

	walked, walkedOps, guarded, fallback, refused, notLanded, unanswered, unread, unchanged, documents, fallbackDocuments atomic.Int64
}

func newMixEditWalks(pgURL string) *mixEditWalks {
	return &mixEditWalks{pgURL: pgURL, slots: map[string]*mixEditSlot{}, noEdit: map[string]bool{}, noEditBy: map[string]int64{}}
}

func (ws *mixEditWalks) connect(ctx context.Context) error {
	ws.open.Lock()
	defer ws.open.Unlock()
	if ws.pool != nil {
		return nil
	}
	cfg, err := pgxpool.ParseConfig(ws.pgURL)
	if err != nil {
		return fmt.Errorf("the edits' versions: %w", err)
	}
	cfg.MaxConns = mixEditConns
	pool, err := pgxpool.NewWithConfig(context.WithoutCancel(ctx), cfg)
	if err != nil {
		return fmt.Errorf("the edits' versions: %w", err)
	}
	form, err := versions.ReadForm(ctx, pool)
	if err != nil {
		pool.Close()
		return fmt.Errorf("the edits' versions: %w", err)
	}
	if _, err := pool.Exec(ctx, mixEditSourcesDDL); err != nil {
		pool.Close()
		return fmt.Errorf("the edits' source history: %w", err)
	}
	var questions bool
	if err := pool.QueryRow(ctx, `select to_regclass('public.document_scope_questions') is not null`).Scan(&questions); err != nil {
		pool.Close()
		return fmt.Errorf("the edits' document_scope_questions: %w", err)
	}
	database := &store.Store{Pool: store.NewPool(pool)}
	ws.pool, ws.form, ws.database, ws.questions = pool, form, database, questions
	ws.documentsStore = docs.NewPgVersioned(database)
	return nil
}

func (ws *mixEditWalks) close() {
	if ws == nil {
		return
	}
	ws.open.Lock()
	defer ws.open.Unlock()
	if ws.database != nil {
		ws.database.Pool.Close()
	}
}

func (ws *mixEditWalks) slot(id string) *mixEditSlot {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	slot := ws.slots[id]
	if slot == nil {
		slot = &mixEditSlot{}
		ws.slots[id] = slot
	}
	return slot
}

func (ws *mixEditWalks) hold(ctx context.Context, id string) *mixEditSlot {
	slot := ws.slot(id)
	turn := editTurn{asked: time.Now()}
	if !slot.mu.TryLock() {
		slot.mu.Lock()
		turn.waited = time.Since(turn.asked)
	}
	ws.mu.Lock()
	ws.turns = append(ws.turns, turn)
	ws.mu.Unlock()
	if !slot.read {
		ws.load(ctx, id, slot)
	}
	if slot.read && slot.holds && !slot.counted {
		ws.documents.Add(1)
		if slot.walk != nil && slot.walk.fallback {
			ws.fallbackDocuments.Add(1)
		}
		slot.counted = true
	}
	if slot.read && slot.adrift {
		slot.adrift = ws.alignToNewest(ctx, id, slot.walk) != nil
	}
	return slot
}

func (ws *mixEditWalks) load(ctx context.Context, id string, slot *mixEditSlot) {
	vs, deletes, err := ws.read(ctx, id)
	if err != nil {
		return
	}
	slot.walk, slot.deletes, slot.holds = nil, deletes, len(vs) > 0
	if slot.holds {
		slot.walk = planEditWalk(vs)
	}
	slot.read = slot.walk == nil || ws.alignToNewest(ctx, id, slot.walk) == nil
}

type editTurn struct {
	asked  time.Time
	waited time.Duration
}

func (ws *mixEditWalks) waits(from, to time.Time) *editWaits {
	if ws == nil {
		return nil
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	out := &editWaits{}
	for _, turn := range ws.turns {
		if turn.asked.Before(from) || !turn.asked.Before(to) {
			continue
		}
		out.Saves++
		if turn.waited > 0 {
			out.Waited++
		}
		if turn.waited > time.Second {
			out.OverSecond++
		}
		out.WaitedS += turn.waited.Seconds()
		out.LongestS = max(out.LongestS, turn.waited.Seconds())
	}
	return out
}

func (ws *mixEditWalks) alignToNewest(ctx context.Context, id string, walk *mixEditWalk) error {
	var newest *string
	err := ws.pool.QueryRow(ctx, `select `+ws.form.TextOf("v")+`
		from public.artifact_versions v where v.artifact_id = $1::uuid
		order by v.number desc limit 1`, id).Scan(&newest)
	if err == nil && newest != nil {
		walk.align(*newest)
	}
	return err
}

func mixEditTag(id string) string {
	sum := md5.Sum([]byte(id))
	return hex.EncodeToString(sum[:6])
}

func (ws *mixEditWalks) read(ctx context.Context, id string) ([]mixEditVersion, int64, error) {
	if err := ws.connect(ctx); err != nil {
		return nil, 0, err
	}
	if err := ws.recordSources(ctx, []string{id}); err != nil {
		return nil, 0, err
	}
	vs, err := readEditVersions(ctx, ws.pool, ws.form, id, mixSourceVersions)
	if err != nil {
		return nil, 0, err
	}
	deletes, err := docs.DocumentDeletes(ctx, ws.pool, id)
	return vs, deletes, err
}

type editQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

const (
	mixNewestVersions = `public.artifact_versions v where true`
	mixSourceVersions = `public.artifact_versions v join public.loadtest_mix_edit_sources s on s.artifact_id = v.artifact_id where v.number <= s.source_number`
)

func readEditVersions(ctx context.Context, q editQuerier, form versions.Form, id, from string) ([]mixEditVersion, error) {
	rows, err := q.Query(ctx, `with newest as (
			select v.id, v.number, `+form.DocumentSizeOf("v")+` as size from `+from+` and v.artifact_id = $1::uuid and `+form.IsDocument("v")+`
			order by v.number desc limit $2
		), kept as (select id, row_number() over by_number as nth, sum(size) over by_number as held from newest window by_number as (order by number desc))
		select v.number, `+form.TextOf("v")+`, v.named, coalesce(v.summary, '')
		from kept join public.artifact_versions v on v.id = kept.id where kept.nth <= 2 or kept.held <= $3
		order by v.number desc`, id, mixEditDepth+1, mixEditWalkBytes)
	if err != nil {
		return nil, err
	}
	var out []mixEditVersion
	var v mixEditVersion
	var text *string
	_, err = pgx.ForEachRow(rows, []any{&v.number, &text, &v.named, &v.summary}, func() error {
		if text != nil {
			v.text = *text
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

func (ws *mixEditWalks) counts() mixEditCounts {
	if ws == nil {
		return mixEditCounts{}
	}
	ws.mu.Lock()
	by := maps.Clone(ws.noEditBy)
	ws.mu.Unlock()
	return mixEditCounts{Moved: ws.moved.Load(), NoEditBy: by, Walked: ws.walked.Load(), Guarded: ws.guarded.Load(), WalkedOps: ws.walkedOps.Load(), Fallback: ws.fallback.Load(),
		Refused: ws.refused.Load(), NotLanded: ws.notLanded.Load(), Unanswered: ws.unanswered.Load(), Unread: ws.unread.Load(),
		Unchanged: ws.unchanged.Load(), Documents: ws.documents.Load(), FallbackDocuments: ws.fallbackDocuments.Load()}
}

type mixEdit struct {
	walks    *mixEditWalks
	drawn    string
	id       string
	marker   string
	actor    map[string]any
	refused  bool
	guarded  bool
	question editQuestionState
}

// mixGuardedEdits is the share of edits that name the token of the document they were made for. A
// copy keeps no trace of it: in production's request lines, half of the landed edits run the
// statements that such a token adds.
const mixGuardedEdits = 0.5

type mixEditRequest struct {
	mixEditBody
	Actor        map[string]any          `json:"actor,omitempty"`
	DeleteCount  int64                   `json:"delete_count,omitempty"`
	Precondition *model.EditPrecondition `json:"precondition,omitempty"`
}

func newMixEdit(walks *mixEditWalks, id, marker string, actor map[string]any, refused bool) *mixEdit {
	return &mixEdit{walks: walks, id: id, marker: marker, actor: actor, refused: refused}
}

func (e *mixEdit) request(slot *mixEditSlot, body mixEditBody) mixEditRequest {
	if body.Summary == "" {
		body.Summary = e.marker
	} else {
		body.Summary = e.marker + "\n\n" + body.Summary
	}
	return mixEditRequest{mixEditBody: body, Actor: e.actor, DeleteCount: slot.deletes}
}

const (
	mixEditMoves      = 16
	mixEditUnread     = "its versions could not be read"
	mixEditUnchanged  = "its history holds no change"
	mixEditOpenAsk    = "each of its next changes removes an open ask"
	mixEditNoEditKept = 20
)

var errEditTreeUnread = errors.New("its stored tree could not be read")

func (ws *mixEditWalks) madeNoEdit(why string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if _, held := ws.noEditBy[why]; held || len(ws.noEditBy) < mixEditNoEditKept {
		ws.noEditBy[why]++
	}
}

func (ws *mixEditWalks) takesNoEdit(id, why string) {
	ws.madeNoEdit(why)
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.noEdit[id] = true
}

func (ws *mixEditWalks) editable(id string) bool {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return !ws.noEdit[id]
}

func (ws *mixEditWalks) another(id string) (string, bool) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	among := ws.prepared
	if ws.cells != nil {
		among = ws.cells[id]
	}
	for range among {
		other := among[ws.next%len(among)]
		ws.next++
		if other != id && !ws.noEdit[other] {
			return other, true
		}
	}
	return "", false
}

func (e *mixEdit) write(ctx context.Context, call func(body any) callResult) (res callResult, sent bool) {
	ws := e.walks
	if ws == nil {
		return callResult{}, false
	}
	e.drawn = e.id
	for range mixEditMoves {
		if ws.editable(e.id) {
			if res, sent = e.writeTo(ctx, call); sent || ctx.Err() != nil {
				break
			}
		}
		other, ok := ws.another(e.id)
		if !ok {
			break
		}
		e.id = other
	}
	if sent && e.id != e.drawn {
		ws.moved.Add(1)
	}
	return res, sent
}

func (e *mixEdit) writeTo(ctx context.Context, call func(body any) callResult) (callResult, bool) {
	ws := e.walks
	slot := ws.hold(ctx, e.id)
	defer slot.mu.Unlock()
	if !slot.read || slot.adrift {
		ws.unread.Add(1)
		ws.madeNoEdit(mixEditUnread)
		return callResult{}, false
	}
	if e.refused {
		with := e.marker
		ws.refused.Add(1)
		return call(e.request(slot, mixEditBody{Ops: []replayEditOp{{Op: "replace", Find: e.marker + " " + mixEditTag(e.marker), With: &with}}})), true
	}
	walk := slot.walk
	if walk == nil {
		ws.unchanged.Add(1)
		ws.takesNoEdit(e.id, mixEditUnchanged)
		return callResult{}, false
	}
	body, down := walk.next()
	for attempt := 0; ; attempt++ {
		if walk.fallback {
			ops, err := ws.fallbackOps(ctx, e.id, body.source, body.target)
			if err != nil {
				ws.unread.Add(1)
				if errors.Is(err, errEditTreeUnread) {
					ws.madeNoEdit(errEditTreeUnread.Error())
				} else {
					ws.takesNoEdit(e.id, err.Error())
				}
				return callResult{err: err}, false
			}
			body.Ops = ops
		}
		feasible, err := ws.feasible(ctx, e.id, body)
		if err != nil {
			ws.unread.Add(1)
			ws.madeNoEdit(mixEditUnread)
			return callResult{err: err}, false
		}
		if feasible {
			walk.back = down
			break
		}
		if attempt > 0 || (down && walk.depth == 0) || (!down && walk.depth == len(walk.steps)) {
			ws.unchanged.Add(1)
			ws.madeNoEdit(mixEditOpenAsk)
			return callResult{}, false
		}
		if down {
			body = walk.steps[walk.depth-1].redo
		} else {
			body = walk.steps[walk.depth].undo
		}
		down = !down
	}
	req := e.request(slot, body)
	if e.guarded && slot.token != "" {
		req.Precondition = &model.EditPrecondition{Document: slot.token}
		ws.guarded.Add(1)
	}
	e.question = ws.questionState(ctx, e.id)
	res := call(req)
	if res.mayHaveLanded() {
		slot.adrift, slot.token = true, ""
		ws.unanswered.Add(1)
		return res, true
	}
	landed := res.ok()
	slot.token = editedToken(res)
	if res.code == "PRECONDITION_FAILED" {
		ws.notLanded.Add(1)
		return res, true
	}
	switch {
	case !landed:
		ws.notLanded.Add(1)
	case walk.fallback:
		ws.fallback.Add(1)
	default:
		ws.walked.Add(1)
		ws.walkedOps.Add(int64(len(body.Ops)))
	}
	walk.answered(down, landed)
	return res, true
}

func (ws *mixEditWalks) feasible(ctx context.Context, id string, body mixEditBody) (bool, error) {
	rows, err := ws.pool.Query(ctx, `select block_id from public.asks
		where block_artifact_id = $1::uuid and state = 'open' and block_id is not null`, id)
	if err != nil {
		return false, err
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(open) == 0 {
		return err == nil, err
	}
	before, err := pmdoc.ParseRendering(body.source)
	if err != nil {
		return false, err
	}
	after, err := pmdoc.ParseRendering(body.target)
	if err != nil {
		return false, err
	}
	held := map[string]bool{}
	pmdoc.WalkAskBlocks(after, func(id string) { held[id] = true })
	dropped := map[string]bool{}
	for _, op := range body.Ops {
		if op.Op == "delete" && op.Block != "" {
			dropped[strings.TrimPrefix(op.Block, "block:")] = true
		}
	}
	if len(dropped) > 0 {
		loaded, err := ws.documentsStore.LoadDocument(ctx, id)
		if err != nil {
			return false, err
		}
		if loaded.Doc == nil {
			return false, errors.New("the edit's document has no stored tree")
		}
		live, err := pmdoc.ReadUnshared(loaded.Doc.GetXmlFragment("prosemirror"))
		if err != nil {
			return false, err
		}
		before = live.Node()
	}
	feasible := true
	pmdoc.Walk(before, func(node *pmdoc.Node) bool {
		if !feasible {
			return false
		}
		if dropped[node.ID()] {
			pmdoc.WalkAskBlocks(node, func(id string) {
				if slices.Contains(open, id) {
					feasible = false
				}
			})
		}
		if pmdoc.TypeWaitsOnPerson(node.Type) && slices.Contains(open, node.ID()) && !held[node.ID()] {
			feasible = false
		}
		return feasible
	})
	return feasible, nil
}

func editedToken(res callResult) string {
	var edited struct {
		Token string `json:"token"`
	}
	if !res.ok() || json.Unmarshal(res.body, &edited) != nil {
		return ""
	}
	return edited.Token
}

const mixEditSourcesDDL = `create table if not exists public.loadtest_mix_edit_sources (
	artifact_id uuid primary key,
	source_number integer not null check (source_number > 0)
)`

func (ws *mixEditWalks) prepare(ctx context.Context, ids []string) error {
	if err := ws.recordSources(ctx, ids); err != nil || ws.cells == nil {
		return err
	}
	var readers sync.WaitGroup
	next := make(chan string)
	for range runtime.GOMAXPROCS(0) {
		readers.Go(func() {
			for id := range next {
				slot := ws.slot(id)
				slot.mu.Lock()
				ws.load(ctx, id, slot)
				slot.mu.Unlock()
			}
		})
	}
	for _, id := range ids {
		next <- id
	}
	close(next)
	readers.Wait()
	return ctx.Err()
}

func (ws *mixEditWalks) recordSources(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if err := ws.connect(ctx); err != nil {
		return err
	}
	_, err := ws.pool.Exec(ctx, `insert into public.loadtest_mix_edit_sources (artifact_id, source_number)
		select v.artifact_id, max(v.number) from public.artifact_versions v
		where v.artifact_id = any($1::uuid[]) and `+ws.form.IsDocument("v")+`
		group by v.artifact_id on conflict (artifact_id) do nothing`, ids)
	if err != nil {
		return fmt.Errorf("record the edits' source history: %w", err)
	}
	return nil
}

func (ws *mixEditWalks) movesAmong(ids []string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.prepared = ids
}

func (ws *mixEditWalks) movesWithin(cells [][]string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.cells = map[string][]string{}
	for _, cell := range cells {
		for _, id := range cell {
			ws.cells[id] = cell
		}
	}
}

type mixEditBlock struct {
	id, markdown string
}

func editBlocks(tree *pmdoc.Node) ([]mixEditBlock, error) {
	text, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]pmdoc.BlockOffset, len(offsets))
	for _, offset := range offsets {
		byID[offset.ID] = offset
	}
	blocks := make([]mixEditBlock, 0, len(tree.Children))
	for _, child := range tree.Children {
		offset, ok := byID[child.ID()]
		if !ok {
			if strings.TrimSpace(text) == "" {
				continue
			}
			return nil, errors.New("a block of the document has no stored range")
		}
		blocks = append(blocks, mixEditBlock{id: child.ID(), markdown: strings.TrimRight(text[offset.From:offset.To], "\n")})
	}
	return blocks, nil
}

func (ws *mixEditWalks) fallbackOps(ctx context.Context, id, source, target string) ([]replayEditOp, error) {
	loaded, err := ws.documentsStore.LoadDocument(ctx, id)
	switch {
	case errors.Is(err, docs.ErrDocumentUnloadable):
		return nil, docs.ErrDocumentUnloadable
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errEditTreeUnread, err)
	}
	if loaded.Doc == nil {
		return nil, errors.New("the edit's document has no stored tree")
	}
	live, err := pmdoc.ReadUnshared(loaded.Doc.GetXmlFragment("prosemirror"))
	if err != nil {
		return nil, err
	}
	before, err := editBlocks(live.Node())
	if err != nil {
		return nil, err
	}
	tree, err := pmdoc.ParseRendering(target)
	if err != nil {
		return nil, err
	}
	after, err := editBlocks(tree)
	if err != nil {
		return nil, err
	}
	sourceTree, err := pmdoc.ParseRendering(source)
	if err != nil {
		return nil, err
	}
	recorded, err := editBlocks(sourceTree)
	if err != nil {
		return nil, err
	}
	if !slices.EqualFunc(before, recorded, func(live, original mixEditBlock) bool { return live.markdown == original.markdown }) {
		return nil, errors.New("the edit's stored blocks no longer hold its source version")
	}
	return blockOps(before, after)
}

func blockRuns(before, after []mixEditBlock) ([]diffRun, bool) {
	was := make([]string, len(before))
	for i, block := range before {
		was[i] = block.markdown
	}
	now := make([]string, len(after))
	for i, block := range after {
		now[i] = block.markdown
	}
	encoded := chunkLines(was)
	diff, _ := dispatchtext.UnifiedDiffCut(encoded, chunkLines(now), math.MaxInt)
	return diffRuns(strings.Split(encoded, "\n"), diff)
}

func blockOps(before, after []mixEditBlock) ([]replayEditOp, error) {
	runs, ok := blockRuns(before, after)
	if !ok {
		return nil, errors.New("the edit's source transition changes no stored block")
	}
	var ops []replayEditOp
	for _, run := range runs {
		for i := range run.removed {
			block := before[run.at+i]
			if block.id == "" {
				return nil, errors.New("the edit's changed block has no stored identity")
			}
			ops = append(ops, replayEditOp{Op: "delete", Block: block.id})
		}
	}
	for _, run := range slices.Backward(runs) {
		if len(run.added) == 0 {
			continue
		}
		op := replayEditOp{Op: "insert", Markdown: strings.Join(chunkTexts(run.added), "\n\n")}
		switch {
		case run.at+len(run.removed) < len(before):
			op.Before = "block:" + before[run.at+len(run.removed)].id
		case run.at > 0:
			op.After = "block:" + before[run.at-1].id
		default:
			op.After = "end"
		}
		ops = append(ops, op)
	}
	return ops, nil
}
