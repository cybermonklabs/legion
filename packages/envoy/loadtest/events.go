package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const (
	kindComment  = "comment"
	kindAnchored = "anchored"
	kindReply    = "reply"
	kindEdit     = "edit"
	kindUpload   = "upload"
)

const (
	kindVerdict     = "verdict"
	kindRequirement = "requirement"
	kindStatus      = "status"
)

var eventKinds = []string{kindComment, kindAnchored, kindReply, kindEdit, kindUpload,
	kindVerdict, kindRequirement, kindStatus}

var primaryEventType = map[string]string{
	kindComment:     evCommentCreated,
	kindAnchored:    evCommentCreated,
	kindReply:       evCommentCreated,
	kindEdit:        evArtifactVersion,
	kindUpload:      evArtifactVersion,
	kindVerdict:     evArtifactVersion,
	kindRequirement: evCommentCreated,
	kindStatus:      evCommentCreated,
}

const (
	loopRequirementMeanBytes = 1_205
	loopStatusMeanBytes      = 124
	loopReopenShare          = 0.012
)

const replyAnchoredShare = 0.77

var eventMixPresets = map[string]string{
	defaultEventMix:     "comment=3,anchored=33,reply=35,edit=22,upload=7",
	"report-2026-10-27": "comment=50,anchored=30,edit=20",
	loopEventMix:        "verdict=106,requirement=48,status=50",
}

const (
	defaultEventMix = "production-2026-10-26"
	loopEventMix    = "spec-loop-2026-11-03"
)

func eventMixPresetNames() string {
	return strings.Join(slices.Sorted(maps.Keys(eventMixPresets)), ", ")
}

type eventMix struct {
	Name    string             `json:"name"`
	Weights map[string]float64 `json:"weights"`
	total   float64
}

type eventMixError struct {
	Kind   string
	Reason string
}

func (e *eventMixError) Error() string {
	return fmt.Sprintf("event mix: %q %s", e.Kind, e.Reason)
}

func parseEventMix(s string) (eventMix, error) {
	name := s
	if preset, ok := eventMixPresets[s]; ok {
		s = preset
	}
	m := eventMix{Name: name, Weights: map[string]float64{}}
	if strings.TrimSpace(s) == "" {
		return m, fmt.Errorf("event mix is empty: name a preset (%s) or give kind=weight,...", eventMixPresetNames())
	}
	for item := range strings.SplitSeq(s, ",") {
		item = strings.TrimSpace(item)
		kind, value, ok := strings.Cut(item, "=")
		if !ok {
			return m, &eventMixError{Kind: item, Reason: "is neither a preset nor kind=weight"}
		}
		kind = strings.TrimSpace(kind)
		if !slices.Contains(eventKinds, kind) {
			return m, &eventMixError{Kind: kind, Reason: "is not a kind; kinds are " + strings.Join(eventKinds, ", ")}
		}
		if _, dup := m.Weights[kind]; dup {
			return m, &eventMixError{Kind: kind, Reason: "is given twice"}
		}
		w, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil || !finite(w) {
			return m, &eventMixError{Kind: kind, Reason: fmt.Sprintf("has weight %q, which is not a number", value)}
		}
		if w < 0 {
			return m, &eventMixError{Kind: kind, Reason: fmt.Sprintf("has negative weight %g", w)}
		}
		m.Weights[kind] = w
		m.total += w
	}
	if m.total == 0 {
		return m, fmt.Errorf("event mix %q: every weight is zero", name)
	}
	return m, nil
}

type mixSeed interface {
	refuseKind(kind string) string
}

func checkSeedMix(s mixSeed, mix eventMix, path string) error {
	for _, kind := range eventKinds {
		if mix.Weights[kind] <= 0 {
			continue
		}
		if why := s.refuseKind(kind); why != "" {
			return fmt.Errorf("seed %s: %s", path, why)
		}
	}
	return nil
}

