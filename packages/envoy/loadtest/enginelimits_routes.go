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
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
)

// elRouteComments is how many comments the route drive writes on its issue before it reads: a busy
// thread, each body with a code span, a link, a reference and a fenced block.
const elRouteComments = 20

// elRouteSession is the agent session that asks the route drive's question, whose answers its
// answer poll reads.
const elRouteSession = "ses-engine-limits"

const elRouteVerification = ":::check{#engine-limits surface=\"cli\" run=\"loadgen engine-limits\" negative_control=\"Stop Dispatch before the request.\"}\n" +
	"The server reads the generated document.\n:::\n"

const elRouteCommit = "0123456789abcdef0123456789abcdef01234567"

// liveOpen opens the page's live socket as person, subscribes to the event feed and waits for the
// feed to start, as a dashboard tab does on load.
func (r *elRun) liveOpen(ctx context.Context, person string) elAnswer {
	target, err := liveSocketURL(r.base)
	if err != nil {
		return elAnswer{err: err}
	}
	started := time.Now()
	dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, resp, err := dialer.DialContext(ctx, target, http.Header{"X-Dispatch-User": {person}})
	if err != nil {
		answer := elAnswer{err: err, elapsed: time.Since(started)}
		if resp != nil {
			answer.status = resp.StatusCode
			_ = resp.Body.Close()
		}
		return answer
	}
	defer conn.Close()
	opened := elAnswer{status: http.StatusSwitchingProtocols}
	if err := conn.WriteJSON(liveSubscribe(0)); err != nil {
		opened.code, opened.err, opened.elapsed = "SUBSCRIBE_FAILED", err, time.Since(started)
		return opened
	}
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			opened.code, opened.err, opened.elapsed = "NO_EVENTS_START", err, time.Since(started)
			return opened
		}
		var message liveMessage
		if json.Unmarshal(data, &message) == nil && message.Sub == liveSub && message.Type == "events_start" {
			opened.elapsed = time.Since(started)
			return opened
		}
	}
}

// elRouteCost is one route driven on one seeded issue: one first request, then repeats batches of
// n requests sent one after another, each batch with Dispatch's CPU from quiet before its first
// request to quiet after its last, divided by n, so work a request leaves behind its answer is
// counted too. A periodic background pass (the block index's, every 30 s) that lands in a batch
// adds its CPU and its engine calls to that batch alone, so the route's own figure is the least
// batch's; Batches keeps each batch's figures and the median stands beside the least.
type elRouteCost struct {
	Route   string `json:"route"`
	Variant string `json:"variant,omitempty"`
	Doc     string `json:"doc"`
	Bytes   int    `json:"bytes"`
	// N is the requests of each batch; Statuses covers every batch. Failures counts the requests,
	// the first among them, not answered as asked (elRouteAnswered), and the elapsed percentiles
	// read the others alone, so a refusal never reads as a fast request.
	N          int            `json:"n"`
	Repeats    int            `json:"repeats"`
	Statuses   map[string]int `json:"statuses"`
	Failures   int            `json:"failures"`
	ElapsedP50 float64        `json:"elapsed_ms_p50"`
	ElapsedP95 float64        `json:"elapsed_ms_p95"`
	// CPUPerRequestMs and CPUPerRequestMedianMs are the least and the median of the batches' CPU
	// per request, over the batches that reached quiet within elQuietMax; null where none did.
	CPUPerRequestMs       *float64 `json:"cpu_ms_per_request"`
	CPUPerRequestMedianMs *float64 `json:"cpu_ms_per_request_median"`
	// FirstEngineCalls is the rise of Dispatch's engine call count
	// (envoy_dispatch_markdown_engine_calls) across the first request, EngineCallsPerRequest the
	// least batch's rise divided by n, a route's own calls being in every batch, and EngineCalls
	// each request's rise, every batch in order; null where /metrics holds no sample of it, as a
	// build with no engine (B) writes none.
	FirstEngineCalls      *float64       `json:"first_engine_calls"`
	EngineCallsPerRequest *float64       `json:"engine_calls_per_request"`
	EngineCalls           []*float64     `json:"engine_calls"`
	Batches               []elRouteBatch `json:"batches"`
	First                 elRecord       `json:"first"`
}

