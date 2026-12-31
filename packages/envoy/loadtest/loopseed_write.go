package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

const loopIDsDDL = `create table if not exists public.loadtest_loop_ids (
  plan text not null, kind text not null, path text not null, local_id text not null,
  primary key (plan, path));
create index if not exists loadtest_loop_ids_kind on public.loadtest_loop_ids (plan, kind)`

const (
	loopKindProject = "project"
	loopKindIssue   = "issue"
	loopKindPart    = "part"
	loopKindThread  = "thread"
	loopKindReply   = "reply"
	loopKindResolve = "resolve"
	loopKindPage    = "page"
	loopKindIndex   = "index"
)

var loopKinds = []string{loopKindProject, loopKindIssue, loopKindPart, loopKindThread,
	loopKindReply, loopKindResolve, loopKindPage, loopKindIndex}

const loopSeedActor = "ses-loop-seed"

var loopSeedActorBody = sessionActor(loopSeedActor)

func loopIssuePath(proposal int) string { return fmt.Sprintf("%s.%04d", loopKindIssue, proposal) }

func loopPartPath(proposal, part int) string {
	return fmt.Sprintf("%s.%04d.%03d", loopKindPart, proposal, part)
}

func loopThreadPath(proposal, part, thread int) string {
	return fmt.Sprintf("%s.%04d.%03d.%06d", loopKindThread, proposal, part, thread)
}

func loopReplyPath(proposal, part, thread, reply int) string {
	return fmt.Sprintf("%s.%04d.%03d.%06d.%03d", loopKindReply, proposal, part, thread, reply)
}

func loopResolvePath(proposal, part, thread int) string {
	return fmt.Sprintf("%s.%04d.%03d.%06d", loopKindResolve, proposal, part, thread)
}

func loopPagePath(proposal, page int) string {
	return fmt.Sprintf("%s.%04d.%04d", loopKindPage, proposal, page)
}

func loopIndexPath(proposal int) string { return fmt.Sprintf("%s.%04d", loopKindIndex, proposal) }

func loopPlanID(p *loopPlan) string {
	return p.SourceSHA256 + "." + strconv.FormatUint(p.Seed, 10)
}

func loopKey(planID, path string) string { return planID + "." + path }

func loopKeyFits(p *loopPlan, planID string) error {
	proposal, part, thread, reply := len(p.Proposals)-1, 0, 0, 0
	for i := range p.Proposals {
		pr := &p.Proposals[i]
		part = max(part, len(pr.Parts)-1)
		thread = max(thread, pr.IDs-1)
		reply = max(reply, pr.ReplyLines)
	}
	key := loopKey(planID, loopReplyPath(proposal, part, thread, reply))
	if len(key) > contracts.IdempotencyKeyMax {
		return fmt.Errorf("the plan's longest idempotency key is %d bytes, past the %d one may hold: %s",
			len(key), contracts.IdempotencyKeyMax, key)
	}
	return nil
}

type loopIDMap interface {
	get(path string) (string, bool)
	put(ctx context.Context, kind, path, local string) error
	held() map[string]int
}

type loopIDStore struct {
	pool   *pgxpool.Pool
	plan   string
	loaded map[string]int
	mu     sync.Mutex
	m      map[string]string
}

func loadLoopIDStore(ctx context.Context, pool *pgxpool.Pool, planID string) (*loopIDStore, error) {
	if _, err := pool.Exec(ctx, loopIDsDDL); err != nil {
		return nil, fmt.Errorf("create public.loadtest_loop_ids: %w", err)
	}
	s := &loopIDStore{pool: pool, plan: planID, loaded: map[string]int{}, m: map[string]string{}}
	rows, err := pool.Query(ctx, `select kind, path, local_id from public.loadtest_loop_ids where plan = $1`, planID)
	if err != nil {
		return nil, fmt.Errorf("read public.loadtest_loop_ids: %w", err)
	}
	defer rows.Close()
	var kind, path, local string
	for rows.Next() {
		if err := rows.Scan(&kind, &path, &local); err != nil {
			return nil, fmt.Errorf("read public.loadtest_loop_ids: %w", err)
		}
		s.m[path] = local
		s.loaded[kind]++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read public.loadtest_loop_ids: %w", err)
	}
	return s, nil
}

