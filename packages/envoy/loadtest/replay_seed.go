package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/cipheroauth"
)

const replayIDsDDL = `create table if not exists public.loadtest_replay_ids (
  kind text not null, logged_id text not null, local_id text not null,
  primary key (kind, logged_id));
create table if not exists public.loadtest_replay_anchors (
  kind text not null, logged_id text not null, local_id text not null, logged_doc text not null,
  branch text not null, block_id text not null, span_start int not null, span_end int not null,
  quote_at int not null default -1,
  primary key (kind, logged_id))`

func quoteAt(c anchorChoice) int {
	if c.Occurrence != nil {
		return c.QuoteAt
	}
	return -1
}

const (
	idIssue           = "issue"
	idArtifact        = "artifact"
	idComment         = "comment"
	idAsk             = "ask"
	idResolve         = "resolve"
	idAskResolve      = "ask-resolve"
	idAnswer          = "answer"
	idFallbackComment = "fallback-comment"
	idFallbackAsk     = "fallback-ask"
)

func runReplaySeed(args []string) error {
	fs := newCommandFlagSet("replay-seed", flag.ContinueOnError)
	var df dbFlags
	df.register(fs)
	bundleDir := fs.String("bundle", "", "replay bundle directory (required)")
	keysFile := fs.String("keys-file", "", "issue keys to seed (others become placeholders)")
	workers := fs.Int("workers", 3, "issues seeded in parallel")
	opsLog := fs.String("ops-log", "", "CSV file with one row per write")
	rngSeed := fs.Uint64("rng-seed", 1, "seed of the fallback-anchor and file-byte generators")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *bundleDir == "" || *df.db == "" {
		return fmt.Errorf("-bundle and -db are required")
	}
	if *workers < 1 {
		return fmt.Errorf("-workers must be at least 1")
	}
	ep, pgURL, err := df.url()
	if err != nil {
		return err
	}
	b, err := readBundle(*bundleDir)
	if err != nil {
		return err
	}
	var keys map[string]bool
	if *keysFile != "" {
		if keys, err = readKeysFile(*keysFile); err != nil {
			return err
		}
	}
	plans, err := planIssues(b.State, keys)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if err := checkStack(ctx, ep); err != nil {
		return err
	}
	pool, err := workerPool(ctx, pgURL, *workers)
	if err != nil {
		return err
	}
	defer pool.Close()
	s := &replaySeeder{
		b: b, api: newAPI(ep.dispatch, ep.token, *workers*2+2), pool: pool, rngSeed: *rngSeed,
		dispatchPID: ep.pids["dispatch"], workers: *workers,
		lg: log.New(os.Stderr, "replay-seed ", log.LstdFlags), start: time.Now(),
		marks: map[string]int{}, counts: map[string]int{}, rules: map[string]int{}, skipped: map[string]int{},
	}
	if *opsLog != "" {
		f, err := os.Create(*opsLog)
		if err != nil {
			return err
		}
		defer f.Close()
		s.ops = csv.NewWriter(f)
		_ = s.ops.Write([]string{"kind", "issue", "doc_bytes", "open_marks", "latency_ms", "ticks_before", "ticks_after"})
		defer s.ops.Flush()
	}
	return s.run(ctx, plans)
}

func withDatabase(pgURL, db string) (string, error) {
	u, err := url.Parse(pgURL)
	if err != nil {
		return "", errors.New("postgres url: does not parse")
	}
	u.Path = "/" + db
	return u.String(), nil
}

type replaySeeder struct {
	b           *replayBundle
	api         *api
	pool        *pgxpool.Pool
	ids         *idStore
	rngSeed     uint64
	dispatchPID int
	workers     int
	lg          *log.Logger
	start       time.Time
	versionRead string

	mu      sync.Mutex
	ops     *csv.Writer
	marks   map[string]int
	counts  map[string]int
	rules   map[string]int
	skipped map[string]int
	writes  atomic.Int64
	done    atomic.Int64
}

type seedError struct {
	step, logged string
	status       int
	code         string
}

func (e *seedError) Error() string {
	return fmt.Sprintf("%s %s: status %d code %q", e.step, e.logged, e.status, e.code)
}