// elRouteBatch is one batch of a route's n requests: its CPU per request to quiet and its engine
// calls per request, each null where it was not read.
type elRouteBatch struct {
	CPUPerRequestMs       *float64 `json:"cpu_ms_per_request"`
	EngineCallsPerRequest *float64 `json:"engine_calls_per_request"`
}

// elRoute is one request the route drive sends: send makes the i-th request, 0 for the first
// request, which is measured alone, and the batches' requests numbered on from 1 across every
// batch, so a write that needs a fresh fixture per request gets one in each batch.
type elRoute struct {
	route, variant string
	send           func(ctx context.Context, i int) elAnswer
}

// elRouteAnyAnswer are the routes whose answer is what they measure, whatever it is: a path no
// route serves, and one this build does not serve.
var elRouteAnyAnswer = map[string]bool{"GET unmatched": true, "GET /api/v1/settings/repo-projects": true}

// elRouteAnswered is whether a route's request was answered as asked: 2xx, a socket's 101, or the
// 304 of a tagged poll; or any answer at all for a route of elRouteAnyAnswer.
func elRouteAnswered(route string, status int, err error) bool {
	if err != nil {
		return false
	}
	return elRouteAnyAnswer[route] || status/100 == 2 || status == http.StatusSwitchingProtocols || status == http.StatusNotModified
}

// elRouteText is a text the route drive sends in place of its route document, which a JSON body
// or a handoff cannot carry whole: its bytes, and those of the request body that carried it.
type elRouteText struct {
	Doc       string `json:"doc"`
	Use       string `json:"use"`
	TextBytes int    `json:"text_bytes"`
	BodyBytes int    `json:"body_bytes"`
}

// elRouteDoc is doc as the row of route names it: with the bytes of the cut text route carries in
// place of doc's (cut, by route), else doc's own.
func elRouteDoc(doc elDocument, route string, cut map[string]int) elDocument {
	if bytes, ok := cut[route]; ok {
		doc.Bytes = bytes
	}
	return doc
}

// routes seeds one issue for each of sizes, its spec a generated document of that size, and times
// repeats batches of n requests of each read the engine-call census found, the Markdown round trip
// and a new comment, then repeats batches of writeN of each other write of production's busiest
// hour.
func (r *elRun) routes(ctx context.Context, sizes []int, n, writeN, repeats int) error {
	for _, size := range sizes {
		if err := r.routeDocument(ctx, size, n, writeN, repeats); err != nil {
			return err
		}
	}
	return nil
}

func elCommentBody(key string, i int) string {
	return fmt.Sprintf("Comment %d on the spec: see `code %d`, [the plan](https://example.test/plan/%d) and dispatch://%s/spec. "+
		"**Bold** and _emphasis_ beside %s.\n\n```\nfenced %d\n```\n", i, i, i, key, key, i)
}

func (r *elRun) routeUpload(ctx context.Context, owner, name, content string) (string, string, error) {
	answer := r.request(ctx, http.MethodPost, owner+"/artifacts", "", map[string]any{
		"name": name, "content": content, "actor": sessionActor(elRouteSession),
	}, nil)
	var uploaded struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if answer.status/100 != 2 || json.Unmarshal(answer.body, &uploaded) != nil || uploaded.Artifact.ID == "" || uploaded.Artifact.Slug == "" {
		return "", "", fmt.Errorf("upload %s to %s: %s", name, owner, answer)
	}
	return uploaded.Artifact.ID, uploaded.Artifact.Slug, nil
}

// fitJSON is the generated text of at most size bytes, the longest a few tries find, whose JSON
// request body(text) fits contracts.JSONRequestMaxBytes, the most Dispatch reads of a JSON body
// with no limit of its own: a new issue's spec and a priority's description among them, where a
// mebibyte of text with its escapes and the other fields does not fit. It records the text's
// bytes and its body's for doc and use, apart from doc's own size (RouteTexts).
func (r *elRun) fitJSON(doc elDocument, use string, size int, body func(text string) any) (string, error) {
	want := size
	for range 4 {
		text, err := elGenerate(want, 0)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(body(text))
		if err != nil {
			return "", err
		}
		if len(encoded) <= contracts.JSONRequestMaxBytes {
			r.routeText(doc, use, text, len(encoded))
			return text, nil
		}
		want -= len(encoded) - contracts.JSONRequestMaxBytes
	}
	return "", fmt.Errorf("no generated text of at most %d bytes fits a JSON body of %d bytes", size, contracts.JSONRequestMaxBytes)
}

