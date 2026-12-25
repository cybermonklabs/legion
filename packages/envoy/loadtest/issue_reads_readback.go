package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// loadgen issue-reads-readback is the read-back of plan task 6 step 2, run on the seeded stack
// before the clock: every count the shapes give, read through the stack's API, and then the
// answer skeletons against production's. Each difference is printed by target and path, and any
// fails the command.
//
// The counts: each shaped issue's v1 read (found; its artifacts, children, the issues it blocks,
// its own comments; a route_status where it has a route and no claim, since the roster read then
// ran; its claim's kind) and its asks in each state (GET /api/v1/issues/{key}/asks, by state, so
// a seed whose open count matches and whose total does not fails), the shape's and those the
// writes' uploads make of its documents' ask blocks (uploadedAsks); each artifact of the shapes in
// targets.json, of its kind, at its newest version, holding its count of versions; each served
// version by a download, of its content type and exactly its size, in the body and, where the
// client did not decompress it, its Content-Length, from the source production's is in (the row,
// or the file store by its hash: the row's own bytes, read in Postgres); each text target's text
// read, never empty, and within 1% of its newest version's size where it answers that version;
// each project's v1 list, which
// answers every artifact of the project but an issue's primary document, at the shapes' count of
// them (and what the writes added, targets.json's added, by the project and its issues); and each
// session's v1 list, its newest 100, and its v2 list's total, under a person's credential.
//
// Then the skeleton comparison (compareSkeletonsFile, as loadgen issue-reads-skeleton compare
// runs it, with the schema flags passed to it): every target of skeletons.json read on the stack
// and its skeleton held to production's, the coverage and steps targets' answers among them. A
// stack answer that lists an owner's documents has the documents the writes added to that owner
// (targets.json's added) taken out by their ids first, and no other, each such target printed
// (ADDED) with the count taken out
// (dispatch://INFRA-7290/comment/a6e59b82-066c-4961-91f7-7d72a64cbd45). A
// target production moved between the census and the capture (movedCensus.moved) has its skeleton
// differences listed apart (MOVED), failing nothing, and the counts above hold the stack to the
// census for it as for any; the read-back prints the count and share of the moved targets and
// fails where more than movedCap percent of the skeleton targets moved, a census/capture mismatch
// rather than live changes (dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394).
// A coverage target whose requirement texts production edited between the skeleton capture and the
// writes capture is moved too, and lists apart only the differences of the fields the two captures
// show changed (coverageMoved, dispatch://INFRA-7290/comment/982b759f-916c-4b20-9971-9aa86add9fdf).

// readbackRun is one read-back: the stack, the shapes, writes.json, the targets and the
// differences found.
type readbackRun struct {
	api         *api
	pool        *pgxpool.Pool
	shapes      []seedShape
	workload    issueReadsWorkload
	writes      writesFile
	targets     issueReadsTargets
	differences []string
	reads       int
}

// differ records one difference of target at path.
func (r *readbackRun) differ(target, path, format string, args ...any) {
	r.differences = append(r.differences, target+" "+path+": "+fmt.Sprintf(format, args...))
}

// readbackAnswer is one answer of the stack: its status, its headers, its body, and whether the
// client decompressed it (http.Response.Uncompressed: the server compressed the answer, and Go's
// transport, which asked for gzip itself, took Content-Encoding and Content-Length off it).
type readbackAnswer struct {
	status       int
	header       http.Header
	body         []byte
	uncompressed bool
}

