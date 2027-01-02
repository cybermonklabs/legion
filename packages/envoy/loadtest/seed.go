package main

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

//go:embed commit-trigger.sql
var commitTriggerSQL string

const specName = "spec.md"

type seedIssue struct {
	Key                string   `json:"key"`
	Project            string   `json:"project"`
	ArtifactID         string   `json:"artifact_id"`
	SpecName           string   `json:"spec_name"`
	SpecBytes          int      `json:"spec_bytes"`
	Quotes             []string `json:"quotes"`
	AnchoredCommentIDs []string `json:"anchored_comment_ids"`
	PlainCommentIDs    []string `json:"plain_comment_ids"`
	Route              string   `json:"route"`
}

type seedFile struct {
	Projects []string    `json:"projects"`
	Issues   []seedIssue `json:"issues"`
}

func sortIssues(issues []seedIssue) {
	sort.Slice(issues, func(i, j int) bool { return issues[i].Key < issues[j].Key })
}

func sessionID(i int) string { return fmt.Sprintf("ses-lg-%04d", i) }

func readSeed(path string) (seedFile, error) {
	var sf seedFile
	b, err := os.ReadFile(path)
	if err != nil {
		return sf, fmt.Errorf("read seed: %w", err)
	}
	if err := json.Unmarshal(b, &sf); err != nil {
		return sf, fmt.Errorf("seed %s: %w", path, err)
	}
	if len(sf.Issues) == 0 || len(sf.Projects) == 0 {
		return sf, fmt.Errorf("seed %s holds no issues or no projects", path)
	}
	sortIssues(sf.Issues)
	return sf, nil
}

type seedProject struct {
	key    string
	issues int
}

var seedProjects = []seedProject{{"LGA", 400}, {"LGB", 300}, {"LGC", 200}, {"LGD", 100}}