// routeText records text, which the route drive sends as use in a body of bodyBytes in place of
// doc's text, with its own bytes (RouteTexts).
func (r *elRun) routeText(doc elDocument, use, text string, bodyBytes int) {
	r.file.RouteTexts = append(r.file.RouteTexts, elRouteText{Doc: doc.Name, Use: use, TextBytes: len(text), BodyBytes: bodyBytes})
	r.lg.Printf("%s: the %s is %d bytes, in a request body of %d", doc.Name, use, len(text), bodyBytes)
}

// routeDocument seeds one issue whose spec is a generated document of exactly size bytes, uploaded
// over the issue's small first spec, since a new issue's JSON body cannot carry a document at the
// document limit; then the issue's fixtures, and it measures each route (routes).
func (r *elRun) routeDocument(ctx context.Context, size, n, writeN, repeats int) error {
	text, err := elGenerate(size, 0)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("routes-%d", size)
	issue := r.request(ctx, http.MethodPost, "/api/v1/issues", "", map[string]any{
		"project": r.project, "title": "Engine limits " + name, "spec": "# Engine limits\n\n" + revisionToken(0) + "\n",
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
	_, token, err := r.text(ctx, doc.ID)
	if err != nil {
		return err
	}
	uploaded := r.replaceSpec(ctx, doc, text, token)
	var first struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if uploaded.status/100 != 2 || json.Unmarshal(uploaded.body, &first) != nil || first.Version.Number == 0 {
		return fmt.Errorf("upload the %d-byte spec of %s: %s", len(text), name, uploaded)
	}
	r.file.Documents = append(r.file.Documents, doc)
	r.lg.Printf("%s: %d bytes on %s (%s), version %d", name, len(text), made.Key, made.ArtifactID, first.Version.Number)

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

	issuePath := "/api/v1/issues/" + made.Key
	// The results and coverage reads parse the issue's verification document, and a result of its
	// check gives the results read a row to answer.
	if _, _, err := r.routeUpload(ctx, issuePath, "verification.md", elRouteVerification); err != nil {
		return err
	}
	result := r.request(ctx, http.MethodPost, issuePath+"/results", "", map[string]any{
		"check": "engine-limits", "verdict": "pass", "commit": elRouteCommit,
		"negative_control": "Stopped Dispatch before the request, and the drive failed.", "actor": sessionActor(elRouteSession),
	}, nil)
	if result.status/100 != 2 {
		return fmt.Errorf("seed the result of %s: %s", name, result)
	}
	guideID, guideSlug, err := r.routeUpload(ctx, "/api/v1/projects/"+r.project, "engine-limits-"+name+".md", text)
	if err != nil {
		return err
	}
	description, err := r.fitJSON(doc, "priority description", size, func(text string) any {
		return map[string]any{"id": "engine-limits-" + name, "title": "Engine limits " + name, "description": text}
	})
	if err != nil {
		return err
	}
	priority := r.request(ctx, http.MethodPost, "/api/v1/priorities", "person-0", map[string]any{
		"id": "engine-limits-" + name, "title": "Engine limits " + name, "description": description,
	}, nil)
	if priority.status/100 != 2 {
		return fmt.Errorf("seed the priority of %s: %s", name, priority)
	}
	// A handoff body is one JSON object of at most contracts.DispatchHandoffBodyMax bytes, so the
	// generated text rides in it as a string, cut to leave room for its escapes.
	handoffNote, err := elGenerate(min(size, contracts.DispatchHandoffBodyMax*9/10), 0)
	if err != nil {
		return err
	}
	handoffBody, err := json.Marshal(map[string]string{"note": handoffNote})
	if err != nil {
		return err
	}
	if len(handoffBody) > contracts.DispatchHandoffBodyMax {
		return fmt.Errorf("the handoff of %s is %d bytes, over the %d-byte limit", name, len(handoffBody), contracts.DispatchHandoffBodyMax)
	}
	handoffRequest, err := json.Marshal(map[string]any{"body": string(handoffBody), "actor": sessionActor(elRouteSession)})
	if err != nil {
		return err
	}
	handoff := r.request(ctx, http.MethodPost, issuePath+"/handoffs/implement", "", json.RawMessage(handoffRequest), nil)
	var handed struct {
		ID string `json:"id"`
	}
	if handoff.status/100 != 2 || json.Unmarshal(handoff.body, &handed) != nil || handed.ID == "" {
		return fmt.Errorf("seed the handoff of %s: %s", name, handoff)
	}
	r.routeText(doc, "handoff note", handoffNote, len(handoffRequest))
	cut := map[string]int{"GET /api/v1/priorities": len(description), "GET /api/v1/handoffs/{id}": len(handoffNote),
		"GET /api/v1/issues/{key}/handoffs/{phase}/latest": len(handoffNote)}
	edited := r.request(ctx, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/edits", "", map[string]any{
		"ops":   []map[string]any{{"op": "replace", "find": revisionToken(0), "with": revisionToken(1)}},
		"actor": sessionActor(elRouteSession),
	}, nil)
	if edited.status/100 != 2 {
		return fmt.Errorf("seed the second rendering of %s: %s", name, edited)
	}
	snapshot := r.request(ctx, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/versions", "", map[string]any{
		"summary": "engine-limits route version", "actor": sessionActor(elRouteSession),
	}, nil)
	var version struct {
		Number int `json:"number"`
	}
	if snapshot.status/100 != 2 || json.Unmarshal(snapshot.body, &version) != nil || version.Number <= first.Version.Number {
		return fmt.Errorf("seed the second version of %s: %s", name, snapshot)
	}
	spec := r.request(ctx, http.MethodGet, "/api/v1/artifacts/"+doc.ID, "", nil, nil)
	var artifact struct {
		Slug string `json:"slug"`
	}
	if spec.status != http.StatusOK || json.Unmarshal(spec.body, &artifact) != nil || artifact.Slug == "" {
		return fmt.Errorf("read the slug of %s: %s", name, spec)
	}
	issueMessage := r.request(ctx, http.MethodPost, issuePath+"/messages", "person-0", map[string]any{"body": elCommentBody(made.Key, 0)}, nil)
	directMessage := r.request(ctx, http.MethodPost, "/api/v1/agents/"+elRouteSession+"/messages", "person-0", map[string]any{
		"body": elCommentBody(made.Key, 0), "delivery": "aside",
	}, nil)
	var issueSent, directSent struct {
		ID string `json:"id"`
	}
	if issueMessage.status/100 != 2 || json.Unmarshal(issueMessage.body, &issueSent) != nil || issueSent.ID == "" {
		return fmt.Errorf("seed the issue message of %s: %s", name, issueMessage)
	}
	if directMessage.status/100 != 2 || json.Unmarshal(directMessage.body, &directSent) != nil || directSent.ID == "" {
		return fmt.Errorf("seed the agent message of %s: %s", name, directMessage)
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
		{"GET /api/v1/issues/{key}/coverage", "", get(issuePath+"/coverage", "", nil)},
		{"GET /api/v1/artifacts/{id}/versions/{number}", "Dispatch-Trees", get("/api/v1/artifacts/"+doc.ID+"/versions/"+strconv.Itoa(first.Version.Number), "person-0", trees)},
		{"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}", "Dispatch-Trees", get(issuePath+"/artifacts/"+artifact.Slug+"/versions/"+strconv.Itoa(version.Number), "person-0", trees)},
		{"GET /api/v1/priorities", "Dispatch-Trees", get("/api/v1/priorities", "person-0", trees)},
		{"GET /api/v1/search", "q=engine", get("/api/v1/search?q=engine", "person-0", trees)},
		{"GET /api/v1/artifacts/{id}/blocks", "", get("/api/v1/artifacts/"+doc.ID+"/blocks", "", nil)},
		{"GET /api/v1/issues/{key}/results", "", get(issuePath+"/results", "", nil)},
		{"GET /api/v1/handoffs/{id}", "Dispatch-Trees", get("/api/v1/handoffs/"+handed.ID, "person-0", trees)},
		{"GET /api/v1/search/results", "q=engine", get("/api/v1/search/results?q=engine", "person-0", trees)},
		{"GET /api/v1/projects/{key}/artifacts/{slug}/blocks", "", get("/api/v1/projects/"+r.project+"/artifacts/"+guideSlug+"/blocks", "", nil)},
		{"GET /api/v1/schema/blocks", "", get("/api/v1/schema/blocks", "", nil)},
		{"GET /api/v1/artifacts/{id}/changes", "from the upload to the latest", get("/api/v1/artifacts/"+doc.ID+"/changes?from="+strconv.Itoa(first.Version.Number)+"&to="+strconv.Itoa(version.Number), "", nil)},
		{"GET /api/v1/me/replies", "Dispatch-Trees", get("/api/v1/me/replies", "person-0", trees)},
		{"GET /api/v1/inbox", "Dispatch-Trees", get("/api/v1/inbox", "person-0", trees)},
		{"GET /api/v1/issues/{key}/asks", "Dispatch-Trees", get(issuePath+"/asks", "person-0", trees)},
		{"GET /api/v1/issues/{key}/messages", "Dispatch-Trees", get(issuePath+"/messages", "person-0", trees)},
		{"GET /api/v1/issues/{key}/artifacts/{slug}/text", "", get(issuePath+"/artifacts/"+artifact.Slug+"/text", "", nil)},
		{"GET /api/v1/issues/{key}/decisions", "Dispatch-Trees", get(issuePath+"/decisions", "person-0", trees)},
		{"GET /api/v1/issues/{key}/handoffs/{phase}/latest", "Dispatch-Trees", get(issuePath+"/handoffs/implement/latest", "person-0", trees)},
		{"GET /api/v1/issues/{key}/messages/{id}", "Dispatch-Trees", get(issuePath+"/messages/"+issueSent.ID, "person-0", trees)},
		{"GET /api/v1/messages/{id}", "Dispatch-Trees", get("/api/v1/messages/"+directSent.ID, "person-0", trees)},
		{"GET /api/v1/agents/{session_id}/messages", "Dispatch-Trees", get("/api/v1/agents/"+elRouteSession+"/messages", "person-0", trees)},
		{"GET /api/v1/projects/{key}/artifacts/{slug}/text", "", get("/api/v1/projects/"+r.project+"/artifacts/"+guideSlug+"/text", "", nil)},
		{"GET /auth/whoami", "", get("/auth/whoami", "person-0", nil)},
		{"GET unmatched", "a path no route serves", get("/api/v1/engine-limits/unmatched", "person-0", nil)},
		{"GET /api/v1/settings/repo-projects", "a route this build does not serve", get("/api/v1/settings/repo-projects", "person-0", nil)},
		{"GET /ws/live", "events subscription start", func(ctx context.Context, _ int) elAnswer { return r.liveOpen(ctx, "person-0") }},
		{"POST /api/v1/markdown/round-trip", "a comment body", func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, http.MethodPost, "/api/v1/markdown/round-trip", "", map[string]any{"markdown": elCommentBody(made.Key, i)}, nil)
		}},
		{"POST /api/v1/issues/{key}/comments", "a new comment", func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, http.MethodPost, issuePath+"/comments", "person-0",
				map[string]any{"body": elCommentBody(made.Key, elRouteComments+i)}, nil)
		}},
	}
	for _, route := range routes {
		r.routeCost(ctx, elRouteDoc(doc, route.route, cut), route, n, repeats)
	}
	// A browser polls the question map with the tag of its last answer, which a map nobody wrote
	// since answers 304 with no body.
	tagged := r.request(ctx, http.MethodGet, questions("artifact", doc.ID), "person-0", nil, trees)
	if tagged.etag != "" {
		match := map[string]string{"Dispatch-Trees": "1", "If-None-Match": tagged.etag}
		r.routeCost(ctx, doc, elRoute{"GET /api/v1/references/questions", "kind=artifact, If-None-Match", get(questions("artifact", doc.ID), "person-0", match)}, n, repeats)
	} else {
		r.lg.Printf("%s: the question map answered %d with no ETag, so its 304 is not driven", name, tagged.status)
	}
	// The longest child title the writes send stands in for each, so every child's body fits.
	childSpec, err := r.fitJSON(doc, "child issue spec", size, func(text string) any {
		return map[string]any{"project": r.project, "title": fmt.Sprintf("Engine limits %s child %d", doc.Name, writeN*repeats+1),
			"spec": text, "force": true, "actor": sessionActor(elRouteSession)}
	})
	if err != nil {
		return err
	}
	return r.routeWrites(ctx, doc, text, childSpec, commentID, directSent.ID, guideID, writeN, repeats)
}