// read reads path as who and answers its answer.
func (r *readbackRun) read(ctx context.Context, path string, as who) (readbackAnswer, error) {
	r.reads++
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.api.base+path, nil)
	if err != nil {
		return readbackAnswer{}, err
	}
	req.Header.Set("User-Agent", "loadgen-issue-reads/readback")
	if as.person != "" {
		req.Header.Set("X-Dispatch-User", as.person)
	} else {
		req.Header.Set("Authorization", "Bearer "+r.api.token)
	}
	resp, err := r.api.client.Do(req)
	if err != nil {
		return readbackAnswer{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return readbackAnswer{status: resp.StatusCode, header: resp.Header, body: body, uncompressed: resp.Uncompressed}, err
}

// get reads path as who and answers its status, headers and body (a stackGetter).
func (r *readbackRun) get(ctx context.Context, path string, as who) (int, http.Header, []byte, error) {
	answer, err := r.read(ctx, path, as)
	return answer.status, answer.header, answer.body, err
}

// getJSON reads path and decodes its 200 answer into v, recording a difference where it is not.
func (r *readbackRun) getJSON(ctx context.Context, target, path string, as who, v any) bool {
	status, _, body, err := r.get(ctx, path, as)
	switch {
	case err != nil:
		r.differ(target, path, "the read failed: %v", err)
		return false
	case status != http.StatusOK:
		r.differ(target, path, "answers %d %s", status, trunc(body))
		return false
	}
	if err := json.Unmarshal(body, v); err != nil {
		r.differ(target, path, "answers no JSON of its form: %v", err)
		return false
	}
	return true
}

// runIssueReadsReadback is loadgen issue-reads-readback.
func runIssueReadsReadback(args []string) error {
	fs := flag.NewFlagSet("issue-reads-readback", flag.ExitOnError)
	var ep endpointFlags
	ep.register(fs)
	shapesFile := fs.String("shapes", "", "the shape file the SQL seed wrote")
	writesPath := fs.String("writes", "", "writes.json (loadgen issue-reads-capture-writes): the asks the writes' uploads make, beside the shapes', and the text targets the capture saw production write past the census")
	targetsFile := fs.String("targets", "", "targets.json (loadgen issue-reads-writes)")
	skeletons := fs.String("skeletons", "", "skeletons.json (loadgen issue-reads-skeleton capture)")
	workloadPath := fs.String("workload", "", "the timed run's workload: every coverage target and cohort issue must have its live requirements indexed")
	var schemas, baseSchemas fileList
	fs.Var(&schemas, "schemas", "an OpenAPI document of the release production ran at the capture, for the skeleton comparison (the v1 and the v2 document: give it once for each)")
	fs.Var(&baseSchemas, "base-schemas", "an OpenAPI document of the build the stack runs, for the skeleton comparison (the v1 and the v2 document: give it once for each)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *shapesFile == "" || *writesPath == "" || *targetsFile == "" || *skeletons == "" || *workloadPath == "" {
		return errors.New("-shapes, -writes, -targets, -skeletons and -workload are required")
	}
	r := &readbackRun{}
	if err := readJSONFile(*shapesFile, &r.shapes); err != nil {
		return err
	}
	if err := readJSONFile(*writesPath, &r.writes); err != nil {
		return err
	}
	if err := readJSONFile(*targetsFile, &r.targets); err != nil {
		return err
	}
	if err := readJSONFile(*workloadPath, &r.workload); err != nil {
		return err
	}
	ctx := context.Background()
	e, err := ep.resolve()
	if err != nil {
		return err
	}
	if err := checkStack(ctx, e); err != nil {
		return err
	}
	if r.pool, err = pgxpool.New(ctx, e.pg); err != nil {
		return err
	}
	defer r.pool.Close()
	r.api = newAPI(e.dispatch, e.token, 16)
	return r.run(ctx, *skeletons, schemas, baseSchemas)
}

// run performs the pre-clock checks and returns the error the command exits on.
func (r *readbackRun) run(ctx context.Context, skeletons string, schemas, baseSchemas []string) error {
	started := time.Now()
	for _, check := range []func(context.Context) error{r.checkIssues, r.checkArtifacts, r.checkLists, r.checkCoverageIndex} {
		if err := check(ctx); err != nil {
			return err
		}
	}
	counted := len(r.differences)
	compared, err := compareSkeletonsFile(ctx, r.get, skeletons, r.targets, schemas, baseSchemas, newMovedCensus(r.shapes, r.writes).moved)
	if err != nil {
		return err
	}
	r.differences = append(r.differences, compared.differences...)
	for _, difference := range r.differences {
		fmt.Println("DIFFERENCE " + difference)
	}
	for _, m := range compared.moved {
		fmt.Println("MOVED " + m)
	}
	for _, l := range compared.listed {
		fmt.Println("LISTED " + l)
	}
	for _, a := range compared.added {
		fmt.Println("ADDED " + a)
	}
	fmt.Printf("issue-reads-readback: %d reads in %s, %d differences in the counts, %d in the skeletons of %d targets, %d keys listed by which the two builds' schemas differ, %s, %s\n",
		r.reads, time.Since(started).Round(time.Second), counted, len(compared.differences), compared.entries, len(compared.listed), compared.movedText(), compared.addedText())
	var failures []error
	if len(r.differences) > 0 {
		failures = append(failures, fmt.Errorf("%d differences", len(r.differences)))
	}
	if err := compared.movedShareError(); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// checkCoverageIndex compares the live requirement IDs returned by coverage with every
// requirement block the spec's index holds. Counts alone cannot detect an index of another live
// state: coverage parses the live spec even when none of its requirement IDs is indexed.
// Check the workload's coverage weights and cohort (whose coverage the plan pass reads), as well
// as writes.json's coverage targets. No movement or skeleton exception applies to this invariant.
func (r *readbackRun) checkCoverageIndex(ctx context.Context) error {
	issues := map[string]bool{}
	for _, key := range r.workload.Cohort {
		issues[key] = true
	}
	for _, variant := range r.workload.Variants {
		if variant.Route == coverageRoute {
			for _, weight := range variant.Weights {
				issues[weight.Target.Issue] = true
			}
		}
	}
	for _, coverage := range r.writes.Coverage {
		issues[coverage.Issue] = true
	}
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		path := "/api/v1/issues/" + url.PathEscape(key) + "/coverage"
		var coverage struct {
			SpecArtifactID string `json:"spec_artifact_id"`
			Requirements   []struct {
				BlockID string `json:"block_id"`
			} `json:"requirements"`
		}
		if !r.getJSON(ctx, key, path, who{}, &coverage) || coverage.SpecArtifactID == "" {
			continue
		}
		rows, err := r.pool.Query(ctx, `select block_id from public.document_blocks
			where artifact_id = $1::uuid and type = 'requirement' order by block_id`, coverage.SpecArtifactID)
		if err != nil {
			return fmt.Errorf("read the indexed requirements of %s: %w", key, err)
		}
		indexed := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			indexed = append(indexed, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		live := make([]string, len(coverage.Requirements))
		for i, requirement := range coverage.Requirements {
			live[i] = requirement.BlockID
		}
		slices.Sort(live)
		if !slices.Equal(live, indexed) {
			r.differ(key, path+" .requirements index", "live IDs %q, indexed IDs %q (spec %s)", live, indexed, coverage.SpecArtifactID)
		}
	}
	fmt.Printf("issue-reads-readback: checked the live/indexed requirement IDs of %d coverage issues\n", len(issues))
	return nil
}

// checkIssues reads each shaped issue back.
func (r *readbackRun) checkIssues(ctx context.Context) error {
	uploaded := uploadedAsks(r.writes)
	type read struct {
		Key          string            `json:"key"`
		Blocks       []string          `json:"blocks"`
		CommentCount int               `json:"comment_count"`
		Artifacts    []json.RawMessage `json:"artifacts"`
		Children     []json.RawMessage `json:"children"`
		RouteStatus  *string           `json:"route_status"`
		Claim        *struct {
			Actor struct {
				Kind string `json:"kind"`
			} `json:"actor"`
		} `json:"claim"`
	}
	owned := map[string]int{}
	for _, shape := range r.shapes {
		for _, a := range shape.Artifacts {
			if a.OwnerKind == "" || a.OwnerKind == "issue" {
				owned[cmp.Or(a.Owner, shape.Key)]++
			}
		}
	}
	for owner, count := range r.writtenArtifacts() {
		if owner.ownerKind == "issue" {
			owned[owner.owner] += count
		}
	}
	for _, shape := range r.shapes {
		if shape.Key == "" {
			continue
		}
		key := shape.Key
		path := "/api/v1/issues/" + url.PathEscape(key)
		var issue read
		if !r.getJSON(ctx, key, path, who{}, &issue) {
			continue
		}
		for _, count := range []struct {
			name      string
			got, want int
		}{
			{"artifacts", len(issue.Artifacts), owned[key]},
			{"children", len(issue.Children), shape.Children},
			{"blocks", len(issue.Blocks), shape.BlockedIssues},
			{"comment_count", issue.CommentCount, shape.OwnComments},
		} {
			if count.got != count.want {
				r.differ(key, path+" ."+count.name, "%d, and the shape gives %d", count.got, count.want)
			}
		}
		claim := ""
		if issue.Claim != nil {
			claim = issue.Claim.Actor.Kind
		}
		wantClaim := ""
		if shape.Claim != nil {
			wantClaim = map[string]string{"session": "session", "person": "user"}[shape.Claim.Kind]
		}
		if claim != wantClaim {
			r.differ(key, path+" .claim", "held by a %q, and the shape gives %q", claim, wantClaim)
		}
		if shape.Route != "" && shape.Claim == nil && issue.RouteStatus == nil {
			r.differ(key, path+" .route_status", "null for a routed issue with no claim: the roster read did not run")
		}
		counts := map[string]int{}
		for _, state := range []string{"open", "answered", "all"} {
			var asks []struct {
				State string `json:"state"`
			}
			if !r.getJSON(ctx, key, path+"/asks?state="+state, who{}, &asks) {
				continue
			}
			counts[state] = len(asks)
		}
		made := uploaded[key]
		for _, count := range []struct {
			state     string
			got, want int
		}{
			{"open", counts["open"], shape.OpenAsks + made["open"]},
			{"answered", counts["answered"], shape.AnsweredAsks + made["answered"]},
			{"all", counts["all"], shape.OpenAsks + shape.AnsweredAsks + shape.ResolvedAsks + made["open"] + made["answered"] + made["resolved"]},
		} {
			if count.got != count.want {
				r.differ(key, path+"/asks?state="+count.state, "%d asks, and the shape and the writes' uploads give %d", count.got, count.want)
			}
		}
	}
	return nil
}

// uploadedAsks is, by issue and state, the asks the writes' uploads make of the ask blocks of the
// issue's documents and set: one of each ask block of the newest version of each issue document
// the writes upload (writesDocument.uploadsNewest), in the state the capture read of the ask block
// at its place as the shapes builder reads it (blockAskState, takeBlockAsks), which the writes set
// where it is answered or resolved (setAskStates) and leave open otherwise. The shapes builder
// takes those asks out of the issue's counts, which the seed writes, so the stack holds them beside
// the shape's.
func uploadedAsks(writes writesFile) map[string]map[string]int {
	made := map[string]map[string]int{}
	for _, d := range writes.Documents {
		if d.OwnerKind != "issue" || !d.uploadsNewest() {
			continue
		}
		place := 0
		for _, block := range d.Newest.Blocks {
			if block.Type != "ask" {
				continue
			}
			state := blockAskState(d, place)
			place++
			if state != "answered" && state != "resolved" {
				state = "open"
			}
			if made[d.Owner] == nil {
				made[d.Owner] = map[string]int{}
			}
			made[d.Owner][state]++
		}
	}
	return made
}

// writtenArtifacts is, by owner, how many documents the writes added that no shape holds (a
// coverage target's serving documents and plan, a live state's scratch document): targets.json's
// added, one entry of each document by its owner and its id. targets.json's artifacts keys each
// artifact by its slug alone, where the plan-md of two issues is one entry.
func (r *readbackRun) writtenArtifacts() map[artifactRef]int {
	written := map[artifactRef]int{}
	for _, a := range r.targets.Added {
		written[artifactRef{a.OwnerKind, a.Owner, ""}]++
	}
	return written
}

// checkArtifacts holds each artifact of the shapes to targets.json and its versions, and reads
// each served version and each text target back.
func (r *readbackRun) checkArtifacts(ctx context.Context) error {
	shaped := shapeArtifacts(r.shapes)
	ids := make([]string, 0, len(shaped))
	refs := map[string]artifactRef{}
	for ref, a := range shaped {
		target, ok := r.targets.Artifacts[ref.name]
		if !ok || target.OwnerKind != ref.ownerKind || target.Owner != ref.owner {
			r.differ(ref.refKey(), "targets.json", "not among the stack's artifacts")
			continue
		}
		if target.Kind != a.Kind || target.Newest != a.newest() && a.Versions > 0 {
			r.differ(ref.refKey(), "targets.json", "a %s at version %d, and the shape gives a %s at %d", target.Kind, target.Newest, a.Kind, a.newest())
		}
		ids = append(ids, target.ID)
		refs[target.ID] = ref
	}
	counted := map[string]int{}
	rows, err := r.pool.Query(ctx, `select a.id::text, count(v.id) from public.artifacts a left join public.artifact_versions v on v.artifact_id = a.id
		where a.id = any($1::uuid[]) group by a.id`, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			rows.Close()
			return err
		}
		counted[id] = count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for id, ref := range refs {
		if a := shaped[ref]; counted[id] != a.Versions {
			r.differ(ref.refKey(), "versions", "%d, and the shape gives %d", counted[id], a.Versions)
		}
	}
	for id, ref := range refs {
		a := shaped[ref]
		for _, read := range a.Reads {
			if read.Served {
				r.checkDownload(ctx, id, ref, read)
			}
		}
		if a.TextTarget {
			r.checkText(ctx, id, ref, a)
		}
	}
	return nil
}

// checkDownload downloads one served version and holds its content type, its size and its source
// to the shape's. The size is the body's and its Content-Length; but the server compresses a JSON
// file's download (its response compression), and where Go's client then decompressed the answer
// (readbackAnswer.uncompressed) it took Content-Length off, so the body's length alone holds it.
func (r *readbackRun) checkDownload(ctx context.Context, id string, ref artifactRef, read seedRead) {
	path := "/api/v1/artifacts/" + id + "/versions/" + strconv.Itoa(read.Number) + "?download=true"
	answer, err := r.read(ctx, path, who{})
	if err != nil || answer.status != http.StatusOK {
		r.differ(ref.refKey(), path, "answers %d (%v)", answer.status, err)
		return
	}
	mime := read.Mime
	if read.Representation == "markdown" {
		mime = "text/markdown; charset=utf-8"
	}
	if got := answer.header.Get("Content-Type"); got != mime {
		r.differ(ref.refKey(), path+" Content-Type", "%q, and the shape gives %q", got, mime)
	}
	length := answer.header.Get("Content-Length")
	if int64(len(answer.body)) != read.Bytes || !answer.uncompressed && length != strconv.FormatInt(read.Bytes, 10) {
		r.differ(ref.refKey(), path, "%d bytes (Content-Length %s), and the shape gives %d", len(answer.body), length, read.Bytes)
	}
	if read.Representation != "bytes" {
		return
	}
	var inRow bool
	if err := r.pool.QueryRow(ctx, `select content is not null from public.artifact_versions where artifact_id = $1 and number = $2`,
		id, read.Number).Scan(&inRow); err != nil {
		r.differ(ref.refKey(), path+" source", "the row of the version cannot be read: %v", err)
		return
	}
	if got := map[bool]string{true: "row", false: "object"}[inRow]; got != read.Source {
		r.differ(ref.refKey(), path+" source", "served from the %s, and production's from the %s", got, read.Source)
	}
}

// checkText reads one text target's text: never empty, and within 1% of its newest version's size
// where it answers that version.
func (r *readbackRun) checkText(ctx context.Context, id string, ref artifactRef, a *seedArtifact) {
	path := "/api/v1/artifacts/" + id + "/text"
	var text struct {
		Markdown  string `json:"markdown"`
		Unsettled bool   `json:"unsettled"`
		Version   *int   `json:"version"`
	}
	if !r.getJSON(ctx, ref.refKey(), path, who{}, &text) {
		return
	}
	if text.Markdown == "" {
		r.differ(ref.refKey(), path+" .markdown", "empty")
		return
	}
	if text.Unsettled || text.Version == nil || *text.Version != a.newest() {
		return
	}
	for _, read := range a.Reads {
		if read.Number == a.newest() && read.Representation == "markdown" && read.Bytes > 0 &&
			math.Abs(float64(len(text.Markdown))-float64(read.Bytes)) > float64(read.Bytes)/100 {
			r.differ(ref.refKey(), path+" .markdown", "%d bytes, and its newest version is %d", len(text.Markdown), read.Bytes)
		}
	}
}

// checkLists holds each project's v1 list to the shapes' count of its artifacts but issues'
// primary documents, the writes' added documents of the project and of its issues with them, and
// each session's v1 list to its newest 100 and its v2 list's total to its count.
func (r *readbackRun) checkLists(ctx context.Context) error {
	projects, sessions := map[string]int{}, map[string]int{}
	for ref, a := range shapeArtifacts(r.shapes) {
		switch ref.ownerKind {
		case "session":
			sessions[ref.owner]++
		case "project":
			projects[ref.owner]++
		default:
			project, _, _ := strings.Cut(ref.owner, "-")
			if _, ok := projects[project]; !ok {
				projects[project] = 0
			}
			if !a.Primary {
				projects[project]++
			}
		}
	}
	for owner, count := range r.writtenArtifacts() {
		project := owner.owner
		switch owner.ownerKind {
		case "issue":
			project, _, _ = strings.Cut(owner.owner, "-")
		case "project":
		default:
			continue
		}
		if _, held := projects[project]; held {
			projects[project] += count
		}
	}
	for project, want := range projects {
		path := "/api/v1/projects/" + url.PathEscape(project) + "/artifacts"
		var list []json.RawMessage
		if r.getJSON(ctx, project, path, who{}, &list) && len(list) != want {
			r.differ(project, path, "%d artifacts, and the shapes give %d", len(list), want)
		}
	}
	for session, want := range sessions {
		path := "/api/v1/agents/" + url.PathEscape(session) + "/artifacts"
		var list []json.RawMessage
		if r.getJSON(ctx, session, path, who{person: issueReadsPerson}, &list) && len(list) != min(want, 100) {
			r.differ(session, path, "%d artifacts, and the shapes give %d of which it lists the newest 100", len(list), want)
		}
		var page struct {
			Total int `json:"total"`
		}
		v2 := "/api/v2/agents/" + url.PathEscape(session) + "/artifacts"
		if r.getJSON(ctx, session, v2, who{person: issueReadsPerson}, &page) && page.Total != want {
			r.differ(session, v2+" .total", "%d, and the shapes give %d", page.Total, want)
		}
	}
	return nil
}

// movedCensus holds the census's live fields (from shapes.json), the text targets writes.json
// saw production write past the census's newest, and writes.json's coverage targets, indexed for
// movedCensus.moved.
type movedCensus struct {
	issues    map[string]*seedShape
	owned     map[string][]*seedArtifact
	projects  map[string][]*seedArtifact
	artifacts map[artifactRef]*seedArtifact
	byName    map[string]artifactRef
	byFile    map[artifactRef]artifactRef
	uploaded  map[string]map[string]int
	movedText map[artifactRef]bool
	coverage  map[string]writesCoverage
}

// newMovedCensus indexes shapes and writes for movedCensus.moved. The artifact lists per issue
// and per project are the census's alone (shapes.json, never the documents the writes added to
// the seeded stack), since production is compared against the census.
func newMovedCensus(shapes []seedShape, writes writesFile) *movedCensus {
	c := &movedCensus{
		issues:    map[string]*seedShape{},
		owned:     map[string][]*seedArtifact{},
		projects:  map[string][]*seedArtifact{},
		artifacts: map[artifactRef]*seedArtifact{},
		byName:    map[string]artifactRef{},
		byFile:    map[artifactRef]artifactRef{},
		uploaded:  uploadedAsks(writes),
		movedText: map[artifactRef]bool{},
		coverage:  map[string]writesCoverage{},
	}
	for s := range shapes {
		if shapes[s].Key != "" {
			c.issues[shapes[s].Key] = &shapes[s]
		}
		for a := range shapes[s].Artifacts {
			artifact := &shapes[s].Artifacts[a]
			kind, owner := artifact.OwnerKind, artifact.Owner
			if kind == "" {
				kind, owner = "issue", shapes[s].Key
			}
			ref := artifactRef{kind, owner, artifact.Name}
			c.artifacts[ref] = artifact
			c.byName[artifact.Name] = ref
			if artifact.Filename != "" {
				c.byFile[artifactRef{kind, owner, artifact.Filename}] = ref
			}
			switch kind {
			case "issue":
				c.owned[owner] = append(c.owned[owner], artifact)
				project, _, _ := strings.Cut(owner, "-")
				if !artifact.Primary {
					c.projects[project] = append(c.projects[project], artifact)
				} else if _, held := c.projects[project]; !held {
					c.projects[project] = nil
				}
			case "project":
				c.projects[owner] = append(c.projects[owner], artifact)
			}
		}
	}
	for _, d := range writes.Documents {
		if d.Moved {
			c.movedText[artifactRef{d.OwnerKind, d.Owner, d.Artifact}] = true
		}
	}
	for _, cov := range writes.Coverage {
		c.coverage[cov.Issue] = cov
	}
	return c
}

// moved is what production's captured answer of e moved since the census, decided from e's
// production skeleton, shapes.json and writes.json alone (never the stack against production):
// each live field on which it differs, and the paths whose differences that lists apart (every
// path's but for a coverage target). The live fields:
//
//   - a document's version count ($.versions, $.version_count, $.total on /versions), newest
//     version (a text target writes.json records production wrote past the census's newest), or
//     review/approval state ($.approval.state);
//   - an issue's count of documents ($.artifacts, $.documents, $ on v1-issue-artifacts, $.total
//     on v2-issue-artifacts) and their per-document version counts ($.artifacts[].versions,
//     $.artifacts[].version_count, $[].versions, $.items[].version_count) and approval states
//     ($.artifacts[].approval.state, $[].approval.state, $.items[].approval.state);
//   - an issue's own status ($.status, against the census's facts.status) and its count of
//     children ($.children) and its children's statuses ($.children[].status);
//   - an issue's count of comments ($.comment_count presence on v1, where 0 is omitted), open
//     asks ($.open_asks, against the shape's plus the writes' uploaded ask blocks), or labels
//     ($.labels);
//   - an issue's claim holder's state ($.claim, $.claim.actor.kind, and on reads with claim
//     liveness $.holder_state, $.last_seen and $.takeable_at against the census's holder state);
//   - a project list's count of artifacts and their version counts and approval states;
//   - a coverage target's requirement texts, which production edited between the skeleton capture
//     and the writes capture (coverageMoved).
//
// A target whose answer is not a 2xx production JSON skeleton, or whose answer holds none of its
// variant's live fields (recorded misses, downloads, version-number reads, steps, census-built
// session lists, a coverage target writes.json holds no capture of), is never moved.
//
// Carries dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394.
func (c *movedCensus) moved(e skeletonEntry) movement {
	if e.From == "census" || e.From == "status" || e.Skeleton.Partial ||
		e.Skeleton.Status < http.StatusOK || e.Skeleton.Status >= http.StatusMultipleChoices ||
		len(e.Skeleton.Nodes) == 0 {
		return movement{}
	}
	var reasons []string
	switch e.TargetKind {
	case targetIssue:
		if e.Route == coverageRoute {
			return c.coverageMoved(e)
		}
		if shape := c.issues[e.Target.Issue]; shape != nil {
			c.issueMoved(e, shape, &reasons)
		}
	case targetOwnerList:
		c.ownerListMoved(e, &reasons)
	case targetArtifact, targetOwnerRef:
		if !strings.HasSuffix(e.Route, "/versions/{number}") {
			if ref, a, ok := c.resolveArtifact(e.TargetKind, e.Target); ok {
				c.documentMoved(e, ref, a, &reasons)
			}
		}
	}
	return movement{reasons: reasons}
}

// coverageRoute is the route of an issue's coverage (v1-issue-coverage).
const coverageRoute = "/api/v1/issues/{key}/coverage"

// coverageMoved marks a coverage target moved where production edited its spec's requirements
// between the two captures: the multiset of its requirements' text lengths in e's skeleton (the
// skeleton capture's answer) differs from writes.json's text_bytes of the issue (the writes
// capture's answer, read later). This compares two readings of production with each other, never
// the stack: the writes write the later one, and the stack's answer can match the earlier one in
// nothing the edit changed. The mark covers only the fields the two readings show changed
// (dispatch://INFRA-7290/comment/982b759f-916c-4b20-9971-9aa86add9fdf): the requirements' texts
// ($.requirements[].text); the number of requirements ($.requirements) only where the two readings
// differ on it too; and the gaps the checks and the plan tasks serving them leave
// ($.requirements[].gaps, $.gaps: a requirement no check serves has one gap, and in an issue with a
// plan one no plan task serves another, the answer's only trace of those numbers) only where the
// two readings differ on them too. So a difference of the stack's on any other field, or on those
// where the two readings agree, still fails, and the count checks still hold the stack to the
// shapes. A target writes.json holds no coverage of is never moved. It extends
// dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394, and counts toward its cap.
func (c *movedCensus) coverageMoved(e skeletonEntry) movement {
	cov, held := c.coverage[e.Target.Issue]
	if !held {
		return movement{}
	}
	// A spec production wrote past the census's newest is a moved document (the rule's newest
	// version), and the coverage read reads that document's text: the writes upload the census's
	// newest, whose requirement blocks the later versions changed, and serve only the requirements
	// it holds (writeCoverage), so every field of the target moved with it.
	for _, a := range c.owned[e.Target.Issue] {
		if a.Primary && c.movedText[artifactRef{"issue", e.Target.Issue, a.Name}] {
			return movement{reasons: []string{"its spec " + a.Name + " production wrote past the census's newest"}}
		}
	}
	nodes := e.Skeleton.Nodes
	texts, gaps := map[string]int{}, map[string]int{}
	total := 0
	for _, r := range cov.Requirements {
		texts["text["+strconv.Itoa(r.TextBytes)+"]"]++
		n := 0
		if r.Checks == 0 {
			n++
		}
		if cov.HasPlan && r.PlanTasks == 0 {
			n++
		}
		gaps["array["+strconv.Itoa(n)+"]"]++
		total += n
	}
	if len(cov.Requirements) == 0 {
		// The one gap of an issue whose spec holds no requirement (noRequirementsGap).
		total = 1
	}
	if maps.Equal(nodes["$.requirements[].text"], texts) {
		return movement{}
	}
	m := movement{paths: []string{"$.requirements[].text"}}
	for _, field := range []struct {
		path string
		want map[string]int
	}{
		{"$.requirements[].text", texts},
		{"$.requirements", arrayFact(len(cov.Requirements))},
		{"$.requirements[].gaps", gaps},
		{"$.gaps", arrayFact(total)},
	} {
		got := nodes[field.path]
		if maps.Equal(got, field.want) {
			continue
		}
		m.reasons = append(m.reasons, fmt.Sprintf("%s: production at the skeleton capture %s, at the writes capture %s", field.path, factsText(got), factsText(field.want)))
		if !slices.Contains(m.paths, field.path) {
			m.paths = append(m.paths, field.path)
		}
	}
	return m
}

func (c *movedCensus) resolveArtifact(kind string, t readTarget) (artifactRef, *seedArtifact, bool) {
	var ref artifactRef
	switch kind {
	case targetArtifact:
		var ok bool
		ref, ok = c.byName[t.Artifact]
		if !ok {
			return artifactRef{}, nil, false
		}
	case targetOwnerRef:
		ref = artifactRef{t.OwnerKind, t.Owner, t.Ref}
		if _, ok := c.artifacts[ref]; !ok {
			byFile, ok := c.byFile[ref]
			if !ok {
				return artifactRef{}, nil, false
			}
			ref = byFile
		}
	default:
		return artifactRef{}, nil, false
	}
	a, ok := c.artifacts[ref]
	return ref, a, ok
}

func (c *movedCensus) issueMoved(e skeletonEntry, shape *seedShape, reasons *[]string) {
	nodes := e.Skeleton.Nodes
	owned := c.owned[shape.Key]
	if got, has := nodes["$.artifacts"]; has {
		if want := arrayFact(len(owned)); !maps.Equal(got, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.artifacts: production %s, census %s", factsText(got), factsText(want)))
		} else {
			checkArtifactMultisets(nodes, "$.artifacts[].versions", "$.artifacts[].version_count", "$.artifacts[].approval.state", owned, true, reasons)
		}
	}
	if got, has := nodes["$.documents"]; has {
		if want := arrayFact(len(owned)); !maps.Equal(got, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.documents: production %s, census %s", factsText(got), factsText(want)))
		} else if gotNewest, hasNewest := nodes["$.documents[].latest_version"]; hasNewest {
			// A document's newest version (null for one with none) is the rule's newest version:
			// production writing a first version of a document the census read with none moves it.
			want := map[string]int{}
			for _, a := range owned {
				if a.Versions > 0 {
					want["number"]++
				} else {
					want["null"]++
				}
			}
			if !maps.Equal(gotNewest, want) {
				*reasons = append(*reasons, fmt.Sprintf("$.documents[].latest_version: production %s, census %s", factsText(gotNewest), factsText(want)))
			}
		}
	}
	// The issue's own status is a live field as its children's are: production can change it
	// between the census and the skeleton capture, and the seed writes the census's
	// (dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394, which
	// dispatch://INFRA-7290/comment/a6e59b82-066c-4961-91f7-7d72a64cbd45 extends to it).
	if got, has := nodes["$.status"]; has && shape.Facts != nil && shape.Facts.Status != "" {
		if want := oneFact("enum=" + skeletonEnum(shape.Facts.Status)); !maps.Equal(got, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.status: production %s, census %s", factsText(got), factsText(want)))
		}
	}
	if got, has := nodes["$.children"]; has {
		if want := arrayFact(shape.Children); !maps.Equal(got, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.children: production %s, census %s", factsText(got), factsText(want)))
		} else if shape.Facts != nil {
			if gotStatus, hasStatus := nodes["$.children[].status"]; hasStatus {
				if wantStatus, ok := childStatusFacts(shape.Facts.Children, shape.Children); ok && !maps.Equal(gotStatus, wantStatus) {
					*reasons = append(*reasons, fmt.Sprintf("$.children[].status: production %s, census %s", factsText(gotStatus), factsText(wantStatus)))
				}
			}
			childClaimsMoved(nodes, shape.Facts.Children, reasons)
		}
	}
	if e.Route == "/api/v1/issues/{key}" && nodes["$.key"] != nil {
		_, hasComments := nodes["$.comment_count"]
		wantComments := shape.OwnComments > 0
		if hasComments != wantComments {
			*reasons = append(*reasons, fmt.Sprintf("$.comment_count: production present=%t, census own_comments=%d", hasComments, shape.OwnComments))
		}
	}
	if got, has := nodes["$.open_asks"]; has {
		// The census's own count of open asks, never one a later capture read
		// (dispatch://INFRA-7290/comment/b944723b-583e-4bdf-b9b9-80271655177d); a shape built before
		// it carried that count holds its open asks less the ask blocks the writes upload open.
		want := arrayFact(shape.OpenAsks + c.uploaded[shape.Key]["open"])
		if shape.CensusOpenAsks != nil {
			want = arrayFact(*shape.CensusOpenAsks)
		}
		if !maps.Equal(got, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.open_asks: production %s, census %s", factsText(got), factsText(want)))
		}
	}
	if got, has := nodes["$.labels"]; has && shape.Facts != nil {
		if want := arrayFact(shape.Facts.Labels); !maps.Equal(got, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.labels: production %s, census %s", factsText(got), factsText(want)))
		}
	}
	if got, has := nodes["$.claim"]; has {
		claimMoved(nodes, got, shape, reasons)
	}
}

// childClaimsMoved adds a reason where production's children's claims differ from the census's:
// how many children hold a claim ($.children[].claim, which an unclaimed child omits) and, under
// each, the keys of its actor and of the actor's origin, each counted once for each child that
// holds it (dispatch://INFRA-7290/comment/b944723b-583e-4bdf-b9b9-80271655177d). Production can
// claim a child again between the census and the skeleton capture with an actor of other keys.
func childClaimsMoved(nodes map[string]map[string]int, groups []seedChildGroup, reasons *[]string) {
	want := map[string]int{}
	var keys func(prefix string, a map[string]any, n int)
	keys = func(prefix string, a map[string]any, n int) {
		for key, value := range a {
			path := prefix + "." + key
			want[path] += n
			if nested, ok := value.(map[string]any); ok {
				keys(path, nested, n)
			}
		}
	}
	for _, g := range groups {
		if g.Claim == nil {
			continue
		}
		want["$.children[].claim"] += g.N
		want["$.children[].claim.actor"] += g.N
		keys("$.children[].claim.actor", g.Claim, g.N)
	}
	got := map[string]int{}
	for path, facts := range nodes {
		// An array of the actor (an act's scopes) counts as its key alone, as the census's
		// signature names it; its elements' paths are not keys.
		if path != "$.children[].claim" && !strings.HasPrefix(path, "$.children[].claim.actor") ||
			strings.Contains(strings.TrimPrefix(path, "$.children[]"), "[]") {
			continue
		}
		for fact, n := range facts {
			if fact != "null" {
				got[path] += n
			}
		}
	}
	for path := range maps.Keys(want) {
		if _, held := got[path]; !held {
			got[path] = 0
		}
	}
	for _, path := range slices.Sorted(maps.Keys(got)) {
		if got[path] != want[path] {
			*reasons = append(*reasons, fmt.Sprintf("%s: production %d, census %d", path, got[path], want[path]))
		}
	}
}

func claimMoved(nodes map[string]map[string]int, gotClaim map[string]int, shape *seedShape, reasons *[]string) {
	if shape.Claim == nil {
		if want := oneFact("null"); !maps.Equal(gotClaim, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.claim: production %s, census %s", factsText(gotClaim), factsText(want)))
		}
		return
	}
	if want := oneFact("object"); !maps.Equal(gotClaim, want) {
		*reasons = append(*reasons, fmt.Sprintf("$.claim: production %s, census %s", factsText(gotClaim), factsText(want)))
		return
	}
	wantKind := map[string]string{"session": "session", "person": "user"}[shape.Claim.Kind]
	if gotKind, has := nodes["$.claim.actor.kind"]; has && wantKind != "" {
		if want := oneFact("enum=" + wantKind); !maps.Equal(gotKind, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.claim.actor.kind: production %s, census %s", factsText(gotKind), factsText(want)))
			return
		}
	}
	if shape.Claim.Kind != "session" || shape.Facts == nil || shape.Facts.Claim == nil || shape.Facts.Claim.Holder == nil {
		return
	}
	gotHolder, hasLiveness := nodes["$.holder_state"]
	if !hasLiveness {
		return
	}
	if maps.Equal(gotHolder, oneFact("null")) {
		*reasons = append(*reasons, "$.holder_state: production {null}, census {string}")
		return
	}
	holder := *shape.Facts.Claim.Holder
	prodLive := maps.Equal(nodes["$.takeable_at"], oneFact("null")) && maps.Equal(nodes["$.last_seen"], oneFact("string"))
	prodNotLive := maps.Equal(nodes["$.takeable_at"], oneFact("string"))
	prodGoneNoRecord := prodNotLive && maps.Equal(nodes["$.last_seen"], oneFact("null"))
	switch holder {
	case "live":
		if prodNotLive {
			*reasons = append(*reasons, "$.takeable_at: production {string} (holder no longer live), census holder live")
		}
	case "unresponsive":
		if prodLive {
			*reasons = append(*reasons, "$.takeable_at: production {null} with last_seen {string} (holder live), census holder unresponsive")
		} else if prodGoneNoRecord {
			*reasons = append(*reasons, "$.last_seen: production {null} with takeable_at {string} (holder gone), census holder unresponsive")
		}
	case "gone":
		if prodLive {
			*reasons = append(*reasons, "$.takeable_at: production {null} with last_seen {string} (holder live), census holder gone")
		}
	}
}

func (c *movedCensus) ownerListMoved(e skeletonEntry, reasons *[]string) {
	var owned []*seedArtifact
	var ok bool
	switch e.Target.OwnerKind {
	case "issue":
		_, ok = c.issues[e.Target.Owner]
		owned = c.owned[e.Target.Owner]
	case "project":
		owned, ok = c.projects[e.Target.Owner]
	default:
		return
	}
	if !ok {
		return
	}
	nodes := e.Skeleton.Nodes
	unfiltered := listQueryUnfiltered(cmp.Or(e.ProductionQuery, e.Query))
	if maps.Equal(nodes["$"], oneFact("object")) {
		if unfiltered {
			if got, has := nodes["$.total"]; has {
				if want := countFact(len(owned)); !maps.Equal(got, want) {
					*reasons = append(*reasons, fmt.Sprintf("$.total: production %s, census %s", factsText(got), factsText(want)))
					return
				}
			}
		}
		fullPage := unfiltered && maps.Equal(nodes["$.items"], arrayFact(len(owned)))
		checkArtifactMultisets(nodes, "", "$.items[].version_count", "$.items[].approval.state", owned, fullPage, reasons)
		return
	}
	if unfiltered {
		if got, has := nodes["$"]; has {
			if want := arrayFact(len(owned)); !maps.Equal(got, want) {
				*reasons = append(*reasons, fmt.Sprintf("$: production %s, census %s", factsText(got), factsText(want)))
				return
			}
		}
	}
	checkArtifactMultisets(nodes, "$[].versions", "", "$[].approval.state", owned, unfiltered, reasons)
}

func (c *movedCensus) documentMoved(e skeletonEntry, ref artifactRef, a *seedArtifact, reasons *[]string) {
	nodes := e.Skeleton.Nodes
	if got, has := nodes["$.versions"]; has {
		if want := arrayFact(a.Versions); !maps.Equal(got, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.versions: production %s, census %s", factsText(got), factsText(want)))
		}
	}
	if got, has := nodes["$.version_count"]; has {
		if want := countFact(a.Versions); !maps.Equal(got, want) {
			*reasons = append(*reasons, fmt.Sprintf("$.version_count: production %s, census %s", factsText(got), factsText(want)))
		}
	}
	if strings.HasSuffix(e.Route, "/versions") {
		if got, has := nodes["$.total"]; has {
			if want := countFact(a.Versions); !maps.Equal(got, want) {
				*reasons = append(*reasons, fmt.Sprintf("$.total: production %s, census %s", factsText(got), factsText(want)))
			}
		}
	}
	if got, has := nodes["$.approval.state"]; has {
		if state, known := censusApprovalState(a); known {
			if want := oneFact("enum=" + state); !maps.Equal(got, want) {
				*reasons = append(*reasons, fmt.Sprintf("$.approval.state: production %s, census %s", factsText(got), factsText(want)))
			}
		}
	}
	if c.movedText[ref] {
		*reasons = append(*reasons, fmt.Sprintf("writes.json: production text read passed census newest version %d", a.newest()))
	}
}

func checkArtifactMultisets(nodes map[string]map[string]int, versionsPath, countPath, approvalPath string, owned []*seedArtifact, exact bool, reasons *[]string) {
	if versionsPath != "" {
		if got, has := nodes[versionsPath]; has {
			want := artifactVersionsFacts(owned, "array[%d]")
			if exact && !maps.Equal(got, want) || !exact && !subFacts(got, want) {
				*reasons = append(*reasons, fmt.Sprintf("%s: production %s, census %s", versionsPath, factsText(got), factsText(want)))
			}
		}
	}
	if countPath != "" {
		if got, has := nodes[countPath]; has {
			want := artifactVersionsFacts(owned, "count=%d")
			if exact && !maps.Equal(got, want) || !exact && !subFacts(got, want) {
				*reasons = append(*reasons, fmt.Sprintf("%s: production %s, census %s", countPath, factsText(got), factsText(want)))
			}
		}
	}
	if approvalPath != "" {
		if got, has := nodes[approvalPath]; has {
			if want, ok := approvalStatesFacts(owned); ok {
				if exact && !maps.Equal(got, want) || !exact && !subFacts(got, want) {
					*reasons = append(*reasons, fmt.Sprintf("%s: production %s, census %s", approvalPath, factsText(got), factsText(want)))
				}
			}
		}
	}
}

func oneFact(fact string) map[string]int { return map[string]int{fact: 1} }

func arrayFact(n int) map[string]int { return oneFact("array[" + strconv.Itoa(n) + "]") }

func countFact(n int) map[string]int { return oneFact("count=" + strconv.Itoa(n)) }

func subFacts(sub, super map[string]int) bool {
	for k, n := range sub {
		if super[k] < n {
			return false
		}
	}
	return true
}

func artifactVersionsFacts(owned []*seedArtifact, format string) map[string]int {
	out := map[string]int{}
	for _, a := range owned {
		out[fmt.Sprintf(format, a.Versions)]++
	}
	return out
}

// censusApprovalState is the approval.state Dispatch computes for a document from its census
// facts (applyApprovals in internal/dispatch/api/reviews.go): draft with no review,
// changes_requested when the latest review requests changes, approved when the latest review is
// at the newest version (behind == 0), stale when behind, and awaiting when an open approval
// request holds on a document that is not approved.
func censusApprovalState(a *seedArtifact) (string, bool) {
	if a == nil || a.Kind != "doc" || a.Facts == nil || a.Facts.Approval == nil {
		return "", false
	}
	state := "draft"
	if latest := a.Facts.Approval.Latest; latest != nil {
		switch {
		case latest.State == "changes_requested":
			state = "changes_requested"
		case latest.Behind == 0:
			state = "approved"
		default:
			state = "stale"
		}
	}
	if a.Facts.Approval.Request != nil && state != "approved" {
		state = "awaiting"
	}
	return state, true
}

func approvalStatesFacts(owned []*seedArtifact) (map[string]int, bool) {
	out := map[string]int{}
	for _, a := range owned {
		if a.Kind != "doc" {
			continue
		}
		state, ok := censusApprovalState(a)
		if !ok {
			return nil, false
		}
		out["enum="+state]++
	}
	return out, true
}

func childStatusFacts(groups []seedChildGroup, total int) (map[string]int, bool) {
	out := map[string]int{}
	seen := 0
	for _, g := range groups {
		if g.N <= 0 {
			continue
		}
		out["enum="+skeletonEnum(g.Status)] += g.N
		seen += g.N
	}
	return out, seen == total
}

func listQueryUnfiltered(query string) bool {
	values, err := url.ParseQuery(query)
	if err != nil {
		return false
	}
	for _, filter := range []string{"issue", "slug", "kind", "unlinked", "role", "as_of"} {
		if values.Has(filter) {
			return false
		}
	}
	return true
}
