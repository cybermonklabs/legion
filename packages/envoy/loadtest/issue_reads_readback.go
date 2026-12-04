package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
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
// them (and what the writes added); and each session's v1 list, its newest 100, and its v2 list's
// total, under a person's credential.
//
// Then the skeleton comparison (compareSkeletonsFile, as loadgen issue-reads-skeleton compare
// runs it, with the schema flags passed to it): every target of skeletons.json read on the stack
// and its skeleton held to production's, the coverage and steps targets' answers among them.

// readbackRun is one read-back: the stack, the shapes, writes.json, the targets and the
// differences found.
type readbackRun struct {
	api         *api
	pool        *pgxpool.Pool
	shapes      []seedShape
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
	defer resp.Body.Close()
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
	writesPath := fs.String("writes", "", "writes.json (loadgen issue-reads-capture-writes): the asks the writes' uploads make, beside the shapes'")
	targetsFile := fs.String("targets", "", "targets.json (loadgen issue-reads-writes)")
	skeletons := fs.String("skeletons", "", "skeletons.json (loadgen issue-reads-skeleton capture)")
	var schemas, baseSchemas fileList
	fs.Var(&schemas, "schemas", "an OpenAPI document of the release production ran at the capture, for the skeleton comparison (the v1 and the v2 document: give it once for each)")
	fs.Var(&baseSchemas, "base-schemas", "an OpenAPI document of the build the stack runs, for the skeleton comparison (the v1 and the v2 document: give it once for each)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *shapesFile == "" || *writesPath == "" || *targetsFile == "" || *skeletons == "" {
		return errors.New("-shapes, -writes, -targets and -skeletons are required")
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
	started := time.Now()
	for _, check := range []func(context.Context) error{r.checkIssues, r.checkArtifacts, r.checkLists} {
		if err := check(ctx); err != nil {
			return err
		}
	}
	counted := len(r.differences)
	skeletonDifferences, listed, entries, err := compareSkeletonsFile(ctx, r.get, *skeletons, r.targets, schemas, baseSchemas)
	if err != nil {
		return err
	}
	r.differences = append(r.differences, skeletonDifferences...)
	for _, difference := range r.differences {
		fmt.Println("DIFFERENCE " + difference)
	}
	for _, l := range listed {
		fmt.Println("LISTED " + l)
	}
	fmt.Printf("issue-reads-readback: %d reads in %s, %d differences in the counts, %d in the skeletons of %d targets, %d keys listed by which the two builds' schemas differ\n",
		r.reads, time.Since(started).Round(time.Second), counted, len(skeletonDifferences), entries, len(listed))
	if len(r.differences) > 0 {
		return fmt.Errorf("%d differences", len(r.differences))
	}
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

// writtenArtifacts is each artifact of targets.json no shape holds: the documents the writes
// added (a coverage target's serving documents and plan), by owner.
func (r *readbackRun) writtenArtifacts() map[artifactRef]int {
	shaped := shapeArtifacts(r.shapes)
	names := map[string]bool{}
	for ref := range shaped {
		names[ref.name] = true
	}
	written := map[artifactRef]int{}
	for name, a := range r.targets.Artifacts {
		if !names[name] {
			written[artifactRef{a.OwnerKind, a.Owner, ""}]++
		}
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
// primary documents, the writes' added documents with them, and each session's v1 list to its
// newest 100 and its v2 list's total to its count.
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
		if owner.ownerKind == "issue" {
			project, _, _ := strings.Cut(owner.owner, "-")
			if _, held := projects[project]; held {
				projects[project] += count
			}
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