func (s *loopIDStore) get(path string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	local, ok := s.m[path]
	return local, ok
}

func (s *loopIDStore) put(ctx context.Context, kind, path, local string) error {
	_, err := s.pool.Exec(ctx, `insert into public.loadtest_loop_ids (plan, kind, path, local_id) values ($1, $2, $3, $4) on conflict do nothing`,
		s.plan, kind, path, local)
	if err != nil {
		return fmt.Errorf("record %s %s: %w", kind, path, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[path] = local
	return nil
}

func (s *loopIDStore) held() map[string]int { return maps.Clone(s.loaded) }

func loopIssueTitle(pr *loopProposal) string {
	return fmt.Sprintf("%s (proposal %04d)", pr.Name, pr.Index)
}

func loopIssueSpec(pr *loopProposal) string {
	return fmt.Sprintf("# %s\n\nProposal %04d of the Verified Linux spec loop holds %d requirement ids over %d part documents.\n",
		pr.Name, pr.Index, pr.IDs, len(pr.Parts))
}

func loopPartName(part int) string { return fmt.Sprintf("part-%03d.md", part+1) }

func loopPageName(page int) string { return fmt.Sprintf("review-%04d.md", page+1) }

const loopIndexName = "review-index.md"

func loopFillText(head string, n int) string {
	if n <= len(head) {
		return head[:max(n, 0)]
	}
	var b strings.Builder
	b.Grow(n)
	b.WriteString(head)
	for b.Len() < n {
		b.WriteString(loopFiller[:min(len(loopFiller), n-b.Len())])
	}
	return b.String()
}

func loopCommentBody(proposal, thread, reply int, n int64) string {
	return loopFillText(fmt.Sprintf("REQ-%04d-%06d.%03d ", proposal, thread, reply), int(n))
}

func loopPageHead(proposal, page int) string {
	return fmt.Sprintf("# review page %04d of proposal %04d\n\n", page+1, proposal)
}

const loopPageGenerationPrefix = "generation g"

func loopPageBody(proposal, page, generation int, n int64) string {
	head := fmt.Sprintf("%s%d of review page %04d of proposal %04d. ",
		loopPageGenerationPrefix, generation, page+1, proposal)
	size := max(int(n)-len(loopPageHead(proposal, page)), 0)
	if size <= len(head) {
		return head[:size]
	}
	var b strings.Builder
	b.Grow(size)
	b.WriteString(head)
	for at := generation % len(loopFiller); b.Len() < size; at = 0 {
		b.WriteString(loopFiller[at:min(len(loopFiller), at+size-b.Len())])
	}
	return b.String()
}

func loopPageText(proposal, page, generation int, n int64) string {
	head := loopPageHead(proposal, page)
	if int(n) <= len(head) {
		return head[:max(int(n), 0)]
	}
	return head + loopPageBody(proposal, page, generation, n)
}

func loopPageGeneration(text string) (int, bool) {
	return firstNumberAfter(text, loopPageGenerationPrefix)
}

func loopIndexText(proposal, pages int) string {
	var b strings.Builder
	b.Grow(int(loopReviewIndexBytes(proposal, pages)))
	b.WriteString(loopReviewIndexTitle(proposal))
	b.WriteString("\n\n")
	for page := range pages {
		b.WriteString(loopReviewIndexLine(proposal, page))
		b.WriteString("\n\n")
	}
	return b.String()
}

func loopDocBody(name, content, summary string) map[string]any {
	return map[string]any{"name": name, "content": content, "summary": summary,
		"actor": loopSeedActorBody}
}

type loopWritten struct {
	Kind       string `json:"kind"`
	Objects    int    `json:"objects"`
	Bytes      int64  `json:"bytes"`
	DurationMS int64  `json:"duration_ms"`
}

type loopRefusal struct {
	Route   string `json:"route"`
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Count   int    `json:"count"`
	Example string `json:"example"`
}

type loopRefusalKey struct {
	route, code string
	status      int
}

type loopMeta struct {
	Plan           string         `json:"plan"`
	Source         string         `json:"source"`
	SourceSHA256   string         `json:"source_sha256"`
	Seed           uint64         `json:"seed"`
	PlanID         string         `json:"plan_id"`
	Endpoint       string         `json:"endpoint"`
	Postgres       string         `json:"postgres"`
	Project        string         `json:"project"`
	Workers        int            `json:"workers"`
	StartedAt      string         `json:"started_at"`
	DurationMS     int64          `json:"duration_ms"`
	ResumedObjects int            `json:"resumed_objects"`
	Resumed        map[string]int `json:"resumed_by_kind"`
	Written        []loopWritten  `json:"written"`
	Skipped        map[string]int `json:"skipped_by_kind"`
	Refusals       []loopRefusal  `json:"refusals"`
}

type loopWriter struct {
	plan    *loopPlan
	planID  string
	api     *api
	ids     loopIDMap
	project string
	lg      *log.Logger
	start   time.Time

	pages   map[int][]loopReviewPage
	indexes map[int]loopReviewIndex

	mu       sync.Mutex
	written  map[string]*loopWritten
	skipped  map[string]int
	refusals map[loopRefusalKey]*loopRefusal
	done     int
}

func newLoopWriter(plan *loopPlan, a *api, ids loopIDMap, project string, lg *log.Logger) *loopWriter {
	w := &loopWriter{
		plan: plan, planID: loopPlanID(plan), api: a, ids: ids, project: project, lg: lg,
		start:   time.Now(),
		pages:   map[int][]loopReviewPage{},
		indexes: map[int]loopReviewIndex{},
		written: map[string]*loopWritten{}, skipped: map[string]int{},
		refusals: map[loopRefusalKey]*loopRefusal{},
	}
	for i := 0; i < len(plan.ReviewPages); {
		j := i
		for j < len(plan.ReviewPages) && plan.ReviewPages[j].Proposal == plan.ReviewPages[i].Proposal {
			j++
		}
		w.pages[plan.ReviewPages[i].Proposal] = plan.ReviewPages[i:j:j]
		i = j
	}
	for _, ix := range plan.ReviewIndexes {
		w.indexes[ix.Proposal] = ix
	}
	return w
}

type loopSend struct {
	kind, path  string
	route       string
	method, url string
	body        any
	bytes       int64
	person      string
	accept      []int
	localID     func(body []byte) string
	match       string
}

const loopLandedUnread = "LANDED_UNREAD"

func (w *loopWriter) send(ctx context.Context, s loopSend) (string, bool, error) {
	if local, ok := w.ids.get(s.path); ok {
		return local, true, nil
	}
	res := w.api.callRetryKeyed(ctx, s.method, s.url, who{person: s.person}, s.body, loopKey(w.planID, s.path))
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	landed := res.landed()
	accepted := res.err == nil && slices.Contains(s.accept, res.status)
	if !res.ok() && !accepted && !landed {
		w.refuse(s, res.status, loopAnswerCode(res))
		return "", false, nil
	}
	local, code := s.localID(res.body), "NO_ID"
	if landed && s.match != "" {
		found, err := w.readBack(ctx, s)
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		if err != nil {
			w.lg.Printf("%s landed (%d), and the read of what it made failed: %v", s.path, res.status, err)
		}
		local, code = found, loopLandedUnread
	}
	if local == "" {
		w.refuse(s, res.status, code)
		return "", false, nil
	}
	if err := w.ids.put(ctx, s.kind, s.path, local); err != nil {
		return "", false, err
	}
	w.record(s.kind, s.bytes, time.Duration(res.end-res.start))
	return local, true, nil
}

func (w *loopWriter) readBack(ctx context.Context, s loopSend) (string, error) {
	want, _ := s.body.(map[string]any)[s.match].(string)
	path, id := s.url, "id"
	switch s.match {
	case "title":
		path, id = s.url+"?project="+url.QueryEscape(w.project), "key"
	case "name":
		path = s.url + "?slug=" + url.QueryEscape(want)
	}
	res := w.api.callRetry(ctx, "GET", path, who{}, nil)
	if !res.ok() {
		return "", fmt.Errorf("GET %s: %d %s", path, res.status, loopAnswerCode(res))
	}
	var rows []map[string]json.RawMessage
	var err error
	if s.match == "name" {
		rows, _, err = pageItems[map[string]json.RawMessage](res.body)
	} else {
		err = json.Unmarshal(res.body, &rows)
	}
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", path, err)
	}
	for _, row := range rows {
		var got, local string
		if json.Unmarshal(row[s.match], &got) == nil && got == want && json.Unmarshal(row[id], &local) == nil {
			return local, nil
		}
	}
	return "", nil
}

func loopAnswerCode(res callResult) string {
	if res.err != nil {
		return errClass(res.err)
	}
	if code := res.errorCode(); code != "" {
		return code
	}
	return "NO_CODE"
}

func (w *loopWriter) record(kind string, bytes int64, in time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := w.written[kind]
	if k == nil {
		k = &loopWritten{Kind: kind}
		w.written[kind] = k
	}
	k.Objects++
	k.Bytes += bytes
	k.DurationMS += in.Milliseconds()
}

func (w *loopWriter) refuse(s loopSend, status int, code string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := loopRefusalKey{route: s.route, code: code, status: status}
	r := w.refusals[key]
	if r == nil {
		r = &loopRefusal{Route: s.route, Status: status, Code: code, Example: s.path}
		w.refusals[key] = r
	}
	r.Count++
}

func (w *loopWriter) skip(kind string, n int) {
	if n == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.skipped[kind] += n
}

func localOfKey(body []byte) string {
	var created struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(body, &created)
	return created.Key
}

func (w *loopWriter) run(ctx context.Context, workers int) error {
	if err := w.createProject(ctx); err != nil {
		return err
	}
	jobs := make(chan int)
	g, gctx := errgroup.WithContext(ctx)
	for range workers {
		g.Go(func() error {
			for i := range jobs {
				if err := w.proposal(gctx, i); err != nil {
					return err
				}
				w.progress()
			}
			return nil
		})
	}
	g.Go(func() error {
		defer close(jobs)
		for i := range w.plan.Proposals {
			select {
			case jobs <- i:
			case <-gctx.Done():
				return nil
			}
		}
		return nil
	})
	return g.Wait()
}

const loopProgressEvery = 25

func (w *loopWriter) progress() {
	w.mu.Lock()
	w.done++
	done := w.done
	comments := 0
	if k := w.written[loopKindThread]; k != nil {
		comments += k.Objects
	}
	if k := w.written[loopKindReply]; k != nil {
		comments += k.Objects
	}
	w.mu.Unlock()
	if done%loopProgressEvery == 0 || done == len(w.plan.Proposals) {
		w.lg.Printf("%d of %d proposals, %d comment rows, in %s",
			done, len(w.plan.Proposals), comments, time.Since(w.start).Round(time.Second))
	}
}

func (w *loopWriter) createProject(ctx context.Context) error {
	_, _, err := w.send(ctx, loopSend{
		kind: loopKindProject, path: loopKindProject, route: "POST /api/v1/projects",
		method: "POST", url: "/api/v1/projects", person: seedPerson,
		body:    map[string]any{"key": w.project, "name": "Verified Linux spec loop " + w.project},
		accept:  []int{http.StatusConflict},
		localID: func([]byte) string { return w.project },
	})
	return err
}

func (w *loopWriter) proposal(ctx context.Context, index int) error {
	pr := &w.plan.Proposals[index]
	key, ok, err := w.send(ctx, loopSend{
		kind: loopKindIssue, path: loopIssuePath(index), route: "POST /api/v1/issues",
		method: "POST", url: "/api/v1/issues",
		body: map[string]any{"project": w.project, "title": loopIssueTitle(pr),
			"spec": loopIssueSpec(pr), "force": true, "actor": loopSeedActorBody},
		localID: localOfKey,
		match:   "title",
	})
	if err != nil {
		return err
	}
	if !ok {
		w.skipProposal(index, pr)
		return nil
	}
	for part := range pr.Parts {
		if err := w.part(ctx, key, index, part); err != nil {
			return err
		}
	}
	if !pr.LiveInDriver {
		return nil
	}
	return w.review(ctx, key, index)
}

func (w *loopWriter) skipProposal(index int, pr *loopProposal) {
	parts := 0
	for part := range pr.Parts {
		if _, ok := w.ids.get(loopPartPath(index, part)); !ok {
			parts++
		}
		w.skipThreads(w.plan.partThreads(index, part))
	}
	w.skip(loopKindPart, parts)
	if !pr.LiveInDriver {
		return
	}
	pages := 0
	for _, page := range w.pages[index] {
		if _, ok := w.ids.get(loopPagePath(index, page.Index)); !ok {
			pages++
		}
	}
	w.skip(loopKindPage, pages)
	if _, ok := w.ids.get(loopIndexPath(index)); !ok {
		w.skip(loopKindIndex, 1)
	}
}

func (w *loopWriter) part(ctx context.Context, key string, proposal, part int) error {
	threads := w.plan.partThreads(proposal, part)
	text := w.plan.partDocument(proposal, part)
	doc, ok, err := w.send(ctx, loopSend{
		kind: loopKindPart, path: loopPartPath(proposal, part),
		route:  "POST /api/v2/issues/{key}/artifacts",
		method: "POST", url: "/api/v2/issues/" + key + "/artifacts",
		body: loopDocBody(loopPartName(part), text,
			fmt.Sprintf("part %03d of the Verified Linux spec loop's seed", part+1)),
		bytes:   int64(len(text)),
		localID: idOf,
		match:   "name",
	})
	if err != nil {
		return err
	}
	if !ok {
		w.skipThreads(threads)
		return nil
	}
	for _, th := range threads {
		if err := w.thread(ctx, key, doc, th); err != nil {
			return err
		}
	}
	return nil
}

func (w *loopWriter) skipThreads(threads []loopThread) {
	roots, replies, resolves := 0, 0, 0
	for _, th := range threads {
		root, reply, resolve := w.threadLeft(th)
		roots, replies, resolves = roots+root, replies+reply, resolves+resolve
	}
	w.skip(loopKindThread, roots)
	w.skip(loopKindReply, replies)
	w.skip(loopKindResolve, resolves)
}

func (w *loopWriter) threadLeft(th loopThread) (root, replies, resolves int) {
	lacks := func(path string) int {
		if _, ok := w.ids.get(path); ok {
			return 0
		}
		return 1
	}
	root = lacks(loopThreadPath(th.Proposal, th.Part, th.Index))
	for i := range len(th.Bodies) - 1 {
		replies += lacks(loopReplyPath(th.Proposal, th.Part, th.Index, i+1))
	}
	if !th.Open {
		resolves = lacks(loopResolvePath(th.Proposal, th.Part, th.Index))
	}
	return root, replies, resolves
}

func (w *loopWriter) thread(ctx context.Context, key, doc string, th loopThread) error {
	body := loopCommentBody(th.Proposal, th.Index, 0, th.Bodies[0])
	root, ok, err := w.send(ctx, loopSend{
		kind: loopKindThread, path: loopThreadPath(th.Proposal, th.Part, th.Index),
		route:  "POST /api/v1/issues/{key}/comments",
		method: "POST", url: "/api/v1/issues/" + key + "/comments",
		body: map[string]any{"body": body, "actor": loopSeedActorBody,
			"anchor": map[string]any{"artifact": doc, "quote": th.Quote}},
		bytes:   int64(len(body)),
		localID: idOf,
		match:   "body",
	})
	if err != nil {
		return err
	}
	if !ok {
		_, replies, resolves := w.threadLeft(th)
		w.skip(loopKindReply, replies)
		w.skip(loopKindResolve, resolves)
		return nil
	}
	for i, size := range th.Bodies[1:] {
		reply := loopCommentBody(th.Proposal, th.Index, i+1, size)
		if _, _, err := w.send(ctx, loopSend{
			kind: loopKindReply, path: loopReplyPath(th.Proposal, th.Part, th.Index, i+1),
			route:  "POST /api/v1/issues/{key}/comments",
			method: "POST", url: "/api/v1/issues/" + key + "/comments",
			body: map[string]any{"body": reply, "reply_to": root,
				"actor": loopSeedActorBody},
			bytes:   int64(len(reply)),
			localID: idOf,
			match:   "body",
		}); err != nil {
			return err
		}
	}
	if th.Open {
		return nil
	}
	_, _, err = w.send(ctx, loopSend{
		kind: loopKindResolve, path: loopResolvePath(th.Proposal, th.Part, th.Index),
		route:  "POST /api/v1/comments/{id}/resolve",
		method: "POST", url: "/api/v1/comments/" + root + "/resolve",
		body:    map[string]any{"actor": loopSeedActorBody},
		localID: func([]byte) string { return root },
	})
	return err
}

func (w *loopWriter) review(ctx context.Context, key string, proposal int) error {
	for _, page := range w.pages[proposal] {
		text := loopPageText(proposal, page.Index, 0, page.Bytes)
		if _, _, err := w.send(ctx, loopSend{
			kind: loopKindPage, path: loopPagePath(proposal, page.Index),
			route:  "POST /api/v2/issues/{key}/artifacts",
			method: "POST", url: "/api/v2/issues/" + key + "/artifacts",
			body: loopDocBody(loopPageName(page.Index), text,
				fmt.Sprintf("review page %04d of proposal %04d", page.Index+1, proposal)),
			bytes:   int64(len(text)),
			localID: idOf,
			match:   "name",
		}); err != nil {
			return err
		}
	}
	ix, ok := w.indexes[proposal]
	if !ok {
		return nil
	}
	text := loopIndexText(proposal, ix.Pages)
	_, _, err := w.send(ctx, loopSend{
		kind: loopKindIndex, path: loopIndexPath(proposal),
		route:  "POST /api/v2/issues/{key}/artifacts",
		method: "POST", url: "/api/v2/issues/" + key + "/artifacts",
		body: loopDocBody(loopIndexName, text,
			fmt.Sprintf("the review index of proposal %04d", proposal)),
		bytes:   int64(len(text)),
		localID: idOf,
		match:   "name",
	})
	return err
}

func (w *loopWriter) meta() loopMeta {
	w.mu.Lock()
	defer w.mu.Unlock()
	m := loopMeta{
		Source: w.plan.Source, SourceSHA256: w.plan.SourceSHA256, Seed: w.plan.Seed,
		PlanID: w.planID, Project: w.project,
		StartedAt:  w.start.UTC().Format(time.RFC3339),
		DurationMS: time.Since(w.start).Milliseconds(),
		Resumed:    w.ids.held(), Skipped: maps.Clone(w.skipped),
		Written:  []loopWritten{},
		Refusals: []loopRefusal{},
	}
	for _, n := range m.Resumed {
		m.ResumedObjects += n
	}
	for _, kind := range loopKinds {
		if k := w.written[kind]; k != nil {
			m.Written = append(m.Written, *k)
		}
	}
	for _, r := range w.refusals {
		m.Refusals = append(m.Refusals, *r)
	}
	slices.SortFunc(m.Refusals, func(a, b loopRefusal) int {
		if a.Route != b.Route {
			return strings.Compare(a.Route, b.Route)
		}
		if a.Status != b.Status {
			return a.Status - b.Status
		}
		return strings.Compare(a.Code, b.Code)
	})
	return m
}

func readLoopPlan(path string) (*loopPlan, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read plan: %w", err)
	}
	var p loopPlan
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("plan %s: %w", path, err)
	}
	if p.SourceSHA256 == "" {
		return nil, fmt.Errorf("plan %s names no source_sha256", path)
	}
	if len(p.Proposals) == 0 {
		return nil, fmt.Errorf("plan %s holds no proposal", path)
	}
	return &p, nil
}