func (s *replaySeeder) run(ctx context.Context, plans []seedIssuePlan) error {
	if _, err := s.pool.Exec(ctx, replayIDsDDL); err != nil {
		return fmt.Errorf("create public.loadtest_replay_ids: %w", err)
	}
	ids, err := loadIDStore(ctx, s.pool)
	if err != nil {
		return err
	}
	s.ids = ids
	form, err := versionForm(ctx, s.pool)
	if err != nil {
		return err
	}
	s.versionRead = `select ` + form.SizeOf("") + `, coalesce(` + form.TextOf("") + `, '')
		from public.artifact_versions where artifact_id = $1 and number = $2`
	seeded := 0
	for _, p := range plans {
		if !p.placeholder() {
			seeded++
		}
	}
	s.lg.Printf("bundle %s at %s: %d issue numbers, %d seeded, %d placeholders; %d ids already mapped",
		s.b.State.Project, s.b.State.At.Format(time.RFC3339), len(plans), seeded, len(plans)-seeded, ids.len())

	stop := make(chan struct{})
	go s.progress(stop, len(plans))
	defer close(stop)

	if _, err := s.write(ctx, seedWrite{kind: "project-create", step: "project", logged: s.b.State.Project,
		method: "POST", path: "/api/v1/projects", w: who{person: seedPerson},
		body: jsonBody(map[string]any{"key": s.b.State.Project, "name": s.b.State.Project}),
		ok:   []int{http.StatusConflict}}); err != nil {
		return err
	}
	for _, p := range plans {
		if err := s.createIssue(ctx, p); err != nil {
			return err
		}
	}
	s.lg.Printf("issues created: %d in %s", len(plans), time.Since(s.start).Round(time.Second))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(s.workers)
	for _, p := range plans {
		g.Go(func() error {
			var err error
			if p.placeholder() {
				err = s.finishIssue(gctx, p)
			} else {
				err = s.seedIssue(gctx, p)
			}
			s.done.Add(1)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	fallbacks := ids.count(idFallbackComment) + ids.count(idFallbackAsk)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lg.Printf("seed done in %s: %d writes %s; fallbacks %d (comments %d, asks %d); anchors placed this run by branch %s; skipped %s",
		time.Since(s.start).Round(time.Second), s.writes.Load(), fmtCounts(s.counts), fallbacks,
		ids.count(idFallbackComment), ids.count(idFallbackAsk), fmtCounts(s.rules), fmtCounts(s.skipped))
	return nil
}

func (s *replaySeeder) progress(stop chan struct{}, issues int) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			s.mu.Lock()
			c := fmtCounts(s.counts)
			s.mu.Unlock()
			s.lg.Printf("progress %s: %d writes %s; %d of %d issues finished", time.Since(s.start).Round(time.Second), s.writes.Load(), c, s.done.Load(), issues)
		}
	}
}

func fmtCounts(m map[string]int) string {
	keys := slices.Sorted(maps.Keys(m))
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return "{" + strings.Join(parts, " ") + "}"
}

func (s *replaySeeder) skip(what string, n int) {
	if n == 0 {
		return
	}
	s.mu.Lock()
	s.skipped[what] += n
	s.mu.Unlock()
}

type rawBody struct {
	contentType string
	payload     []byte
}

func jsonBody(v any) rawBody {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return rawBody{"application/json", b}
}

func actorOf(a *replayActor) (who, map[string]any, error) {
	if a == nil {
		return who{}, sessionActor(replaySeedActorID), nil
	}
	switch a.Kind {
	case "session":
		_, actor := actorFor(*a)
		return who{}, actor, nil
	case "user":
		return who{person: a.ID}, nil, nil
	}
	return who{}, nil, fmt.Errorf("actor kind %q cannot be acted as", a.Kind)
}

func withActor(body map[string]any, actor map[string]any) map[string]any {
	if actor != nil {
		body["actor"] = actor
	}
	return body
}

type seedWrite struct {
	kind     string
	issue    string
	docBytes int
	docID    string
	step     string
	logged   string
	method   string
	path     string
	w        who
	body     rawBody
	ok       []int
}

func (s *replaySeeder) write(ctx context.Context, sw seedWrite) ([]byte, error) {
	backoff := 250 * time.Millisecond
	for attempt := 0; ; attempt++ {
		before := s.ticks()
		res := s.api.callRaw(ctx, sw.method, sw.path, sw.w, sw.body.contentType, sw.body.payload)
		after := s.ticks()
		if res.transient() && attempt < 10 && ctx.Err() == nil {
			s.lg.Printf("%s %s: transient status %d (%v); retrying in %s", sw.step, sw.logged, res.status, errClass(res.err), backoff)
			time.Sleep(backoff)
			backoff = min(2*backoff, 8*time.Second)
			continue
		}
		if res.err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("%s %s: %w", sw.step, sw.logged, ctx.Err())
			}
			return nil, fmt.Errorf("%s %s: %w", sw.step, sw.logged, res.err)
		}
		accepted := res.ok()
		for _, st := range sw.ok {
			accepted = accepted || res.status == st
		}
		if !accepted {
			return nil, &seedError{step: sw.step, logged: sw.logged, status: res.status, code: errorCode(res.body)}
		}
		if res.ok() {
			s.record(sw.kind, sw.issue, sw.docBytes, sw.docID, time.Duration(res.end-res.start), before, after)
		}
		return res.body, nil
	}
}

