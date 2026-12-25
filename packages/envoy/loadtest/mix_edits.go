package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	mixEditDepth    = 8
	mixEditDiffMax  = 1 << 20
	mixEditPadLeast = 32
	mixEditPadMost  = 64 << 10
)

type mixEditBody struct {
	Ops     []replayEditOp `json:"ops"`
	Summary string         `json:"summary,omitempty"`
}

type mixEditStep struct {
	undo, redo mixEditBody
}

type mixEditWalk struct {
	setup    *mixEditBody
	steps    []mixEditStep
	spare    *mixEditWalk
	fallback bool
	padded   bool
	depth    int
	back     bool
}

func (w *mixEditWalk) next() (body mixEditBody, down bool) {
	if w.setup != nil {
		return *w.setup, true
	}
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
	case !landed && w.spare != nil && (w.setup != nil || down && w.depth == 0 || !down && w.depth == len(w.steps)):
		*w = *w.spare
	case w.setup != nil && landed:
		w.setup = nil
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

func planEditWalk(newestFirst []mixEditVersion, pad string) *mixEditWalk {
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
			undo: mixEditBody{Ops: undo, Summary: older.summaryOf()},
			redo: mixEditBody{Ops: redo, Summary: newer.summaryOf()},
		})
	}
	spare := fallbackEditWalk(vs, pad)
	if len(w.steps) == 0 {
		return spare
	}
	w.spare = spare
	return w
}

func fallbackEditWalk(vs []mixEditVersion, pad string) *mixEditWalk {
	padded := &mixEditWalk{steps: editPadSteps(vs, pad), fallback: true, padded: true}
	if len(vs) < 2 {
		return padded
	}
	w := copyEditWalk(vs[1], vs[0], fmt.Sprintf("%sv%d", pad, vs[0].number))
	if w == nil {
		return padded
	}
	w.spare = padded
	return w
}

func copyEditWalk(older, newer mixEditVersion, id string) *mixEditWalk {
	removed, added := changedChunks(older.text, newer.text)
	was, now := copyBlock(removed, id), copyBlock(added, id)
	if was == "" && now == "" {
		return nil
	}
	turn := func(from, to, summary string) mixEditBody {
		var ops []replayEditOp
		if from != "" {
			ops = append(ops, replayEditOp{Op: "delete", Block: id})
		}
		if to != "" {
			ops = append(ops, replayEditOp{Op: "insert", After: "end", Markdown: to})
		}
		return mixEditBody{Ops: ops, Summary: summary}
	}
	w := &mixEditWalk{fallback: true}
	if was == "" {
		w.steps = []mixEditStep{{undo: turn("", now, newer.summaryOf()), redo: turn(now, "", older.summaryOf())}}
		return w
	}
	if now != "" {
		setup := turn("", now, "")
		w.setup = &setup
	}
	w.steps = []mixEditStep{{undo: turn(now, was, older.summaryOf()), redo: turn(was, now, newer.summaryOf())}}
	return w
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

var (
	typedBlockIDShort  = regexp.MustCompile(`(?m)^([ \t]*:{3,}[A-Za-z][\w-]*\{#)([^\s}]+)`)
	typedBlockIDQuoted = regexp.MustCompile(`(?m)^([ \t]*:{3,}[A-Za-z][\w-]*\{[^}\n]*\bid=")([^"]*)`)
)

func copyBlock(chunks []string, id string) string {
	if len(chunks) == 0 {
		return ""
	}
	body := strings.Join(chunks, "\n\n")
	body = typedBlockIDShort.ReplaceAllString(body, "${1}${2}-"+id)
	body = typedBlockIDQuoted.ReplaceAllString(body, "${1}${2}-"+id)
	fence := 3
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if n := len(trimmed) - len(strings.TrimLeft(trimmed, ":")); n >= fence {
			fence = n + 1
		}
	}
	colons := strings.Repeat(":", fence)
	return colons + "callout{#" + id + "}\n" + body + "\n" + colons
}

func editPadSteps(vs []mixEditVersion, pad string) []mixEditStep {
	size := mixEditPadLeast
	if len(vs) > 1 {
		size = max(size, abs(len(vs[0].text)-len(vs[1].text)))
	}
	paragraph := padParagraph(pad, min(size, mixEditPadMost))
	return []mixEditStep{{
		undo: mixEditBody{Ops: []replayEditOp{{Op: "insert", After: "end", Markdown: paragraph}}},
		redo: mixEditBody{Ops: []replayEditOp{{Op: "delete", Find: paragraph}}},
	}}
}

func padParagraph(pad string, size int) string {
	var b strings.Builder
	b.WriteString(pad)
	for i := 0; b.Len() < size; i++ {
		b.WriteString(" replayed")
		if i%7 == 6 {
			b.WriteString(" edit")
		}
	}
	return b.String()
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
	WalkedOps         int64 `json:"walked_ops"`
	Fallback          int64 `json:"fallback"`
	Padded            int64 `json:"padded"`
	Refused           int64 `json:"refused"`
	NotLanded         int64 `json:"not_landed"`
	Unread            int64 `json:"unread"`
	Documents         int64 `json:"documents"`
	FallbackDocuments int64 `json:"fallback_documents"`
}