func runSeed(args []string) error {
	fs := newCommandFlagSet("seed", "[flags]", `Seeds projects, issues, specs and comments through the Dispatch API. Each project holds a
charter, an architecture and a runbook document of its own. One issue in four also holds two
handoffs, its Legion daemon's plan, a step run and a retro run, an uploaded file, a plan document,
a Verification document whose CLI check holds a session's failed and passed results and whose
production check holds a result for a named program, an open question, a message, and a person's
comment a session answers. Each project also holds one closed issue, with its spec and comments,
for every four open ones; seed.json lists the open ones alone.
Reads the stack and writes seed.json under $LOADTEST_ROOT by default.

JSON fields:
  projects lists project keys.
  issues lists the open issues sorted by key. Each has key, project, artifact_id, spec_name,
  spec_bytes, quotes, anchored_comment_ids, plain_comment_ids and route.`)
	var ef endpointFlags
	ef.register(fs)
	out := fs.String("out", "", "seed.json path (default $LOADTEST_ROOT/seed.json)")
	comments := fs.Int("comments", 8, "comments per issue, every second one anchored")
	workers := fs.Int("workers", 8, "concurrent writers")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *comments < 2 || *workers < 1 {
		return fmt.Errorf("-comments must be at least 2 (one anchored, one plain root) and -workers at least 1")
	}
	if *out == "" {
		*out = filepath.Join(loadtestRoot(), "seed.json")
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	ctx := context.Background()
	if err := checkStack(ctx, ep); err != nil {
		return err
	}
	sf, err := seed(ctx, newAPI(ep.dispatch, ep.token, 64), seedProjects, *comments, *workers)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(sf, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(*out, b, 0o644)
}

func seed(ctx context.Context, a *api, projects []seedProject, comments, workers int) (seedFile, error) {
	var sf seedFile
	for pi, p := range projects {
		res := a.callRetry(ctx, "POST", "/api/v2/projects", who{person: seedPerson}, map[string]any{"key": p.key, "name": "Load " + p.key})
		if !res.ok() && res.status != 409 {
			return sf, fmt.Errorf("create project %s: %d %s %v", p.key, res.status, trunc(res.body), res.err)
		}
		if err := seedProjectDocuments(ctx, a, p.key, pi); err != nil {
			return sf, err
		}
		sf.Projects = append(sf.Projects, p.key)
	}

	type job struct {
		project, n int
	}
	jobs := make(chan job)
	var mu sync.Mutex
	var created atomic.Int64
	start, lg := time.Now(), newLogger("seed")
	g, gctx := errgroup.WithContext(ctx)
	for w := range workers {
		g.Go(func() error {
			sess := fmt.Sprintf("ses-seed-%d", w)
			for j := range jobs {
				p := projects[j.project]
				closed := j.n >= p.issues
				is, err := seedIssueWith(gctx, a, sess, p.key, j.project, j.n, comments, closed)
				if err != nil {
					return err
				}
				if !closed {
					mu.Lock()
					sf.Issues = append(sf.Issues, is)
					mu.Unlock()
				}
				if n := created.Add(1); n%50 == 0 {
					lg.Printf("seeded %d issues in %s", n, time.Since(start).Round(time.Second))
				}
			}
			return nil
		})
	}
	g.Go(func() error {
		defer close(jobs)
		for pi, p := range projects {
			for n := range p.issues + p.issues/seedClosedEvery {
				select {
				case jobs <- job{pi, n}:
				case <-gctx.Done():
					return nil
				}
			}
		}
		return nil
	})
	if err := g.Wait(); err != nil {
		return sf, err
	}
	lg.Printf("seeded %d issues, %d of them closed, in %s; routing the open ones", created.Load(), created.Load()-int64(len(sf.Issues)), time.Since(start).Round(time.Second))

	sortIssues(sf.Issues)
	if err := routeIssues(ctx, a, sf.Issues, workers); err != nil {
		return sf, err
	}
	lg.Printf("seed done: %d issues in %s", len(sf.Issues), time.Since(start).Round(time.Second))
	return sf, nil
}

func routeIssues(ctx context.Context, a *api, issues []seedIssue, workers int) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(workers)
	for i := range issues {
		g.Go(func() error {
			route := "session:" + sessionID(i)
			res := a.callRetry(gctx, "PATCH", "/api/v2/issues/"+issues[i].Key, who{}, map[string]any{"route": route, "actor": sessionActor(sessionID(i))})
			if !res.ok() {
				return fmt.Errorf("route %s: %d %s %v", issues[i].Key, res.status, trunc(res.body), res.err)
			}
			issues[i].Route = route
			return nil
		})
	}
	return g.Wait()
}

var seedProjectDocumentNames = []string{"charter", "architecture", "runbook"}

const (
	seedIssueNotes        = 19
	seedIssueNotesEach    = 3
	seedProjectGuides     = 20
	seedProjectGuidesEach = 12
)

func seedProjectDocuments(ctx context.Context, a *api, project string, projectIndex int) error {
	r := rand.New(rand.NewPCG(uint64(projectIndex), 43))
	write := func(name, content string) error {
		res := a.callRetryKeyed(ctx, "POST", "/api/v1/projects/"+project+"/artifacts", who{person: seedPerson},
			map[string]any{"name": name + ".md", "content": content}, "seed-project-"+name+"-"+project)
		if !res.ok() && !res.landed() {
			return fmt.Errorf("seed the %s document of %s: %d %s %v", name, project, res.status, trunc(res.body), res.err)
		}
		return nil
	}
	for _, name := range seedProjectDocumentNames {
		if err := write(name, fmt.Sprintf("# %s %s\n\n%s.\n\n%s.\n", project, name, sentence(r, 40), sentence(r, 40))); err != nil {
			return err
		}
	}
	for i := range seedProjectGuidesEach {
		name := fmt.Sprintf("guide-%02d", 1+(projectIndex*(seedProjectGuides-seedProjectGuidesEach)+i)%seedProjectGuides)
		if err := write(name, fmt.Sprintf("# %s %s\n\n%s.\n", project, name, sentence(r, 30))); err != nil {
			return err
		}
	}
	return nil
}

func seedIssueDocuments(ctx context.Context, a *api, sess, key string, projectIndex, n int) error {
	r := rand.New(rand.NewPCG(uint64(projectIndex)<<32|uint64(n), 44))
	for i := range seedIssueNotesEach {
		name := fmt.Sprintf("notes-%02d", 1+((projectIndex+n)*seedIssueNotesEach+i)%seedIssueNotes)
		res := a.callRetryKeyed(ctx, "POST", "/api/v1/issues/"+key+"/artifacts", who{},
			map[string]any{"name": name + ".md", "content": fmt.Sprintf("# %s\n\n%s.\n", name, sentence(r, 30)), "actor": sessionActor(sess)}, "seed-"+name+"-"+key)
		if !res.ok() && !res.landed() {
			return fmt.Errorf("seed the %s document of %s: %d %s %v", name, key, res.status, trunc(res.body), res.err)
		}
	}
	return nil
}

func seedIssueWith(ctx context.Context, a *api, sess, project string, projectIndex, n, comments int, closed bool) (seedIssue, error) {
	r := rand.New(rand.NewPCG(uint64(projectIndex)<<32|uint64(n), 42))
	big := n%5 == 0
	size := 4000 + r.IntN(8000)
	if big {
		size = 40000 + r.IntN(10000)
	}
	placeholder := fmt.Sprintf("%s-%d", project, n)
	vocabulary := words
	if closed {
		vocabulary = closedVocabulary(r)
	}
	spec, quotes := specMarkdown(r, vocabulary, placeholder, size, big)
	res := a.callRetry(ctx, "POST", "/api/v2/issues", who{}, map[string]any{
		"project": project, "title": fmt.Sprintf("Load issue %s %s", placeholder, sentence(r, 5)),
		"spec": spec, "force": true, "actor": sessionActor(sess),
	})
	if !res.ok() {
		return seedIssue{}, fmt.Errorf("create issue %s: %d %s %v", placeholder, res.status, trunc(res.body), res.err)
	}
	var created struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(res.body, &created); err != nil || created.Key == "" || created.PrimaryArtifactID == "" {
		return seedIssue{}, fmt.Errorf("decode issue %s: %v %s", placeholder, err, trunc(res.body))
	}
	is := seedIssue{Key: created.Key, Project: project, ArtifactID: created.PrimaryArtifactID, SpecName: specName, SpecBytes: len(spec), Quotes: quotes}
	for c := range comments {
		anchored := c%2 == 1
		payload := map[string]any{"body": fmt.Sprintf("Seed comment %d: %s", c, sentence(r, 25)), "actor": sessionActor(sess)}
		if anchored {
			payload["anchor"] = map[string]any{"artifact": "spec", "quote": quotes[r.IntN(len(quotes))]}
		}
		res := a.callRetry(ctx, "POST", "/api/v2/issues/"+is.Key+"/comments", who{}, payload)
		var comment struct {
			ID string `json:"id"`
		}
		if res.ok() {
			_ = json.Unmarshal(res.body, &comment)
		}
		if comment.ID == "" {
			return seedIssue{}, fmt.Errorf("seed comment on %s: %d %s %v", is.Key, res.status, trunc(res.body), res.err)
		}
		if anchored {
			is.AnchoredCommentIDs = append(is.AnchoredCommentIDs, comment.ID)
		} else {
			is.PlainCommentIDs = append(is.PlainCommentIDs, comment.ID)
		}
	}
	if err := seedIssueDocuments(ctx, a, sess, is.Key, projectIndex, n); err != nil {
		return seedIssue{}, err
	}
	switch {
	case closed:
		res := a.callRetryKeyed(ctx, "PATCH", "/api/v1/issues/"+is.Key, who{}, map[string]any{"status": "done", "actor": sessionActor(sess)}, "seed-close-"+is.Key)
		if !res.ok() && !res.landed() {
			return seedIssue{}, fmt.Errorf("close %s: %d %s %v", is.Key, res.status, trunc(res.body), res.err)
		}
	case n%seedWorkEvery == 0:
		if err := seedIssueWork(ctx, a, sess, is.Key, r); err != nil {
			return seedIssue{}, err
		}
	}
	return is, nil
}

const (
	seedWorkEvery   = 4
	seedClosedEvery = 4
)

var seedHandoffPhases = []string{"plan", "implement"}

const (
	seedTask          = "work"
	seedCheckID       = "seed-check"
	seedCheckRun      = "go test ./..."
	seedLiveCheckID   = "seed-live"
	seedLiveControl   = "Remove the health route: GET /healthz answers 404."
	seedDeployRepo    = "example/loadtest"
	seedDeployProgram = "seed-worker"
)

func seedIssueWork(ctx context.Context, a *api, sess, key string, r *rand.Rand) error {
	for _, phase := range seedHandoffPhases {
		body, err := json.Marshal(map[string]any{"phase": phase, "note": sentence(r, 20)})
		if err != nil {
			return err
		}
		res := a.callRetryKeyed(ctx, "POST", "/api/v1/issues/"+key+"/handoffs/"+phase, who{},
			map[string]any{"body": string(body), "actor": sessionActor(sess)}, "seed-handoff-"+phase+"-"+key)
		if !res.ok() && !res.landed() {
			return fmt.Errorf("seed the %s handoff of %s: %d %s %v", phase, key, res.status, trunc(res.body), res.err)
		}
	}
	put := func(record string, body map[string]any) error {
		body["actor"] = sessionActor(legionDaemonSessionOf(key))
		res := a.callRetry(ctx, "PUT", "/api/v1/issues/"+key+"/"+record, who{}, body)
		if !res.ok() {
			return fmt.Errorf("seed %s of %s: %d %s %v", record, key, res.status, trunc(res.body), res.err)
		}
		return nil
	}
	if err := put("plans/"+seedRecordID(key, workflowstore.KindPlan), map[string]any{"generation": 1, "source": workflowstore.PlanSourceDefault,
		"tasks": []any{map[string]any{"id": seedTask, "steps": []string{"planner", "implementer"}}}}); err != nil {
		return err
	}
	for _, run := range []struct {
		kind, role string
		place      int
	}{{workflowstore.StepKindStep, "planner", 1}, {workflowstore.StepKindRetro, "architect", 0}} {
		record := "steps/" + seedRecordID(key, run.kind)
		if err := put(record, map[string]any{"task": seedTask, "step": run.place, "kind": run.kind, "role": run.role, "generation": 1,
			"started_at": time.Now().UTC()}); err != nil {
			return err
		}
		if err := put(record, map[string]any{"result": workflowstore.ResultPassed, "ended_at": time.Now().UTC()}); err != nil {
			return err
		}
	}
	size := int(math.Round(1024 * math.Pow(1024, r.Float64())))
	contentType, payload, err := requestPayload(mixUpload{Name: "seed-" + key + ".bin", Actor: sessionActor(sess), Size: size})
	if err != nil {
		return err
	}
	res := a.callRetryRawKeyed(ctx, "POST", "/api/v1/issues/"+key+"/artifacts", who{}, contentType, payload, "seed-upload-"+key)
	if !res.ok() && !res.landed() {
		return fmt.Errorf("seed the upload of %d bytes on %s: %d %s %v", size, key, res.status, trunc(res.body), res.err)
	}
	return seedIssueTalk(ctx, a, sess, key, r)
}

func seedIssueTalk(ctx context.Context, a *api, sess, key string, r *rand.Rand) error {
	res := a.callRetryKeyed(ctx, "PATCH", "/api/v1/issues/"+key, who{},
		map[string]any{"repo": seedDeployRepo, "actor": sessionActor(sess)}, "seed-repo-"+key)
	if !res.ok() && !res.landed() {
		return fmt.Errorf("seed the repository of %s: %d %s %v", key, res.status, trunc(res.body), res.err)
	}
	keyed := func(what, path string, body map[string]any, requestKey string) error {
		res := a.callRetryKeyed(ctx, "POST", path, who{}, body, requestKey)
		if !res.ok() && !res.landed() {
			return fmt.Errorf("seed %s on %s: %d %s %v", what, key, res.status, trunc(res.body), res.err)
		}
		return nil
	}
	for _, doc := range []struct{ name, content, requestKey string }{
		{"plan.md", fmt.Sprintf("# Plan\n\n:::plan_task{#%s steps=\"planner implementer\"}\n%s.\n:::\n", seedTask, sentence(r, 12)), "seed-plan-" + key},
		{"verification.md", fmt.Sprintf("# Verification\n\n:::check{#%s surface=\"cli\" run=\"%s\" negative_control=\"%s.\"}\n%s.\n:::\n\n"+
			":::check{#%s when=\"after_merge\" subject=\"production\" program=\"%s\" surface=\"api\" run=\"GET /healthz\" negative_control=\"%s\"}\nThe deployed program answers its health check.\n:::\n",
			seedCheckID, seedCheckRun, sentence(r, 8), sentence(r, 12), seedLiveCheckID, seedDeployProgram, seedLiveControl), "seed-verification-" + key},
	} {
		if err := keyed(doc.name, "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": doc.name, "content": doc.content, "actor": sessionActor(sess)}, doc.requestKey); err != nil {
			return err
		}
	}
	for i, verdict := range []string{"fail", "pass"} {
		body := map[string]any{"check": seedCheckID, "verdict": verdict, "commit": seedCommit(key, i), "surface": "cli", "run": seedCheckRun,
			"observed": sentence(r, 10), "actor": sessionActor(sess)}
		if verdict == "fail" {
			body["failed"] = 1
		} else {
			body["negative_control"] = sentence(r, 8)
		}
		if err := keyed("a "+verdict+" result", "/api/v1/issues/"+key+"/results", body, fmt.Sprintf("seed-result-%d-%s", i, key)); err != nil {
			return err
		}
	}
	if err := keyed("a live production result", "/api/v1/issues/"+key+"/results",
		map[string]any{"check": seedLiveCheckID, "verdict": "pass", "commit": seedCommit(key, 2), "surface": "api", "run": "GET /healthz",
			"observed": "The deployed program answered its health check.", "negative_control": seedLiveControl, "actor": sessionActor(sess)}, "seed-live-result-"+key); err != nil {
		return err
	}
	options := []map[string]string{{"label": "Yes", "description": sentence(r, 4)}, {"label": "No", "description": sentence(r, 4)}}
	if err := keyed("a question", "/api/v1/issues/"+key+"/asks", map[string]any{"question": sentence(r, 12) + "?", "urgency": "low",
		"options": options, "actor": sessionActor(sess)}, "seed-ask-"+key); err != nil {
		return err
	}
	res = a.callRetry(ctx, "POST", "/api/v1/issues/"+key+"/comments", who{person: seedPerson}, map[string]any{"body": sentence(r, 25)})
	var said struct {
		ID string `json:"id"`
	}
	if res.ok() {
		_ = json.Unmarshal(res.body, &said)
	}
	if said.ID == "" {
		return fmt.Errorf("seed a person's comment on %s: %d %s %v", key, res.status, trunc(res.body), res.err)
	}
	res = a.callRetry(ctx, "POST", "/api/v1/issues/"+key+"/comments", who{},
		map[string]any{"body": sentence(r, 25), "reply_to": said.ID, "actor": sessionActor(sess)})
	if !res.ok() {
		return fmt.Errorf("seed a session's answer to the person's comment on %s: %d %s %v", key, res.status, trunc(res.body), res.err)
	}
	return keyed("a message", "/api/v1/issues/"+key+"/messages",
		map[string]any{"body": sentence(r, 20), "actor": sessionActor(sess)}, "seed-message-"+key)
}