func (sf seedFile) refuseKind(kind string) string {
	switch kind {
	case kindVerdict:
		return "seed.json holds no review page to write a verdict on: the loop's kinds need the loop's own seed (-loop-seed)"
	case kindRequirement:
		return "seed.json holds no spare quote row to anchor a requirement thread on: the loop's kinds need the loop's own seed (-loop-seed)"
	case kindStatus:
		return "seed.json holds no resolved thread for a status change: the loop's kinds need the loop's own seed (-loop-seed)"
	case kindReply:
		for _, is := range sf.Issues {
			if len(is.AnchoredCommentIDs)+len(is.PlainCommentIDs) == 0 {
				return fmt.Sprintf("issue %s has no root comment ids for replies; reseed with this loadgen", is.Key)
			}
		}
	case kindAnchored:
		for _, is := range sf.Issues {
			if len(is.Quotes) == 0 {
				return fmt.Sprintf("issue %s has no quotes for anchored comments", is.Key)
			}
		}
	}
	return ""
}

func (m eventMix) pick(x float64) string {
	x *= m.total
	last := ""
	for _, k := range eventKinds {
		w := m.Weights[k]
		if w <= 0 {
			continue
		}
		last = k
		if x < w {
			return k
		}
		x -= w
	}
	return last
}

type eventPlan struct {
	marker   int64
	kind     string
	issue    int
	session  int
	human    bool
	quote    string
	replyTo  string
	mentions []int
	page     int
	body     int
	reopen   bool
}

func planEvent(r *rand.Rand, pop *population, cfg runConfig, marker int64) eventPlan {
	sIdx := r.IntN(len(pop.sessions))
	s := pop.sessions[sIdx]
	p := eventPlan{marker: marker, session: sIdx, issue: s.watched[r.IntN(len(s.watched))]}
	p.human = r.Float64() < cfg.human
	p.kind = pop.mix.pick(r.Float64())
	if commentWrite(p.kind) {
		p.mentions = planMentions(marker, sIdx, len(pop.sessions), cfg.mentionFrac, cfg.mentions)
	}
	if pop.loop != nil {
		return planLoopEvent(r, pop.loop, p)
	}
	is := pop.sf.Issues[p.issue]
	switch p.kind {
	case kindAnchored:
		p.quote = is.Quotes[r.IntN(len(is.Quotes))]
	case kindReply:
		anchoredRoot := r.Float64() < replyAnchoredShare
		roots := is.PlainCommentIDs
		if (anchoredRoot && len(is.AnchoredCommentIDs) > 0) || len(roots) == 0 {
			roots = is.AnchoredCommentIDs
		}
		p.replyTo = roots[r.IntN(len(roots))]
	}
	return p
}

func planLoopEvent(r *rand.Rand, ls *loopSeed, p eventPlan) eventPlan {
	switch p.kind {
	case kindVerdict:
		p.issue = ls.pick(loopNeedReviewPage, r.Float64())
		p.page = r.IntN(len(ls.Proposals[p.issue].ReviewPages))
	case kindRequirement:
		p.issue = ls.pick(loopNeedLastPart, r.Float64())
		p.body = loopDrawBytes(r, loopRequirementMeanBytes)
	case kindStatus:
		p.reopen = r.Float64() < loopReopenShare
		need := loopNeedOpenThread
		if p.reopen {
			need = loopNeedResolvedThread
		}
		p.issue = ls.pick(need, r.Float64())
		roots := ls.Proposals[p.issue].OpenThreads
		if p.reopen {
			roots = ls.Proposals[p.issue].ResolvedThreads
		}
		p.replyTo = roots[r.IntN(len(roots))]
		p.body = loopDrawBytes(r, loopStatusMeanBytes)
	default:
		p.issue = ls.pick(loopNeedAny, r.Float64())
	}
	return p
}

func loopDrawBytes(r *rand.Rand, mean float64) int {
	median := mean / math.Exp(loopBodySigma*loopBodySigma/2)
	return min(max(int(math.Round(median*math.Exp(loopBodySigma*r.NormFloat64()))), 1), loopBodyCap)
}