type mixEditSlot struct {
	mu   sync.Mutex
	read bool
	walk *mixEditWalk
}

type mixEditWalks struct {
	pgURL string
	open  sync.Mutex
	pool  *pgxpool.Pool
	form  versions.Form

	mu    sync.Mutex
	slots map[string]*mixEditSlot

	walked, walkedOps, fallback, padded, refused, notLanded, unread, documents, fallbackDocuments atomic.Int64
}

func newMixEditWalks(pgURL string) *mixEditWalks {
	return &mixEditWalks{pgURL: pgURL, slots: map[string]*mixEditSlot{}}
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
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(context.WithoutCancel(ctx), cfg)
	if err != nil {
		return fmt.Errorf("the edits' versions: %w", err)
	}
	form, err := versions.ReadForm(ctx, pool)
	if err != nil {
		pool.Close()
		return fmt.Errorf("the edits' versions: %w", err)
	}
	ws.pool, ws.form = pool, form
	return nil
}

func (ws *mixEditWalks) close() {
	if ws == nil {
		return
	}
	ws.open.Lock()
	defer ws.open.Unlock()
	if ws.pool != nil {
		ws.pool.Close()
	}
}

func (ws *mixEditWalks) hold(ctx context.Context, id string) *mixEditSlot {
	ws.mu.Lock()
	slot := ws.slots[id]
	if slot == nil {
		slot = &mixEditSlot{}
		ws.slots[id] = slot
	}
	ws.mu.Unlock()
	slot.mu.Lock()
	if !slot.read {
		vs, err := ws.versionsOf(ctx, id)
		slot.read = err == nil
		if slot.read && len(vs) > 0 {
			slot.walk = planEditWalk(vs, "lt"+mixEditPadTag(id))
			ws.documents.Add(1)
			if slot.walk.fallback {
				ws.fallbackDocuments.Add(1)
			}
		}
	}
	return slot
}

func mixEditPadTag(id string) string {
	sum := md5.Sum([]byte(id))
	return hex.EncodeToString(sum[:6])
}

func (ws *mixEditWalks) versionsOf(ctx context.Context, id string) ([]mixEditVersion, error) {
	if err := ws.connect(ctx); err != nil {
		return nil, err
	}
	return readEditVersions(ctx, ws.pool, ws.form, id)
}

type editQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readEditVersions(ctx context.Context, q editQuerier, form versions.Form, id string) ([]mixEditVersion, error) {
	rows, err := q.Query(ctx, `select v.number, `+form.TextOf("v")+`, v.named, coalesce(v.summary, '')
		from public.artifact_versions v where v.artifact_id = $1::uuid and `+form.IsDocument("v")+`
		order by v.number desc limit $2`, id, mixEditDepth+1)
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
	return mixEditCounts{Walked: ws.walked.Load(), WalkedOps: ws.walkedOps.Load(), Fallback: ws.fallback.Load(), Padded: ws.padded.Load(),
		Refused: ws.refused.Load(), NotLanded: ws.notLanded.Load(), Unread: ws.unread.Load(), Documents: ws.documents.Load(),
		FallbackDocuments: ws.fallbackDocuments.Load()}
}

type mixEdit struct {
	walks   *mixEditWalks
	id      string
	actor   map[string]any
	refused bool
	body    mixEditBody

	slot *mixEditSlot
	down bool
}

func newMixEdit(walks *mixEditWalks, id, marker string, actor map[string]any, refused bool) *mixEdit {
	e := &mixEdit{walks: walks, id: id, actor: actor, refused: refused}
	if refused {
		with := marker
		e.body = mixEditBody{Ops: []replayEditOp{{Op: "replace", Find: marker + " " + mixEditPadTag(marker), With: &with}}}
	} else {
		e.body = mixEditBody{Ops: []replayEditOp{{Op: "insert", After: "end", Markdown: padParagraph(marker, mixEditPadLeast)}}}
	}
	return e
}

func (e *mixEdit) MarshalJSON() ([]byte, error) {
	body := map[string]any{"ops": e.body.Ops}
	if e.body.Summary != "" {
		body["summary"] = e.body.Summary
	}
	if e.actor != nil {
		body["actor"] = e.actor
	}
	return json.Marshal(body)
}

func (e *mixEdit) hold(ctx context.Context) {
	if e.walks == nil || e.refused {
		return
	}
	e.slot = e.walks.hold(ctx, e.id)
	if e.slot.walk == nil {
		return
	}
	e.body, e.down = e.slot.walk.next()
}

func (e *mixEdit) answered(res callResult) {
	landed := res.err == nil && res.status/100 == 2
	ws := e.walks
	switch {
	case ws == nil:
		return
	case e.refused:
		ws.refused.Add(1)
		return
	}
	defer e.slot.mu.Unlock()
	switch walk := e.slot.walk; {
	case walk == nil:
		ws.unread.Add(1)
	case !landed:
		ws.notLanded.Add(1)
		walk.answered(e.down, false)
	case walk.padded:
		ws.padded.Add(1)
		walk.answered(e.down, true)
	case walk.fallback:
		ws.fallback.Add(1)
		walk.answered(e.down, true)
	default:
		ws.walked.Add(1)
		ws.walkedOps.Add(int64(len(e.body.Ops)))
		walk.answered(e.down, true)
	}
}
