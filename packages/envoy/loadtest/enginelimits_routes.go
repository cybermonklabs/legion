package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// elRouteComments is how many comments the route drive writes on its issue before it reads: a busy
// thread, each body with a code span, a link, a reference and a fenced block.
const elRouteComments = 20

// elRouteSession is the agent session that asks the route drive's question, whose answers its
// answer poll reads.
const elRouteSession = "ses-engine-limits"

// elRouteCost is one route driven as a batch on one seeded issue: after one first request, n
// requests sent one after another, with Dispatch's CPU from quiet before the first of them to
// quiet after the last, divided by n, so work a request leaves behind its answer is counted too.
type elRouteCost struct {
	Route      string         `json:"route"`
	Variant    string         `json:"variant,omitempty"`
	Doc        string         `json:"doc"`
	Bytes      int            `json:"bytes"`
	N          int            `json:"n"`
	Statuses   map[string]int `json:"statuses"`
	ElapsedP50 float64        `json:"elapsed_ms_p50"`
	ElapsedP95 float64        `json:"elapsed_ms_p95"`
	// CPUPerRequestMs is null where Dispatch was not quiet within elQuietMax after the batch.
	CPUPerRequestMs *float64 `json:"cpu_ms_per_request"`
	First           elRecord `json:"first"`
}

// elRoute is one request the route drive sends: send makes the i-th request of its batch, 0 for the
// first request, which is measured alone.
type elRoute struct {
	route, variant string
	send           func(ctx context.Context, i int) elAnswer
}

// routes seeds one issue for each of sizes, its spec a generated document of that size, and times a
// batch of n requests of each route the production busiest hour sends most, and of the writes
// beside them.
func (r *elRun) routes(ctx context.Context, sizes []int, n int) error {
	for _, size := range sizes {
		if err := r.routeDocument(ctx, size, n); err != nil {
			return err
		}
	}
	return nil
}

func elCommentBody(key string, i int) string {
	return fmt.Sprintf("Comment %d on the spec: see `code %d`, [the plan](https://example.test/plan/%d) and dispatch://%s/spec. "+
		"**Bold** and _emphasis_ beside %s.\n\n```\nfenced %d\n```\n", i, i, i, key, key, i)
}

func (r *elRun) routeDocument(ctx context.Context, size, n int) error {
	text, err := elGenerate(size)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("routes-%d", size)
	issue := r.request(ctx, http.MethodPost, "/api/v1/issues", "", map[string]any{
		"project": r.project, "title": "Engine limits " + name, "spec": text,
		"force": true, "actor": sessionActor(elRouteSession),
	}, nil)
	var made struct {
		Key        string `json:"key"`
		ArtifactID string `json:"primary_artifact_id"`
	}
	if issue.status/100 != 2 || json.Unmarshal(issue.body, &made) != nil || made.Key == "" || made.ArtifactID == "" {
		return fmt.Errorf("create the issue of %s: %s", name, issue)
	}
	doc := elDocument{Name: name, Bytes: len(text), SHA256: sha256Hex([]byte(text)), Issue: made.Key, ID: made.ArtifactID}
	r.file.Documents = append(r.file.Documents, doc)
	r.lg.Printf("%s: %d bytes on %s (%s)", name, len(text), made.Key, made.ArtifactID)

	var commentID string
	for i := range elRouteComments {
		posted := r.request(ctx, http.MethodPost, "/api/v1/issues/"+made.Key+"/comments", "person-0",
			map[string]any{"body": elCommentBody(made.Key, i)}, nil)
		var comment struct {
			ID string `json:"id"`
		}
		if posted.status/100 != 2 || json.Unmarshal(posted.body, &comment) != nil || comment.ID == "" {
			return fmt.Errorf("seed comment %d of %s: %s", i, name, posted)
		}
		if commentID == "" {
			commentID = comment.ID
		}
	}
	asked := r.request(ctx, http.MethodPost, "/api/v1/issues/"+made.Key+"/asks", "", map[string]any{
		"question": "Ship the **engine** change described in dispatch://" + made.Key + "/spec?",
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
		"actor":    sessionActor(elRouteSession),
	}, nil)
	var ask struct {
		ID       string          `json:"id"`
		EditedAt json.RawMessage `json:"edited_at"`
	}
	if asked.status/100 != 2 || json.Unmarshal(asked.body, &ask) != nil || ask.ID == "" {
		return fmt.Errorf("seed the ask of %s: %s", name, asked)
	}
	if len(ask.EditedAt) == 0 {
		ask.EditedAt = json.RawMessage("null")
	}
	answered := r.request(ctx, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", "person-0", map[string]any{
		"selected": []string{"Ship"}, "text": "Ship it; the `engine` path is measured.", "expected_edited_at": ask.EditedAt,
	}, nil)
	if answered.status/100 != 2 {
		return fmt.Errorf("answer the ask of %s: %s", name, answered)
	}

	trees := map[string]string{"Dispatch-Trees": "1"}
	get := func(path, person string, headers map[string]string) func(context.Context, int) elAnswer {
		return func(ctx context.Context, _ int) elAnswer {
			return r.request(ctx, http.MethodGet, path, person, nil, headers)
		}
	}
	questions := func(kind, id string) string {
		return "/api/v1/references/questions?kind=" + kind + "&id=" + id
	}
	issuePath := "/api/v1/issues/" + made.Key
	specRef := url.QueryEscape("dispatch://" + made.Key + "/spec")
	routes := []elRoute{
		{"GET /api/v1/references/questions", "kind=artifact", get(questions("artifact", doc.ID), "person-0", trees)},
		{"GET /api/v1/references/questions", "kind=comment", get(questions("comment", commentID), "person-0", trees)},
		{"GET /api/v1/agents/{session_id}/answers", "", get("/api/v1/agents/"+elRouteSession+"/answers", "", nil)},
		{"GET /api/v1/issues/{key}/comments", "Dispatch-Trees", get(issuePath+"/comments", "person-0", trees)},
		{"GET /api/v1/issues/{key}/summary", "", get(issuePath+"/summary", "", nil)},
		{"GET /api/v1/asks/{id}", "Dispatch-Trees", get("/api/v1/asks/"+ask.ID, "person-0", trees)},
		{"GET /api/v1/references", "from the spec", get("/api/v1/references?from="+specRef, "person-0", trees)},
		{"GET /api/v1/issues/{key}", "Dispatch-Trees", get(issuePath, "person-0", trees)},
		{"GET /api/v1/comments/{id}", "Dispatch-Trees", get("/api/v1/comments/"+commentID, "person-0", trees)},
		{"GET /api/v1/issues/{key}/events", "Dispatch-Trees", get(issuePath+"/events", "person-0", trees)},
		{"GET /api/v1/whoami", "", get("/api/v1/whoami", "", nil)},
		{"GET /api/v1/artifacts/{id}/text", "", get("/api/v1/artifacts/"+doc.ID+"/text", "", nil)},
		{"POST /api/v1/markdown/round-trip", "a comment body", func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, http.MethodPost, "/api/v1/markdown/round-trip", "", map[string]any{"markdown": elCommentBody(made.Key, i)}, nil)
		}},
		{"POST /api/v1/issues/{key}/comments", "a new comment", func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, http.MethodPost, issuePath+"/comments", "person-0",
				map[string]any{"body": elCommentBody(made.Key, elRouteComments+i)}, nil)
		}},
	}
	for _, route := range routes {
		r.routeCost(ctx, doc, route, n)
	}
	// A browser polls the question map with the tag of its last answer, which a map nobody wrote
	// since answers 304 with no body.
	tagged := r.request(ctx, http.MethodGet, questions("artifact", doc.ID), "person-0", nil, trees)
	if tagged.etag != "" {
		match := map[string]string{"Dispatch-Trees": "1", "If-None-Match": tagged.etag}
		r.routeCost(ctx, doc, elRoute{"GET /api/v1/references/questions", "kind=artifact, If-None-Match", get(questions("artifact", doc.ID), "person-0", match)}, n)
	} else {
		r.lg.Printf("%s: the question map answered %d with no ETag, so its 304 is not driven", name, tagged.status)
	}
	return nil
}