func revisionToken(n int) string { return fmt.Sprintf("Revision token r%d", n) }

func currentRevision(text string) (int, bool) {
	return firstNumberAfter(text, "Revision token r")
}

func firstNumberAfter(text, prefix string) (int, bool) {
	i := strings.Index(text, prefix)
	if i < 0 {
		return 0, false
	}
	j := i + len(prefix)
	k := j
	for k < len(text) && text[k] >= '0' && text[k] <= '9' {
		k++
	}
	n, err := strconv.Atoi(text[j:k])
	return n, err == nil
}

type writer struct {
	a      *api
	sf     seedFile
	loop   *loopSeed
	nonce  int64
	locks  []sync.Mutex
	revs   []int
	lg     *log.Logger
	quotes []loopQuotes
	pages  [][]loopPage

	mu          sync.Mutex
	reqs        map[string]*loopRequests
	lat         map[string][]float64
	reopens     int
	capExceeded int
	newParts    int
	pageResyncs int
	pageReads   int
}

type loopQuotes struct {
	doc   string
	rows  []string
	parts int
	full  bool
}

type loopPage struct {
	mu    sync.Mutex
	gen   int
	known bool
}

const (
	loopClassVerdict         = "verdict"
	loopClassRequirement     = "requirement"
	loopClassRequirementPart = "requirement-part"
	loopClassStatusReply     = "status-reply"
	loopClassStatusResolve   = "status-resolve"
)

var loopClasses = []string{loopClassVerdict, loopClassRequirement, loopClassRequirementPart,
	loopClassStatusReply, loopClassStatusResolve}

type loopRequests struct {
	Class     string         `json:"class"`
	Requests  int            `json:"requests"`
	Failures  int            `json:"failures"`
	Codes     map[string]int `json:"codes,omitempty"`
	LatencyMs stat           `json:"latency_ms"`
}

type loopRun struct {
	Requests    []loopRequests `json:"requests"`
	Reopens     int            `json:"reopens"`
	CapExceeded int            `json:"cap_exceeded"`
	NewParts    int            `json:"new_parts"`
	PageResyncs int            `json:"page_resyncs"`
	PageReads   int            `json:"page_reads"`
}

func newWriter(a *api, sf seedFile, loop *loopSeed, nonce int64, lg *log.Logger) *writer {
	w := &writer{a: a, sf: sf, loop: loop, nonce: nonce, locks: make([]sync.Mutex, len(sf.Issues)),
		revs: make([]int, len(sf.Issues)), lg: lg,
		reqs: map[string]*loopRequests{}, lat: map[string][]float64{}}
	if loop == nil {
		return w
	}
	w.quotes = make([]loopQuotes, len(loop.Proposals))
	w.pages = make([][]loopPage, len(loop.Proposals))
	for i := range loop.Proposals {
		pr := &loop.Proposals[i]
		if pr.serves(loopNeedLastPart) {
			w.quotes[i] = loopQuotes{doc: pr.Parts[pr.LastPart].ArtifactID, rows: pr.SpareQuotes}
		}
		w.pages[i] = make([]loopPage, len(pr.ReviewPages))
	}
	return w
}

func (w *writer) record(class string, res callResult) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.reqs[class]
	if c == nil {
		c = &loopRequests{Class: class}
		w.reqs[class] = c
	}
	c.Requests++
	w.lat[class] = append(w.lat[class], float64(res.end-res.arrival())/1e6)
	if res.ok() {
		return
	}
	c.Failures++
	if c.Codes == nil {
		c.Codes = map[string]int{}
	}
	code := strconv.Itoa(res.status) + " " + res.errorCode()
	if res.err != nil {
		code = errClass(res.err)
	}
	c.Codes[strings.TrimSpace(code)]++
}