func workerPool(ctx context.Context, pgURL string, workers int) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(pgURL)
	if err != nil {
		return nil, err
	}
	config.MaxConns = int32(workers)
	return pgxpool.NewWithConfig(ctx, config)
}

func runLoopSeedWrite(args []string) error {
	fs := newCommandFlagSet("loop-seed-write", flag.ExitOnError)
	var ef endpointFlags
	ef.register(fs)
	plan := fs.String("plan", "", "the plan loop-seed-plan wrote (loopseed.plan.json; required)")
	out := fs.String("out", "", "the run's record (default $LOADTEST_ROOT/loopseed.meta.json)")
	project := fs.String("project", "LOOP", "the project key every proposal's issue is created in")
	workers := fs.Int("workers", 8, "proposals written in parallel")
	if err := parseArgs(fs, args); err != nil {
		return err
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *plan == "" {
		return fmt.Errorf("-plan is required")
	}
	if *workers < 1 {
		return fmt.Errorf("-workers must be at least 1")
	}
	if !dispatchtext.IsProjectKey(*project) {
		return fmt.Errorf("-project %q is not a project key (%s)", *project, keyshape.ProjectKeyShape)
	}
	if *out == "" {
		*out = filepath.Join(loadtestRoot(), "loopseed.meta.json")
	}
	p, err := readLoopPlan(*plan)
	if err != nil {
		return err
	}
	planID := loopPlanID(p)
	if err := loopKeyFits(p, planID); err != nil {
		return err
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	if ep.pg == "" {
		return fmt.Errorf("-pg is required: the id map that makes a run resumable lives in it")
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}

	ctx := context.Background()
	pool, err := workerPool(ctx, ep.pg, *workers)
	if err != nil {
		return err
	}
	defer pool.Close()
	ids, err := loadLoopIDStore(ctx, pool, planID)
	if err != nil {
		return err
	}
	lg := log.New(os.Stderr, "loadgen loop-seed-write: ", log.LstdFlags)
	w := newLoopWriter(p, newAPI(ep.dispatch, ep.token, *workers*2+2), ids, *project, lg)
	held := ids.held()
	resumed := 0
	for _, n := range held {
		resumed += n
	}
	lg.Printf("%d proposals, %d parts, %d comment rows to write to %s; the id map holds %d objects of this plan",
		p.Totals.Issues, p.Totals.Parts, p.Totals.CommentRows, redactURL(ep.dispatch), resumed)

	runErr := w.run(ctx, *workers)
	meta := w.meta()
	meta.Plan = *plan
	meta.Endpoint = redactURL(ep.dispatch)
	meta.Postgres = redactEndpoint("-pg", ep.pg)
	meta.Workers = *workers
	writeJSONFile(*out, meta, 0o644, lg)
	wrote := 0
	for _, k := range meta.Written {
		wrote += k.Objects
	}
	refused, unwritten := 0, 0
	for _, r := range meta.Refusals {
		refused += r.Count
	}
	for _, n := range meta.Skipped {
		unwritten += n
	}
	lg.Printf("wrote %d objects, skipped %d already written, %d writes refused in %d classes, %d objects of the plan unwritten, in %s: %s",
		wrote, meta.ResumedObjects, refused, len(meta.Refusals), unwritten,
		time.Duration(meta.DurationMS)*time.Millisecond, *out)
	return runErr
}