// routeCost measures route's first request alone, then its repeats batches of n.
func (r *elRun) routeCost(ctx context.Context, doc elDocument, route elRoute, n, repeats int) {
	label := route.route
	if route.variant != "" {
		label += " (" + route.variant + ")"
	}
	r.quiet()
	firstCalls, okFirst := r.engineCalls(ctx)
	first := r.measure(ctx, label+", first", doc, 0, func(ctx context.Context) elAnswer { return route.send(ctx, 0) })
	cost := elRouteCost{Route: route.route, Variant: route.variant, Doc: doc.Name, Bytes: doc.Bytes, N: n, Repeats: repeats,
		Statuses: map[string]int{}, First: first}
	if first.Note != "" || !elRouteAnswered(route.route, first.Status, nil) {
		cost.Failures++
	}
	elapsed := make([]float64, 0, n*repeats)
	var cpus, calls []*float64
	for batch := range repeats {
		failuresBefore := cost.Failures
		before, okBefore := r.ticks()
		beforeCalls, okBeforeCalls := r.engineCalls(ctx)
		if batch == 0 && okFirst && okBeforeCalls {
			rise := beforeCalls - firstCalls
			cost.FirstEngineCalls = &rise
		}
		previousCalls, previousOK := beforeCalls, okBeforeCalls
		for j := 1; j <= n; j++ {
			answer := route.send(ctx, batch*n+j)
			cost.Statuses[elAnswerLabel(answer.status, answer.code, answer.err)]++
			if elRouteAnswered(route.route, answer.status, answer.err) {
				elapsed = append(elapsed, float64(answer.elapsed)/1e6)
			} else {
				cost.Failures++
			}
			currentCalls, currentOK := r.engineCalls(ctx)
			var rise *float64
			if previousOK && currentOK {
				count := currentCalls - previousCalls
				rise = &count
			}
			cost.EngineCalls = append(cost.EngineCalls, rise)
			previousCalls, previousOK = currentCalls, currentOK
		}
		quietAt, okQuiet := r.quiet()
		afterCalls, okAfterCalls := r.engineCalls(ctx)
		var b elRouteBatch
		if okBefore && okQuiet && cost.Failures == failuresBefore {
			perRequest := (quietAt - before) * 1000 / clkTck / float64(n)
			b.CPUPerRequestMs = &perRequest
		}
		if okBeforeCalls && okAfterCalls {
			perRequest := (afterCalls - beforeCalls) / float64(n)
			b.EngineCallsPerRequest = &perRequest
		}
		cost.Batches = append(cost.Batches, b)
		cpus, calls = append(cpus, b.CPUPerRequestMs), append(calls, b.EngineCallsPerRequest)
	}
	slices.Sort(elapsed)
	cost.ElapsedP50, cost.ElapsedP95 = elRank(elapsed, 50), elRank(elapsed, 95)
	cost.CPUPerRequestMs, cost.CPUPerRequestMedianMs = elLeastAndMedian(cpus)
	cost.EngineCallsPerRequest, _ = elLeastAndMedian(calls)
	r.file.Routes = append(r.file.Routes, cost)
	r.lg.Printf("%s on %s (%d bytes): %d batches of %d requests, %d failed, p50 %.0f ms, p95 %.0f ms, CPU %s ms (median %s, batches %s) and %s engine calls per request",
		label, doc.Name, doc.Bytes, repeats, n, cost.Failures, cost.ElapsedP50, cost.ElapsedP95, elFloat(cost.CPUPerRequestMs), elFloat(cost.CPUPerRequestMedianMs),
		elBatchCPUs(cost.Batches), elCalls(cost.EngineCallsPerRequest))
}