// routeCost measures route's first request alone, then its batch of n.
func (r *elRun) routeCost(ctx context.Context, doc elDocument, route elRoute, n int) {
	label := route.route
	if route.variant != "" {
		label += " (" + route.variant + ")"
	}
	first := r.measure(ctx, label+", first", doc, 0, func(ctx context.Context) elAnswer { return route.send(ctx, 0) })
	r.quiet()
	before, okBefore := r.ticks()
	cost := elRouteCost{Route: route.route, Variant: route.variant, Doc: doc.Name, Bytes: doc.Bytes, N: n,
		Statuses: map[string]int{}, First: first}
	elapsed := make([]float64, 0, n)
	for i := 1; i <= n; i++ {
		answer := route.send(ctx, i)
		elapsed = append(elapsed, float64(answer.elapsed)/1e6)
		cost.Statuses[elAnswerLabel(answer.status, answer.code, answer.err)]++
	}
	quietAt, okQuiet := r.quiet()
	slices.Sort(elapsed)
	cost.ElapsedP50, cost.ElapsedP95 = elRank(elapsed, 50), elRank(elapsed, 95)
	if okBefore && okQuiet {
		perRequest := (quietAt - before) * 1000 / clkTck / float64(n)
		cost.CPUPerRequestMs = &perRequest
	}
	r.file.Routes = append(r.file.Routes, cost)
	r.lg.Printf("%s on %s: %d requests, p50 %.0f ms, p95 %.0f ms, CPU %s ms per request", label, doc.Name, n,
		cost.ElapsedP50, cost.ElapsedP95, elFloat(cost.CPUPerRequestMs))
}

func elAnswerLabel(status int, code string, err error) string {
	if err != nil && status == 0 {
		return "no answer"
	}
	label := strconv.Itoa(status)
	if code != "" {
		label += " " + code
	}
	return label
}

func elRoutesMarkdown(b *strings.Builder, routes []elRouteCost) {
	b.WriteString("\n## CPU per request by route\n\n")
	b.WriteString("| route | variant | document | bytes | n | answers | p50 ms | p95 ms | CPU ms per request, to quiet | first ms | first CPU to quiet ms |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, c := range routes {
		var answers []string
		for label, count := range c.Statuses {
			answers = append(answers, fmt.Sprintf("%s ×%d", label, count))
		}
		slices.Sort(answers)
		perRequest := "-"
		if c.CPUPerRequestMs != nil {
			perRequest = strconv.FormatFloat(*c.CPUPerRequestMs, 'f', 2, 64)
		}
		fmt.Fprintf(b, "| %s | %s | %s | %d | %d | %s | %.1f | %.1f | %s | %.0f | %s |\n", c.Route, c.Variant, c.Doc, c.Bytes, c.N,
			strings.Join(answers, ", "), c.ElapsedP50, c.ElapsedP95, perRequest, c.First.ElapsedMs, elFloat(c.First.CPUToQuietMs))
	}
}