func seedCommit(key string, i int) string {
	sum := sha1.Sum([]byte(key + "/commit/" + strconv.Itoa(i)))
	return hex.EncodeToString(sum[:])
}

func seedRecordID(key, name string) string {
	sum := md5.Sum([]byte(key + "/" + name))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

var words = strings.Fields(`the outbox publishes each committed event to its issue topic and every session that
watches the issue receives it within a second while the listener keeps interests in a key value bucket
dispatch reads issues documents comments and asks from postgres through a shared pool of connections
a reviewer anchors a comment to a line of the specification and the author answers with a new version
latency throughput memory goroutines profile scaling knee saturation connection queue lock contention`)

func sentence(r *rand.Rand, n int) string { return sentenceOf(r, words, n) }

func sentenceOf(r *rand.Rand, vocabulary []string, n int) string {
	var b strings.Builder
	for i := range n {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(vocabulary[r.IntN(len(vocabulary))])
	}
	return b.String()
}

const seedClosedVocabulary = 40

var seedClosedWords = func() []string {
	open := map[string]bool{}
	for _, w := range words {
		open[w] = true
	}
	var out []string
	for _, w := range strings.Fields(copyVocabularyText) {
		if len(w) >= 5 && !open[w] && strings.Trim(w, "abcdefghijklmnopqrstuvwxyz") == "" {
			out = append(out, w)
		}
	}
	return out
}()

func closedVocabulary(r *rand.Rand) []string {
	vocabulary := make([]string, seedClosedVocabulary)
	for i, j := range r.Perm(len(seedClosedWords))[:seedClosedVocabulary] {
		vocabulary[i] = seedClosedWords[j]
	}
	return vocabulary
}

func specMarkdown(r *rand.Rand, vocabulary []string, key string, target int, tableHeavy bool) (string, []string) {
	var b strings.Builder
	var quotes []string
	fmt.Fprintf(&b, "# Spec for %s\n\n%s\n\n", key, revisionToken(0))
	row := 0
	section := 0
	for b.Len() < target {
		section++
		fmt.Fprintf(&b, "## Section %d\n\n%s.\n\n%s.\n\n", section, sentenceOf(r, vocabulary, 40), sentenceOf(r, vocabulary, 30))
		rows := 4
		if tableHeavy {
			rows = 18
		}
		b.WriteString("| Id | Requirement | Owner | Status | Evidence | Notes |\n|---|---|---|---|---|---|\n")
		for range rows {
			row++
			q := fmt.Sprintf("Requirement %s-R%d holds", key, row)
			quotes = append(quotes, q)
			fmt.Fprintf(&b, "| R%d | %s | team-%d | open | %s | %s |\n", row, q, r.IntN(9), sentenceOf(r, vocabulary, 6), sentenceOf(r, vocabulary, 5))
		}
		b.WriteString("\n")
	}
	return b.String(), quotes
}