func (w *writer) loopRecord() *loopRun {
	if w.loop == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := &loopRun{Requests: []loopRequests{}, Reopens: w.reopens,
		CapExceeded: w.capExceeded, NewParts: w.newParts, PageResyncs: w.pageResyncs,
		PageReads: w.pageReads}
	for _, class := range loopClasses {
		c := w.reqs[class]
		if c == nil {
			continue
		}
		row := *c
		row.Codes = maps.Clone(c.Codes)
		row.LatencyMs = mkStat(w.lat[class])
		out.Requests = append(out.Requests, row)
	}
	return out
}

func (w *writer) do(ctx context.Context, p eventPlan) writeRec {
	is := w.sf.Issues[p.issue]
	rec := writeRec{Marker: p.marker, Kind: p.kind, Issue: is.Key, Mentions: len(p.mentions)}
	id := who{}
	if p.human {
		id.person = fmt.Sprintf("person-%d", p.session%7)
	}
	tag := markerTag(w.nonce, p.marker)
	r := rand.New(rand.NewPCG(uint64(p.marker), 7))
	var path string
	var body map[string]any
	switch p.kind {
	case kindComment:
		path, body = "/api/v1/issues/"+is.Key+"/comments", map[string]any{"body": tag + " " + sentence(r, 30)}
	case kindAnchored:
		path = "/api/v1/issues/" + is.Key + "/comments"
		body = map[string]any{"body": tag + " line comment: " + sentence(r, 20), "anchor": map[string]any{"artifact": "spec", "quote": p.quote}}
	case kindReply:
		path, body = "/api/v1/issues/"+is.Key+"/comments", map[string]any{"body": tag + " reply: " + sentence(r, 20), "reply_to": p.replyTo}
	case kindEdit:
		w.locks[p.issue].Lock()
		defer w.locks[p.issue].Unlock()
		old := w.revs[p.issue]
		path = "/api/v2/artifacts/" + is.ArtifactID + "/edits"
		body = map[string]any{
			"ops":     []map[string]any{{"op": "replace", "find": revisionToken(old), "with": revisionToken(old + 1)}},
			"summary": fmt.Sprintf("%s revision %d", tag, old+1),
		}
	case kindUpload:
		w.locks[p.issue].Lock()
		defer w.locks[p.issue].Unlock()
		text, markdown, token := w.specText(ctx, p.issue, id)
		old, found := currentRevision(markdown)
		switch {
		case text.err == nil && (text.status == http.StatusTooManyRequests || text.status == http.StatusServiceUnavailable):
			rec.Sent, rec.Arrival, rec.Response, rec.Status, rec.ConnWait = text.start, text.arrival(), text.end, text.status, text.connWait
			rec.Code, rec.Conn = text.code, text.conn
			w.lg.Printf("write %s %s: read %s before upload: %d %s", p.kind, is.Key, specName, text.status, trunc(text.body))
			return rec
		case !found || token == "":
			rec.Sent, rec.Arrival, rec.Response, rec.Status = text.start, text.start, text.end, text.status
			rec.TransportErr = fmt.Sprintf("read %s before upload: status %d, revision token found %t, document token found %t, %v", specName, text.status, found, token != "", text.err)
			rec.ConnFailure, rec.Conn = text.connFailure, text.conn
			w.lg.Printf("write %s %s: %s on %s", p.kind, is.Key, rec.TransportErr, text.conn)
			return rec
		}
		content := strings.Replace(markdown, revisionToken(old), revisionToken(old+1), 1)
		path = "/api/v2/issues/" + is.Key + "/artifacts"
		body = map[string]any{
			"name": specName, "content": content, "summary": fmt.Sprintf("%s upload revision %d", tag, old+1),
			"precondition": map[string]any{"document": token},
		}
		w.revs[p.issue] = old
	case kindVerdict:
		pg := &w.pages[p.issue][p.page]
		pg.mu.Lock()
		defer pg.mu.Unlock()
		pr := &w.loop.Proposals[p.issue]
		page := pr.ReviewPages[p.page]
		if !pg.known {
			w.readPageGeneration(ctx, pg, p)
		}
		path = "/api/v2/artifacts/" + page.ArtifactID + "/edits"
		body = map[string]any{
			"ops": []map[string]any{{"op": "replace",
				"find": loopPageBody(pr.Index, page.Index, pg.gen, page.Bytes),
				"with": loopPageBody(pr.Index, page.Index, pg.gen+1, page.Bytes)}},
			"summary": tag + " verdict",
		}
	case kindRequirement:
		w.locks[p.issue].Lock()
		defer w.locks[p.issue].Unlock()
		doc, quote, opened, ok := w.requirementTarget(ctx, p, id, tag)
		if !ok {
			rec.Sent, rec.Arrival, rec.Response, rec.Status = opened.start, opened.arrival(), opened.end, opened.status
			rec.TransportErr = fmt.Sprintf("open a part document for a requirement thread: status %d, %v", opened.status, opened.err)
			w.lg.Printf("write %s %s: %s", p.kind, is.Key, rec.TransportErr)
			return rec
		}
		path = "/api/v1/issues/" + is.Key + "/comments"
		body = map[string]any{
			"body":   loopWriteText(tag+" requirement: ", p.body),
			"anchor": map[string]any{"artifact": doc, "quote": quote},
		}
	case kindStatus:
		path = "/api/v1/issues/" + is.Key + "/comments"
		body = map[string]any{"body": loopWriteText(tag+" status: ", p.body), "reply_to": p.replyTo}
	}
	if !p.human {
		body["actor"] = sessionActor(sessionID(p.session))
	}
	if len(p.mentions) > 0 {
		body["mentions"] = mentionTargets(p.mentions)
	}
	res := w.a.call(ctx, "POST", path, id, body)
	rec.Sent, rec.Arrival, rec.Response, rec.Status, rec.ConnWait = res.start, res.arrival(), res.end, res.status, res.connWait
	rec.Code, rec.ConnFailure, rec.Conn = res.code, res.connFailure, res.conn
	if res.err != nil {
		rec.TransportErr = res.err.Error()
	}
	if p.kind == kindEdit || p.kind == kindUpload {
		if res.ok() {
			w.revs[p.issue]++
		} else {
			w.resync(ctx, p.issue)
		}
	}
	switch p.kind {
	case kindVerdict:
		w.record(loopClassVerdict, res)
		pg := &w.pages[p.issue][p.page]
		switch {
		case res.ok():
			pg.gen, pg.known = pg.gen+1, true
		case res.status != http.StatusTooManyRequests:
			w.resyncPage(ctx, pg, p)
		}
	case kindRequirement:
		w.record(loopClassRequirement, res)
		if res.status == http.StatusRequestEntityTooLarge {
			w.quotes[p.issue].full = true
			w.mu.Lock()
			w.capExceeded++
			w.mu.Unlock()
		}
	case kindStatus:
		w.record(loopClassStatusReply, res)
		if p.reopen {
			w.mu.Lock()
			w.reopens++
			w.mu.Unlock()
		} else if res.ok() {
			w.resolveThread(ctx, p, id)
		}
	}
	if !res.ok() {
		w.lg.Printf("write %s %s: %d %s %v on %s", p.kind, is.Key, res.status, trunc(res.body), res.err, res.conn)
	}
	return rec
}