// elLeastAndMedian is the least and the nearest-rank median of the values that were read; both
// null where none was.
func elLeastAndMedian(values []*float64) (*float64, *float64) {
	var read []float64
	for _, v := range values {
		if v != nil {
			read = append(read, *v)
		}
	}
	if len(read) == 0 {
		return nil, nil
	}
	slices.Sort(read)
	least, median := read[0], elRank(read, 50)
	return &least, &median
}

func elBatchCPUs(batches []elRouteBatch) string {
	cells := make([]string, 0, len(batches))
	for _, b := range batches {
		if b.CPUPerRequestMs == nil {
			cells = append(cells, "-")
			continue
		}
		cells = append(cells, strconv.FormatFloat(*b.CPUPerRequestMs, 'f', 2, 64))
	}
	return strings.Join(cells, ", ")
}

func (r *elRun) engineCalls(ctx context.Context) (float64, bool) {
	body, err := getOK(ctx, shortClient, r.base+"/metrics")
	if err != nil {
		r.lg.Printf("read the engine call count: %v", err)
		return 0, false
	}
	defer body.Close()
	series, err := parseMetrics(body, elEngineCallsMetric)
	if err != nil {
		r.lg.Printf("read the engine call count: %v", err)
		return 0, false
	}
	calls, ok := series[elEngineCallsMetric]
	return calls, ok
}