func errClass(err error) string {
	if err == nil {
		return "no error"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return fmt.Sprintf("%T", errors.Unwrap(err))
}

func (s *replaySeeder) record(kind, issue string, docBytes int, docID string, latency time.Duration, before, after int64) {
	s.writes.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counts[kind]++
	if s.ops != nil {
		_ = s.ops.Write([]string{kind, issue, strconv.Itoa(docBytes), strconv.Itoa(s.marks[docID]),
			strconv.FormatFloat(float64(latency.Microseconds())/1000, 'f', 2, 64),
			strconv.FormatInt(before, 10), strconv.FormatInt(after, 10)})
	}
}

func (s *replaySeeder) ticks() int64 {
	if s.ops == nil || s.dispatchPID == 0 {
		return -1
	}
	p, ok := readProcStat(s.dispatchPID)
	if !ok {
		return -1
	}
	return int64(p.utime + p.stime)
}

func (s *replaySeeder) addMark(docID string, n int) {
	s.mu.Lock()
	s.marks[docID] += n
	s.mu.Unlock()
}

func idOf(body []byte) string {
	type withID struct {
		ID string `json:"id"`
	}
	var r struct {
		ID       string  `json:"id"`
		Artifact *withID `json:"artifact"`
		Ask      *withID `json:"ask"`
	}
	_ = json.Unmarshal(body, &r)
	switch {
	case r.ID != "":
		return r.ID
	case r.Artifact != nil:
		return r.Artifact.ID
	case r.Ask != nil:
		return r.Ask.ID
	}
	return ""
}

func (s *replaySeeder) createIssue(ctx context.Context, p seedIssuePlan) error {
	if _, ok := s.ids.get(idIssue, p.Key); ok {
		return nil
	}
	var key, primary string
	err := s.pool.QueryRow(ctx, `select key, coalesce((select id::text from public.artifacts where issue_key = issues.key and is_primary), '')
		from public.issues where project_key = $1 and number = $2`, s.b.State.Project, p.Number).Scan(&key, &primary)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil {
		return s.mapIssue(ctx, p, key, primary)
	}
	w, body, docBytes, err := s.issueBody(p)
	if err != nil {
		return err
	}
	res, err := s.write(ctx, seedWrite{kind: "issue-create", issue: p.Key, docBytes: docBytes, step: "issue-create", logged: p.Key,
		method: "POST", path: "/api/v1/issues", w: w, body: jsonBody(body)})
	if err != nil {
		return err
	}
	var created struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(res, &created); err != nil || created.Key == "" {
		return fmt.Errorf("issue-create %s: undecodable response (%d bytes)", p.Key, len(res))
	}
	return s.mapIssue(ctx, p, created.Key, created.PrimaryArtifactID)
}

func (s *replaySeeder) issueBody(p seedIssuePlan) (who, map[string]any, int, error) {
	body := map[string]any{"project": s.b.State.Project, "title": placeholderTitle, "force": true}
	if p.placeholder() {
		_, actor, _ := actorOf(nil)
		return who{}, withActor(body, actor), 0, nil
	}
	w, actor, err := actorOf(p.Issue.CreatedBy)
	if err != nil {
		return w, nil, 0, fmt.Errorf("issue %s: %w", p.Key, err)
	}
	pa := primaryArtifact(p.Issue)
	if pa == nil {
		return w, nil, 0, fmt.Errorf("issue %s has no primary document in the bundle", p.Key)
	}
	text, err := s.docText(pa)
	if err != nil {
		return w, nil, 0, err
	}
	plan, err := docPlan(p.Issue, pa, text)
	if err != nil {
		return w, nil, 0, err
	}
	spec := firstVersionText(p.Issue, pa, text, plan)
	body["title"], body["spec"] = p.Issue.Title, spec
	return w, withActor(body, actor), len(spec), nil
}

func (s *replaySeeder) mapIssue(ctx context.Context, p seedIssuePlan, key, primary string) error {
	if key != p.Key {
		return fmt.Errorf("issue number %d was created as %s, want %s: the numbering no longer matches the bundle", p.Number, key, p.Key)
	}
	if !p.placeholder() {
		if err := s.ids.put(ctx, idArtifact, primaryArtifact(p.Issue).ID, primary); err != nil {
			return err
		}
	}
	return s.ids.put(ctx, idIssue, p.Key, key)
}

func primaryArtifact(is *replayIssue) *replayArtifact {
	for i := range is.Artifacts {
		if is.Artifacts[i].Primary && is.Artifacts[i].Kind == "doc" {
			return &is.Artifacts[i]
		}
	}
	return nil
}

func (s *replaySeeder) docText(a *replayArtifact) (string, error) {
	if a.TextPath == "" {
		return "", fmt.Errorf("document %s has no text in the bundle", a.ID)
	}
	if a.TextVersion != a.Version {
		return "", fmt.Errorf("document %s holds the text of version %d, not of its version %d", a.ID, a.TextVersion, a.Version)
	}
	b, err := s.b.readFile(a.TextPath)
	if err != nil {
		return "", err
	}
	if strings.Contains(string(b), padToken) {
		return "", fmt.Errorf("document %s already holds the padding token", a.ID)
	}
	return string(b), nil
}

type issueDoc struct {
	a     *replayArtifact
	local string
	text  string
	plan  historyPlan
	is    *replayIssue
}

func blockSteps(is *replayIssue, a *replayArtifact) (steps []askStep, versions []int) {
	for i, ask := range is.Asks {
		if ask.BlockID == nil || ask.BlockArtifactID == nil || *ask.BlockArtifactID != a.ID {
			continue
		}
		if ask.State == "answered" || (ask.State == "resolved" && ask.Answer != nil) {
			steps = append(steps, askStep{Ask: i})
			versions = append(versions, ask.AnswerVersion)
		}
		if ask.State == "resolved" {
			steps = append(steps, askStep{Ask: i, Resolve: true})
			versions = append(versions, ask.ResolveVersion)
		}
	}
	return steps, versions
}

func docPlan(is *replayIssue, a *replayArtifact, text string) (historyPlan, error) {
	steps, versions := blockSteps(is, a)
	p, err := planHistory(text, a.VersionSizes, a.Version, steps, versions)
	if err != nil {
		return p, fmt.Errorf("document %s: %w", a.ID, err)
	}
	return p, nil
}

func blockIDs(is *replayIssue, steps []askStep) map[string]bool {
	ids := map[string]bool{}
	for _, st := range steps {
		ids[*is.Asks[st.Ask].BlockID] = true
	}
	return ids
}

func firstVersionText(is *replayIssue, a *replayArtifact, text string, p historyPlan) string {
	steps, _ := blockSteps(is, a)
	if p.Restore == 1 {
		return text
	}
	base := stripAnswers(baseText(text, p.RunStart, p.RunEnd), blockIDs(is, steps))
	pad := padAt(p.Sizes[0] - len(base) - padOverhead(len(base)))
	if base == "" {
		return pad + "\n"
	}
	return base + "\n" + pad + "\n"
}

func (s *replaySeeder) seedIssue(ctx context.Context, p seedIssuePlan) error {
	is := p.Issue
	docs := map[string]*issueDoc{}
	var order []*issueDoc
	for i := range is.Artifacts {
		a := &is.Artifacts[i]
		if a.Kind != "doc" {
			continue
		}
		text, err := s.docText(a)
		if err != nil {
			return err
		}
		plan, err := docPlan(is, a, text)
		if err != nil {
			return err
		}
		d := &issueDoc{a: a, text: text, plan: plan, is: is}
		docs[a.ID] = d
		if a.Primary {
			order = append([]*issueDoc{d}, order...)
		} else {
			order = append(order, d)
		}
	}
	for _, d := range order {
		if d.a.Primary {
			local, ok := s.ids.get(idArtifact, d.a.ID)
			if !ok {
				return fmt.Errorf("issue %s: primary document %s is unmapped", p.Key, d.a.ID)
			}
			d.local = local
			continue
		}
		if err := s.ensureDoc(ctx, p.Key, d); err != nil {
			return err
		}
	}
	for i := range is.Artifacts {
		if a := &is.Artifacts[i]; a.Kind != "doc" {
			if err := s.ensureFile(ctx, p.Key, a); err != nil {
				return err
			}
		}
	}
	for _, d := range order {
		if err := s.history(ctx, p.Key, docs, d); err != nil {
			return err
		}
	}
	locals := make([]string, 0, len(order))
	for _, d := range order {
		locals = append(locals, d.local)
	}
	if err := s.waitSettled(ctx, p.Key, locals); err != nil {
		return err
	}
	if err := s.loadMarks(ctx, locals); err != nil {
		return err
	}
	plan := planComments(is)
	s.skip("comments-of-resolved-threads", plan.SkippedResolved)
	s.skip("comments-on-asks-not-open", plan.SkippedAsk)
	s.skip("replies-without-root", plan.SkippedOrphan)
	orphans, err := s.unmappedComments(ctx, p.Key)
	if err != nil {
		return err
	}
	for _, st := range plan.Main {
		if err := s.comment(ctx, p.Key, docs, st, &orphans); err != nil {
			return err
		}
	}
	for _, c := range plan.Resolve {
		if err := s.resolve(ctx, p.Key, docs, c); err != nil {
			return err
		}
	}
	for i := range is.Asks {
		if err := s.ask(ctx, p.Key, docs, &is.Asks[i], plan.ByAsk[is.Asks[i].ID], &orphans); err != nil {
			return err
		}
	}
	if err := s.waitSettled(ctx, p.Key, locals); err != nil {
		return err
	}
	return s.finishIssue(ctx, p)
}

func (s *replaySeeder) ensureDoc(ctx context.Context, key string, d *issueDoc) error {
	if local, ok := s.ids.get(idArtifact, d.a.ID); ok {
		d.local = local
		return nil
	}
	local, err := s.adoptArtifact(ctx, key, d.a.Name)
	if err != nil {
		return err
	}
	if local == "" {
		text := firstVersionText(d.is, d.a, d.text, d.plan)
		res, err := s.write(ctx, seedWrite{kind: "doc-create", issue: key, docBytes: len(text), step: "doc-create", logged: d.a.ID,
			method: "POST", path: "/api/v2/issues/" + key + "/artifacts", body: jsonBody(docCreateBody(d.a.Name, text))})
		if err != nil {
			return err
		}
		if local = idOf(res); local == "" {
			return fmt.Errorf("doc-create %s: no id in the response", d.a.ID)
		}
	}
	d.local = local
	return s.ids.put(ctx, idArtifact, d.a.ID, local)
}

func docCreateBody(name, text string) map[string]any {
	return map[string]any{"name": name, "content": text, "actor": sessionActor(replaySeedActorID)}
}

func (s *replaySeeder) adoptArtifact(ctx context.Context, key, name string) (string, error) {
	return s.adoptUnmapped(ctx, idArtifact, `select id::text from public.artifacts where issue_key = $1 and name = $2 order by created_at`, key, name)
}

func (s *replaySeeder) adoptUnmapped(ctx context.Context, kind, query string, args ...any) (string, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return "", err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	for _, id := range found {
		if !s.ids.mapped(kind, id) {
			return id, nil
		}
	}
	return "", nil
}

func (s *replaySeeder) ensureFile(ctx context.Context, key string, a *replayArtifact) error {
	if _, ok := s.ids.get(idArtifact, a.ID); ok {
		return nil
	}
	name := replayFileName(a.Name)
	local, err := s.adoptArtifact(ctx, key, name)
	if err != nil {
		return err
	}
	if local == "" {
		if a.Size == nil {
			return fmt.Errorf("file %s has no logged size", a.ID)
		}
		mimeType := "application/octet-stream"
		if a.MIME != nil && *a.MIME != "" {
			mimeType = *a.MIME
		}
		ct, body, err := multipartFile(s.rngSeed, &replayFile{Name: name, MIME: mimeType, Seed: a.ID, Size: *a.Size,
			Actor: sessionActor(replaySeedActorID)})
		if err != nil {
			return err
		}
		res, err := s.write(ctx, seedWrite{kind: "file-create", issue: key, step: "file-create", logged: a.ID,
			method: "POST", path: "/api/v2/issues/" + key + "/artifacts", body: rawBody{ct, body}})
		if err != nil {
			return err
		}
		if local = idOf(res); local == "" {
			return fmt.Errorf("file-create %s: no id in the response", a.ID)
		}
	}
	return s.ids.put(ctx, idArtifact, a.ID, local)
}

func (s *replaySeeder) history(ctx context.Context, key string, docs map[string]*issueDoc, d *issueDoc) error {
	p := d.plan
	cur, err := s.maxVersion(ctx, d.local)
	if err != nil {
		return err
	}
	if cur < 1 || cur > p.Final {
		return fmt.Errorf("history %s: document stands at version %d, logged version %d", d.a.ID, cur, p.Final)
	}
	edit := func(n, size int, ops []any, token string) error {
		if _, err := s.write(ctx, seedWrite{kind: "history-edit", issue: key, docBytes: size, docID: d.local, step: "history-edit", logged: fmt.Sprintf("%s@%d", d.a.ID, n),
			method: "POST", path: "/api/v2/artifacts/" + d.local + "/edits", body: jsonBody(historyEditBody(ops, token))}); err != nil {
			return err
		}
		if got, err := s.maxVersion(ctx, d.local); err != nil {
			return err
		} else if got != n {
			return fmt.Errorf("history %s: the edit to version %d left the document at version %d", d.a.ID, n, got)
		}
		return nil
	}
	for n := cur + 1; n <= p.Final; n++ {
		size, markdown, err := s.versionSize(ctx, d.local, n-1)
		if err != nil {
			return err
		}
		pad := currentPad(markdown)
		switch {
		case len(p.AskAt[n]) > 0:
			if err := s.waitSettled(ctx, key, []string{d.local}); err != nil {
				return err
			}
			for _, st := range p.AskAt[n] {
				a := &d.is.Asks[st.Ask]
				local, err := s.ensureAsk(ctx, key, docs, a)
				if err != nil {
					return err
				}
				step := s.answer
				if st.Resolve {
					step = s.resolveAsk
				}
				if err := step(ctx, key, docs, a, local); err != nil {
					return err
				}
			}
			if err := s.waitVersion(ctx, d, n); err != nil {
				return fmt.Errorf("history %s: the answers and resolves of version %d: %w", d.a.ID, n, err)
			}
			continue
		case n == p.Restore:
			ops, token, err := s.restoreOps(ctx, d, markdown, pad)
			if err != nil {
				return err
			}
			if err := edit(n, size, ops, token); err != nil {
				return err
			}
			_, got, err := s.versionSize(ctx, d.local, n)
			if err != nil {
				return err
			}
			stepsLater := false
			for v, steps := range p.AskAt {
				if v > n && len(steps) > 0 {
					stepsLater = true
					break
				}
			}
			if servedText(got) != servedText(d.text) {
				return fmt.Errorf("history %s: the restored version %d has %d bytes and differs from the text at At (%d bytes) outside its ask blocks' server-owned attributes", d.a.ID, n, len(got), len(d.text))
			}
			if stepsLater {
				continue
			}
		default:
			if pad == "" {
				return fmt.Errorf("history %s: version %d holds no padding paragraph", d.a.ID, n-1)
			}
			l := p.padLen(n, len(pad))
			if l < padMin {
				return fmt.Errorf("history %s: version %d would hold padding of %d bytes, under %d", d.a.ID, n, l, padMin)
			}
			if err := edit(n, size, []any{padEditOp(pad, padNext(pad, l))}, ""); err != nil {
				return err
			}
		}
		if got, _, err := s.versionSize(ctx, d.local, n); err != nil {
			return err
		} else if got-size != p.Sizes[n-1]-p.Sizes[n-2] {
			return fmt.Errorf("history %s: version %d changes size by %d bytes (%d to %d), planned %d", d.a.ID, n, got-size, size, got, p.Sizes[n-1]-p.Sizes[n-2])
		}
	}
	return nil
}

func (s *replaySeeder) versionSize(ctx context.Context, artifactID string, n int) (int, string, error) {
	var size int
	var markdown string
	err := s.pool.QueryRow(ctx, s.versionRead, artifactID, n).Scan(&size, &markdown)
	return size, markdown, err
}

func currentPad(markdown string) string {
	lines := strings.Split(strings.TrimRight(markdown, "\n"), "\n")
	if last := lines[len(lines)-1]; strings.HasPrefix(last, padToken) {
		return last
	}
	return ""
}

func historyEditBody(ops []any, token string) map[string]any {
	body := map[string]any{"ops": ops, "actor": sessionActor(replaySeedActorID)}
	if token != "" {
		body["precondition"] = map[string]any{"document": token}
	}
	return body
}

func padEditOp(cur, next string) map[string]any {
	find, with := padEdit(cur, next)
	return map[string]any{"op": "replace", "find": find, "with": with}
}

func restoreEditOps(padBlock, run, beforeBlock string) []any {
	var ops []any
	if padBlock != "" {
		ops = append(ops, map[string]any{"op": "delete", "block": padBlock})
	}
	if run != "" {
		insert := map[string]any{"op": "insert", "markdown": run, "after": "end"}
		if beforeBlock != "" {
			delete(insert, "after")
			insert["before"] = "block:" + beforeBlock
		}
		ops = append(ops, insert)
	}
	return ops
}

func (s *replaySeeder) restoreOps(ctx context.Context, d *issueDoc, markdown, pad string) ([]any, string, error) {
	p := d.plan
	res := s.api.call(ctx, "GET", "/api/v2/artifacts/"+d.local+"?include=blocks", who{}, nil)
	if !res.ok() {
		return nil, "", &seedError{step: "blocks-read", logged: d.a.ID, status: res.status, code: errorCode(res.body)}
	}
	var doc struct {
		Token  string `json:"token"`
		Blocks []struct {
			ID   string `json:"id"`
			From int    `json:"from"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(res.body, &doc); err != nil {
		return nil, "", fmt.Errorf("blocks-read %s: undecodable response", d.a.ID)
	}
	blockAt := func(what string, from int) (string, error) {
		for _, b := range doc.Blocks {
			if b.From == from {
				return b.ID, nil
			}
		}
		return "", fmt.Errorf("history %s: no block starts at %s (offset %d)", d.a.ID, what, from)
	}
	padBlock, run, before := "", d.text[p.RunStart:p.RunEnd], ""
	if pad != "" {
		id, err := blockAt("the padding paragraph", strings.LastIndex(markdown, pad))
		if err != nil {
			return nil, "", err
		}
		padBlock = id
	}
	if run != "" && p.RunEnd < len(d.text) {
		at, err := headingAt(d, markdown)
		if err != nil {
			return nil, "", err
		}
		if before, err = blockAt("the heading after the run", at); err != nil {
			return nil, "", err
		}
	}
	return restoreEditOps(padBlock, run, before), doc.Token, nil
}

func headingAt(d *issueDoc, markdown string) (int, error) {
	heading := d.text[d.plan.RunEnd:]
	if i := strings.IndexByte(heading, '\n'); i >= 0 {
		heading = heading[:i]
	}
	best := -1
	padded := "\n" + markdown
	for off := 0; ; {
		i := strings.Index(padded[off:], "\n"+heading+"\n")
		if i < 0 {
			break
		}
		at := off + i
		if best < 0 || abs(at-d.plan.RunStart) < abs(best-d.plan.RunStart) {
			best = at
		}
		off = at + 1
	}
	if best < 0 {
		return 0, fmt.Errorf("history %s: the heading after the run is not in the document", d.a.ID)
	}
	return best, nil
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func (s *replaySeeder) maxVersion(ctx context.Context, artifactID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `select coalesce(max(number), 0) from public.artifact_versions where artifact_id = $1`, artifactID).Scan(&n)
	return n, err
}

func (s *replaySeeder) waitSettled(ctx context.Context, key string, docs []string) error {
	deadline := time.Now().Add(5 * time.Minute)
	for {
		var n int
		if err := s.pool.QueryRow(ctx, `select count(*) from public.doc_settlements_pending where artifact_id::text = any($1)`, docs).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("issue %s: %d documents still owe a settlement after 5 minutes", key, n)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *replaySeeder) loadMarks(ctx context.Context, docs []string) error {
	for _, d := range docs {
		n, err := openAnchored(ctx, s.pool, d)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.marks[d] = n
		s.mu.Unlock()
	}
	return nil
}

func openAnchored(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, doc string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `select
		(select count(*) from public.comments where anchor->>'artifact_id' = $1 and reply_to is null and not resolved) +
		(select count(*) from public.asks where anchor->>'artifact_id' = $1 and state <> 'resolved')`, doc).Scan(&n)
	return n, err
}

type localComment struct {
	id, body, author, quote string
}

func (s *replaySeeder) unmappedComments(ctx context.Context, key string) ([]localComment, error) {
	rows, err := s.pool.Query(ctx, `select id::text, body, coalesce(author->>'id', ''), coalesce(anchor->>'quote', '')
		from public.comments where issue_key = $1 order by created_at, id`, key)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (localComment, error) {
		var c localComment
		return c, r.Scan(&c.id, &c.body, &c.author, &c.quote)
	})
	if err != nil {
		return nil, err
	}
	var out []localComment
	for _, c := range all {
		if !s.ids.mapped(idComment, c.id) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *replaySeeder) adoptComment(ctx context.Context, c *replayComment, d *issueDoc, orphans *[]localComment) (bool, error) {
	if len(*orphans) == 0 {
		return false, nil
	}
	o := (*orphans)[0]
	if o.body != c.Body || o.author != c.Actor.ID {
		return false, nil
	}
	*orphans = (*orphans)[1:]
	if c.Anchor != nil && d != nil {
		choice := s.choose(d, c.ID, c.Anchor, o.quote != c.Anchor.Quote)
		if err := s.recordAnchor(ctx, idComment, c.ID, o.id, d, choice); err != nil {
			return false, err
		}
		if o.quote != c.Anchor.Quote {
			if err := s.ids.put(ctx, idFallbackComment, c.ID, o.id); err != nil {
				return false, err
			}
		}
	}
	return true, s.ids.put(ctx, idComment, c.ID, o.id)
}

func (s *replaySeeder) comment(ctx context.Context, key string, docs map[string]*issueDoc, st commentStep, orphans *[]localComment) error {
	c := &st.C
	if _, ok := s.ids.get(idComment, c.ID); ok {
		return nil
	}
	var anchorDoc *issueDoc
	if c.Anchor != nil && c.ReplyTo == nil {
		anchorDoc = docs[c.Anchor.ArtifactID]
	}
	if ok, err := s.adoptComment(ctx, c, anchorDoc, orphans); ok || err != nil {
		return err
	}
	parent, ask := "", ""
	if c.ReplyTo != nil {
		var ok bool
		if parent, ok = s.ids.get(idComment, *c.ReplyTo); !ok {
			return fmt.Errorf("comment %s replies to %s, which is not seeded", c.ID, *c.ReplyTo)
		}
	}
	if c.AskID != nil && c.ReplyTo == nil {
		var ok bool
		if ask, ok = s.ids.get(idAsk, *c.AskID); !ok {
			return fmt.Errorf("comment %s is on ask %s, which is not seeded", c.ID, *c.AskID)
		}
	}
	w, body, err := commentBody(c, parent, ask)
	if err != nil {
		return err
	}
	docBytes, docID := 0, ""
	if d := docs[st.RootDoc]; d != nil && st.Kind == commentReply {
		docBytes, docID = len(d.text), d.local
	}
	if st.Kind != commentAnchored {
		res, err := s.write(ctx, seedWrite{kind: string(st.Kind), issue: key, docBytes: docBytes, docID: docID, step: string(st.Kind), logged: c.ID,
			method: "POST", path: "/api/v1/issues/" + key + "/comments", w: w, body: jsonBody(body)})
		if err != nil {
			return err
		}
		return s.mapCreated(ctx, idComment, c.ID, res)
	}
	d := docs[c.Anchor.ArtifactID]
	if d == nil {
		return fmt.Errorf("comment %s is anchored on %s, which is not one of the issue's seeded documents", c.ID, c.Anchor.ArtifactID)
	}
	_, err = s.anchored(ctx, string(commentAnchored), key, d, c.ID, c.Anchor, w, "/api/v1/issues/"+key+"/comments", body)
	return err
}

func commentBody(c *replayComment, parent, ask string) (who, map[string]any, error) {
	w, actor, err := actorOf(&c.Actor)
	if err != nil {
		return w, nil, fmt.Errorf("comment %s: %w", c.ID, err)
	}
	body := withActor(map[string]any{"body": c.Body}, actor)
	if parent != "" {
		body["reply_to"] = parent
	}
	if ask != "" {
		body["ask_id"] = ask
	}
	return w, body, nil
}

func anchorField(doc, quote string, c anchorChoice) map[string]any {
	anchor := map[string]any{"artifact": doc, "quote": quote}
	if c.Occurrence != nil {
		anchor["occurrence"] = *c.Occurrence
	}
	return anchor
}

func (s *replaySeeder) mapCreated(ctx context.Context, kind, logged string, res []byte) error {
	local := idOf(res)
	if local == "" {
		return fmt.Errorf("%s %s: no id in the response", kind, logged)
	}
	return s.ids.put(ctx, kind, logged, local)
}

func (s *replaySeeder) choose(d *issueDoc, logged string, a *replayAnchor, skipLogged bool) anchorChoice {
	blockID := ""
	if a.BlockID != nil {
		blockID = *a.BlockID
	}
	return chooseAnchor(d.text, s.b.State.BlockMaps[d.a.ID], blockID, a.Quote, a.Orphaned, skipLogged, s.rngSeed, d.a.ID, logged)
}

func (s *replaySeeder) recordAnchor(ctx context.Context, kind, logged, local string, d *issueDoc, c anchorChoice) error {
	_, err := s.pool.Exec(ctx, `insert into public.loadtest_replay_anchors (kind, logged_id, local_id, logged_doc, branch, block_id, span_start, span_end, quote_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9) on conflict (kind, logged_id) do update set local_id = excluded.local_id,
		logged_doc = excluded.logged_doc, branch = excluded.branch, block_id = excluded.block_id,
		span_start = excluded.span_start, span_end = excluded.span_end, quote_at = excluded.quote_at`,
		kind, logged, local, d.a.ID, c.Branch, c.BlockID, c.Start, c.End, quoteAt(c))
	if err != nil {
		return fmt.Errorf("record anchor %s: %w", logged, err)
	}
	s.mu.Lock()
	s.rules[c.Branch]++
	s.mu.Unlock()
	return nil
}

func (s *replaySeeder) anchored(ctx context.Context, kind, key string, d *issueDoc, logged string, a *replayAnchor, w who, path string, body map[string]any) (string, error) {
	rowKind, fallbackKind := idComment, idFallbackComment
	if kind == "ask" {
		rowKind, fallbackKind = idAsk, idFallbackAsk
	}
	var last error
	for _, skip := range []bool{false, true} {
		choice := s.choose(d, logged, a, skip)
		if choice.Branch == ruleUnanchorable {
			break
		}
		for _, quote := range choice.Candidates {
			body["anchor"] = anchorField(d.local, quote, choice)
			res, err := s.write(ctx, seedWrite{kind: kind, issue: key, docBytes: len(d.text), docID: d.local, step: kind, logged: logged,
				method: "POST", path: path, w: w, body: jsonBody(body)})
			if err == nil {
				local := idOf(res)
				if local == "" {
					return "", fmt.Errorf("%s %s: no id in the response", kind, logged)
				}
				if err := s.recordAnchor(ctx, rowKind, logged, local, d, choice); err != nil {
					return "", err
				}
				if quote != a.Quote {
					if err := s.ids.put(ctx, fallbackKind, logged, local); err != nil {
						return "", err
					}
				}
				s.addMark(d.local, 1)
				return local, s.ids.put(ctx, rowKind, logged, local)
			}
			var se *seedError
			if !errors.As(err, &se) || !cipheroauth.Refuses(se.status) {
				return "", err
			}
			s.lg.Printf("%s %s: quote refused (branch %s, status %d code %q)", kind, logged, choice.Branch, se.status, se.code)
			last = err
		}
		if choice.Branch != ruleLoggedQuote && choice.Occurrence == nil {
			break
		}
	}
	if last == nil {
		return "", fmt.Errorf("%s %s cannot be anchored: document %s has no usable sentence", kind, logged, d.a.ID)
	}
	return "", fmt.Errorf("%s %s cannot be anchored: every candidate was refused, the last with %w", kind, logged, last)
}

func (s *replaySeeder) resolve(ctx context.Context, key string, docs map[string]*issueDoc, c replayComment) error {
	if _, ok := s.ids.get(idResolve, c.ID); ok {
		return nil
	}
	local, ok := s.ids.get(idComment, c.ID)
	if !ok {
		return fmt.Errorf("resolve %s: the comment is not seeded", c.ID)
	}
	var resolved bool
	if err := s.pool.QueryRow(ctx, `select resolved from public.comments where id = $1`, local).Scan(&resolved); err != nil {
		return err
	}
	if !resolved {
		w, actor, err := actorOf(c.ResolvedBy)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", c.ID, err)
		}
		var body rawBody
		if actor != nil {
			body = jsonBody(map[string]any{"actor": actor})
		}
		docID := ""
		if c.Anchor != nil && docs[c.Anchor.ArtifactID] != nil {
			docID = docs[c.Anchor.ArtifactID].local
		}
		if _, err := s.write(ctx, seedWrite{kind: "resolve", issue: key, docID: docID, step: "resolve", logged: c.ID,
			method: "POST", path: "/api/v1/comments/" + local + "/resolve", w: w, body: body}); err != nil {
			return err
		}
		if c.Anchor != nil && docID != "" {
			s.addMark(docID, -1)
		}
	}
	return s.ids.put(ctx, idResolve, c.ID, local)
}