func loopWriteText(head string, n int) string {
	return loopFillText(head, max(n, len(head)))
}

func (w *writer) requirementTarget(ctx context.Context, p eventPlan, id who, tag string) (doc, quote string, opened callResult, ok bool) {
	q := &w.quotes[p.issue]
	if q.doc == "" || q.full || len(q.rows) == 0 {
		if opened, ok = w.openPart(ctx, p, id, tag, q); !ok {
			return "", "", opened, false
		}
	}
	quote, q.rows = q.rows[0], q.rows[1:]
	return q.doc, quote, opened, true
}

func (w *writer) openPart(ctx context.Context, p eventPlan, id who, tag string, q *loopQuotes) (callResult, bool) {
	pr := &w.loop.Proposals[p.issue]
	rows := make([]string, loopSpareQuotes)
	var b strings.Builder
	fmt.Fprintf(&b, "# %s, run part %03d\n\n", pr.Name, q.parts+1)
	for i := range rows {
		rows[i] = loopRunSpareRow(w.nonce, pr.Index, q.parts, i)
		b.WriteString(rows[i])
		b.WriteString("\n\n")
	}
	body := map[string]any{
		"name":    loopRunPartName(w.nonce, q.parts),
		"content": b.String(),
		"summary": fmt.Sprintf("%s part document %d of the run", tag, q.parts+1),
	}
	if !p.human {
		body["actor"] = sessionActor(sessionID(p.session))
	}
	res := w.a.call(ctx, "POST", "/api/v2/issues/"+w.sf.Issues[p.issue].Key+"/artifacts", id, body)
	w.record(loopClassRequirementPart, res)
	if !res.ok() {
		w.lg.Printf("write %s %s: open a part document: %d %s %v", p.kind, w.sf.Issues[p.issue].Key, res.status, trunc(res.body), res.err)
		return res, false
	}
	q.doc, q.rows, q.full = idOf(res.body), rows, false
	q.parts++
	w.mu.Lock()
	w.newParts++
	w.mu.Unlock()
	return res, true
}