// elEngineCallsMetric is the engine call count Dispatch serves on /metrics
// (internal/dispatch/api/markdown_engine_calls.go).
const elEngineCallsMetric = "envoy_dispatch_markdown_engine_calls"

func elCalls(v *float64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 'f', 2, 64)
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

func elRoutesMarkdown(b *strings.Builder, routes []elRouteCost, texts []elRouteText) {
	b.WriteString("\n## CPU per request by route\n\n")
	b.WriteString("Each route runs repeats batches of n requests; its CPU and engine calls per request are the least batch's, beside the median and every batch's CPU. A request not answered as asked is a failure, out of the times, and its batch gives no CPU.\n\n")
	b.WriteString("| route | variant | document | bytes | n | repeats | answers | failures | p50 ms | p95 ms | CPU ms per request, least batch | median | each batch | engine calls per request | first ms | first CPU to quiet ms | first engine calls |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, c := range routes {
		var answers []string
		for label, count := range c.Statuses {
			answers = append(answers, fmt.Sprintf("%s ×%d", label, count))
		}
		slices.Sort(answers)
		least, median := "-", "-"
		if c.CPUPerRequestMs != nil {
			least = strconv.FormatFloat(*c.CPUPerRequestMs, 'f', 2, 64)
		}
		if c.CPUPerRequestMedianMs != nil {
			median = strconv.FormatFloat(*c.CPUPerRequestMedianMs, 'f', 2, 64)
		}
		fmt.Fprintf(b, "| %s | %s | %s | %d | %d | %d | %s | %d | %.1f | %.1f | %s | %s | %s | %s | %.0f | %s | %s |\n", c.Route, c.Variant, c.Doc, c.Bytes, c.N,
			c.Repeats, strings.Join(answers, ", "), c.Failures, c.ElapsedP50, c.ElapsedP95, least, median, elBatchCPUs(c.Batches),
			elCalls(c.EngineCallsPerRequest), c.First.ElapsedMs, elFloat(c.First.CPUToQuietMs), elCalls(c.FirstEngineCalls))
	}
	if len(texts) == 0 {
		return
	}
	b.WriteString("\nThe texts a JSON body carries are cut to its limit, so their rows' bytes are these, not the document's:\n\n")
	b.WriteString("| document | text | text bytes | JSON body bytes |\n| --- | --- | --- | --- |\n")
	for _, t := range texts {
		fmt.Fprintf(b, "| %s | %s | %d | %d |\n", t.Doc, t.Use, t.TextBytes, t.BodyBytes)
	}
}