func loopRunPartName(nonce int64, part int) string {
	return fmt.Sprintf("part-run-%s-%03d.md", formatNonce(nonce), part+1)
}

func loopRunSpareRow(nonce int64, proposal, part, row int) string {
	return fmt.Sprintf("REQ-%04d-run-%s-%03d-%02d is a free line for a requirement written during the run.",
		proposal, formatNonce(nonce), part, row)
}

func (w *writer) resolveThread(ctx context.Context, p eventPlan, id who) {
	body := map[string]any{}
	if !p.human {
		body["actor"] = sessionActor(sessionID(p.session))
	}
	res := w.a.call(ctx, "POST", "/api/v1/comments/"+p.replyTo+"/resolve", id, body)
	w.record(loopClassStatusResolve, res)
	if !res.ok() {
		w.lg.Printf("write %s resolve %s: %d %s %v", p.kind, w.sf.Issues[p.issue].Key, res.status, trunc(res.body), res.err)
	}
}

func (w *writer) specText(ctx context.Context, issue int, id who) (callResult, string, string) {
	return w.artifactText(ctx, w.sf.Issues[issue].ArtifactID, id)
}

func (w *writer) artifactText(ctx context.Context, artifact string, id who) (callResult, string, string) {
	res := w.a.call(ctx, "GET", "/api/v2/artifacts/"+artifact+"?include=text", id, nil)
	var doc struct {
		Markdown string `json:"markdown"`
		Token    string `json:"token"`
	}
	if res.ok() {
		_ = json.Unmarshal(res.body, &doc)
	}
	return res, doc.Markdown, doc.Token
}

func (w *writer) resync(ctx context.Context, issue int) {
	_, markdown, _ := w.specText(ctx, issue, who{})
	if n, ok := currentRevision(markdown); ok {
		w.revs[issue] = n
	}
}

func (w *writer) resyncPage(ctx context.Context, pg *loopPage, p eventPlan) {
	w.mu.Lock()
	w.pageResyncs++
	w.mu.Unlock()
	w.readPage(ctx, pg, p)
}

func (w *writer) readPageGeneration(ctx context.Context, pg *loopPage, p eventPlan) {
	w.mu.Lock()
	w.pageReads++
	w.mu.Unlock()
	w.readPage(ctx, pg, p)
}

func (w *writer) readPage(ctx context.Context, pg *loopPage, p eventPlan) {
	page := w.loop.Proposals[p.issue].ReviewPages[p.page]
	res, markdown, _ := w.artifactText(ctx, page.ArtifactID, who{})
	n, ok := loopPageGeneration(markdown)
	if !ok {
		w.lg.Printf("write %s %s: read review page %s for its generation: %d %s %v",
			p.kind, w.sf.Issues[p.issue].Key, page.ArtifactID, res.status, trunc(res.body), res.err)
		return
	}
	pg.gen, pg.known = n, true
}
