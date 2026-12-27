package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
)

//go:embed testdata/map-page-seed.json
var pageGraphJSON []byte

const (
	pageGraphSchema    = 1
	pageTraceSchema    = 1
	pageScenarioSchema = 1

	pageScenarioClientCount   = 10
	pageScenarioOpeningCount  = 30
	pageScenarioFirstOpeningS = 30
	pageScenarioOpeningEveryS = 60

	pageQuestionMapPath = "/api/v1/references/questions"

	pageAssetsPrefix = "/assets/"
)

const (
	pageSkipAsset  = "asset"
	pageSkipSocket = "socket"
	pageSkipAuth   = "auth"
	pageSkipNotAPI = "not_api"
	pageSkipCache  = "cache"
)

const (
	pageActorMe     = "me"
	pageActorWriter = "writer"
)

var pageActorIDs = []string{pageActorMe, pageActorWriter}

var pageSourceKinds = []string{"artifact", "ask", "comment", "message"}

var pageIDToken = regexp.MustCompile(`(?i:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})|\b[A-Z][A-Z0-9]*-[0-9]+\b`)

var pagePlaceholder = regexp.MustCompile(`\{([^{}]*)\}`)

var (
	pageHex40 = regexp.MustCompile(`^[0-9a-f]{40}$`)
	pageHex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type pageGraph struct {
	Schema    int                 `json:"schema"`
	Source    string              `json:"source"`
	Project   pageGraphProject    `json:"project"`
	Issue     pageGraphIssue      `json:"issue"`
	Documents []pageGraphDocument `json:"documents"`
	Writes    []pageGraphWrite    `json:"writes"`
}

type pageGraphProject struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

type pageGraphIssue struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type pageGraphDocument struct {
	ID      string   `json:"id"`
	Role    string   `json:"role"`
	Name    string   `json:"name,omitempty"`
	Content string   `json:"content"`
	Blocks  []string `json:"blocks"`
}

type pageGraphWrite struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"`
	Anchor   *pageGraphAnchor  `json:"anchor,omitempty"`
	Body     string            `json:"body,omitempty"`
	Question string            `json:"question,omitempty"`
	Binds    *pageGraphBinding `json:"binds,omitempty"`
}

type pageGraphAnchor struct {
	Document string `json:"document"`
	Quote    string `json:"quote"`
}

type pageGraphBinding struct {
	Document string `json:"document"`
	Block    string `json:"block"`
}

func parsePageGraph(b []byte) (pageGraph, error) {
	var head struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return pageGraph{}, fmt.Errorf("page graph: %w", err)
	}
	if head.Schema != pageGraphSchema {
		return pageGraph{}, fmt.Errorf("page graph: schema %d, want %d", head.Schema, pageGraphSchema)
	}
	var g pageGraph
	if err := decodeStrictJSON(b, &g); err != nil {
		return pageGraph{}, fmt.Errorf("page graph: %w", err)
	}
	if err := g.check(); err != nil {
		return pageGraph{}, fmt.Errorf("page graph: %w", err)
	}
	return g, nil
}

func (g pageGraph) check() error {
	if g.Source == "" || g.Project.Key == "" || g.Project.Name == "" || g.Issue.ID == "" || g.Issue.Title == "" {
		return errors.New("source, project.key, project.name, issue.id and issue.title are each required")
	}
	seen := map[string]bool{}
	name := func(id, what string) error {
		if id == "" || strings.ContainsAny(id, "{}") {
			return fmt.Errorf("%s has id %q, want a non-empty id without braces", what, id)
		}
		if slices.Contains(pageActorIDs, id) {
			return fmt.Errorf("%s has id %s, which names a trace's actor, not an object of the graph", what, id)
		}
		if seen[id] {
			return fmt.Errorf("id %s names two objects", id)
		}
		seen[id] = true
		return nil
	}
	if err := name(g.Issue.ID, "the issue"); err != nil {
		return err
	}
	if len(g.Documents) == 0 || g.Documents[0].Role != "primary_spec" {
		return errors.New("documents[0] must be the issue's spec (role primary_spec)")
	}
	blocks := map[string]string{}
	for i, d := range g.Documents {
		if err := name(d.ID, fmt.Sprintf("documents[%d]", i)); err != nil {
			return err
		}
		switch {
		case i > 0 && d.Role != "artifact":
			return fmt.Errorf("document %s has role %q, want artifact (only documents[0] is the spec)", d.ID, d.Role)
		case i > 0 && d.Name == "":
			return fmt.Errorf("document %s has no name", d.ID)
		case i == 0 && d.Name != "":
			return fmt.Errorf("document %s is the spec, which takes the issue's own name, and names %q", d.ID, d.Name)
		case d.Content == "":
			return fmt.Errorf("document %s has no content", d.ID)
		}
		for _, b := range d.Blocks {
			if err := name(b, "a block of "+d.ID); err != nil {
				return err
			}
			if !strings.Contains(d.Content, ":::ask{#"+b+" ") {
				return fmt.Errorf("document %s lists block %s, which its content declares no :::ask{#%s ...} for", d.ID, b, b)
			}
			blocks[b] = d.ID
		}
	}
	bound := false
	for i, w := range g.Writes {
		if err := name(w.ID, fmt.Sprintf("writes[%d]", i)); err != nil {
			return err
		}
		switch w.Kind {
		case "comment", "message":
			if w.Body == "" || w.Question != "" {
				return fmt.Errorf("write %s is a %s, which takes body alone", w.ID, w.Kind)
			}
		case "ask":
			if w.Question == "" || w.Body != "" {
				return fmt.Errorf("write %s is an ask, which takes question alone", w.ID)
			}
		default:
			return fmt.Errorf("write %s has kind %q, want comment, ask or message", w.ID, w.Kind)
		}
		textDoc := g.Documents[0].ID
		if w.Anchor != nil {
			if w.Kind != "comment" {
				return fmt.Errorf("write %s is a %s with an anchor; only a comment is written anchored", w.ID, w.Kind)
			}
			if !slices.ContainsFunc(g.Documents, func(d pageGraphDocument) bool { return d.ID == w.Anchor.Document }) {
				return fmt.Errorf("write %s is anchored to %s, which is no document of the graph", w.ID, w.Anchor.Document)
			}
			if w.Anchor.Quote == "" {
				return fmt.Errorf("write %s is anchored with no quote", w.ID)
			}
			textDoc = w.Anchor.Document
		}
		if w.Binds == nil {
			if bound {
				return fmt.Errorf("write %s has no binds and follows a source; every source is written after the other writes and documents[1:]", w.ID)
			}
			if textDoc != g.Documents[0].ID {
				return fmt.Errorf("write %s is anchored to %s, which is written after every write without binds", w.ID, textDoc)
			}
			continue
		}
		bound = true
		if blocks[w.Binds.Block] != w.Binds.Document {
			return fmt.Errorf("write %s binds block %s of %s, which that document does not declare", w.ID, w.Binds.Block, w.Binds.Document)
		}
		if w.Binds.Document != textDoc {
			return fmt.Errorf("write %s binds %s, but its text belongs to %s", w.ID, w.Binds.Document, textDoc)
		}
		if !strings.Contains(w.Body+w.Question, "#"+w.Binds.Block) {
			return fmt.Errorf("write %s binds block %s, which its text writes no #%s for", w.ID, w.Binds.Block, w.Binds.Block)
		}
	}
	return nil
}

func (g pageGraph) syntheticIDs() []string {
	ids := []string{g.Issue.ID}
	for _, d := range g.Documents {
		ids = append(ids, d.ID)
	}
	for _, w := range g.Writes {
		ids = append(ids, w.ID)
	}
	for _, d := range g.Documents {
		ids = append(ids, d.Blocks...)
	}
	return ids
}

func (g pageGraph) isDocument(id string) bool {
	return slices.ContainsFunc(g.Documents, func(d pageGraphDocument) bool { return d.ID == id })
}

type pageTrace struct {
	Schema            int                `json:"schema"`
	Arm               string             `json:"arm"`
	Commit            string             `json:"commit"`
	Page              string             `json:"page"`
	IDs               map[string]string  `json:"ids"`
	NavigationStartMs float64            `json:"navigation_start_ms"`
	Requests          []pageTraceRequest `json:"requests"`
	Sockets           []pageTraceSocket  `json:"sockets"`
	Links             []pageTraceLink    `json:"links"`
}

type pageTraceRequest struct {
	Seq          int             `json:"seq"`
	StartMs      float64         `json:"start_ms"`
	EndMs        *float64        `json:"end_ms"`
	Method       string          `json:"method"`
	URL          string          `json:"url"`
	ResourceType string          `json:"resource_type"`
	Status       *int            `json:"status"`
	Failure      *string         `json:"failure"`
	FromCache    *bool           `json:"from_cache"`
	Document     json.RawMessage `json:"document,omitempty"`
}

type pageTraceSocket struct {
	URL     string  `json:"url"`
	StartMs float64 `json:"start_ms"`
}

type pageTraceLink struct {
	Source       string `json:"source"`
	Block        string `json:"block"`
	DrawnHref    string `json:"drawn_href"`
	ExpectedHref string `json:"expected_href"`
}

func parsePageTrace(b []byte, arm string) (pageTrace, error) {
	var head struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return pageTrace{}, fmt.Errorf("%s trace: %w", arm, err)
	}
	if head.Schema != pageTraceSchema {
		return pageTrace{}, fmt.Errorf("%s trace: schema %d, want %d", arm, head.Schema, pageTraceSchema)
	}
	var t pageTrace
	if err := decodeStrictJSON(b, &t); err != nil {
		return pageTrace{}, fmt.Errorf("%s trace: %w", arm, err)
	}
	if t.Arm != arm {
		return pageTrace{}, fmt.Errorf("%s trace: its arm is %q", arm, t.Arm)
	}
	if !pageHex40.MatchString(t.Commit) {
		return pageTrace{}, fmt.Errorf("%s trace: commit %q is not a 40-hex commit", arm, t.Commit)
	}
	for i, r := range t.Requests {
		switch {
		case i > 0 && r.Seq <= t.Requests[i-1].Seq:
			return pageTrace{}, fmt.Errorf("%s trace: request seq %d follows seq %d; requests are in send order", arm, r.Seq, t.Requests[i-1].Seq)
		case !strings.HasPrefix(r.URL, "/"):
			return pageTrace{}, fmt.Errorf("%s trace: request seq %d has url %q, want a path from /", arm, r.Seq, r.URL)
		case r.Method == "":
			return pageTrace{}, fmt.Errorf("%s trace: request seq %d has no method", arm, r.Seq)
		case r.StartMs < t.NavigationStartMs:
			return pageTrace{}, fmt.Errorf("%s trace: request seq %d starts at %.3f ms, before the navigation's start at %.3f ms", arm, r.Seq, r.StartMs, t.NavigationStartMs)
		case r.EndMs != nil && *r.EndMs < r.StartMs:
			return pageTrace{}, fmt.Errorf("%s trace: request seq %d ends at %.3f ms, before its start at %.3f ms", arm, r.Seq, *r.EndMs, r.StartMs)
		case r.FromCache == nil:
			return pageTrace{}, fmt.Errorf("%s trace: request seq %d has no from_cache: the capture says of each request whether Chromium answered it from its own HTTP cache", arm, r.Seq)
		}
	}
	for _, s := range t.Sockets {
		if !strings.HasPrefix(s.URL, "/") {
			return pageTrace{}, fmt.Errorf("%s trace: socket url %q, want a path from /", arm, s.URL)
		}
	}
	return t, nil
}

func (t pageTrace) checkIDs(g pageGraph) error {
	want := append(g.syntheticIDs(), pageActorIDs...)
	named := map[string]string{}
	for real, synthetic := range t.IDs {
		if real == "" {
			return fmt.Errorf("%s trace: ids maps an empty real id to {%s}", t.Arm, synthetic)
		}
		if !slices.Contains(want, synthetic) {
			return fmt.Errorf("%s trace: ids names {%s}, which is neither an id of the page graph nor an actor (%s)", t.Arm, synthetic, strings.Join(pageActorIDs, ", "))
		}
		if other, ok := named[synthetic]; ok && synthetic != pageActorMe {
			return fmt.Errorf("%s trace: ids maps both %s and %s to {%s}", t.Arm, other, real, synthetic)
		}
		named[synthetic] = real
	}
	var missing []string
	for _, id := range want {
		if named[id] == "" {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s trace: ids names no real id for %s; it names each id of the page graph and the actors %s", t.Arm, strings.Join(missing, ", "), strings.Join(pageActorIDs, " and "))
	}
	return nil
}

type pageScenario struct {
	Schema      int                   `json:"schema"`
	GraphSHA256 string                `json:"graph_sha256"`
	Seed        int                   `json:"seed"`
	Captures    pageScenarioCaptures  `json:"captures"`
	Replayed    string                `json:"replayed"`
	Clients     []pageScenarioClient  `json:"clients"`
	Openings    []pageScenarioOpening `json:"openings"`
	Requests    []pageScenarioRequest `json:"requests"`
	NotReplayed []pageScenarioSkip    `json:"not_replayed"`
}

type pageScenarioCaptures struct {
	Main      pageScenarioCapture `json:"main"`
	Candidate pageScenarioCapture `json:"candidate"`
}

type pageScenarioCapture struct {
	Commit      string `json:"commit"`
	TraceSHA256 string `json:"trace_sha256"`
	Requests    int    `json:"requests"`
}

type pageScenarioClient struct {
	ID        string `json:"id"`
	UserAgent string `json:"user_agent"`
	Name      string `json:"name"`
}

type pageScenarioOpening struct {
	K       int `json:"k"`
	OffsetS int `json:"offset_s"`
}

type pageScenarioRequest struct {
	Order    int     `json:"order"`
	Method   string  `json:"method"`
	Path     string  `json:"path"`
	After    int     `json:"after"`
	DelayMs  float64 `json:"delay_ms"`
	OffsetMs float64 `json:"offset_ms"`
	Target   *string `json:"target"`
	Source   *string `json:"source"`
	Document *string `json:"document"`
	Status   int     `json:"status"`
	Failure  *string `json:"failure"`
}

type pageScenarioSkip struct {
	Seq *int   `json:"seq,omitempty"`
	URL string `json:"url"`
	Why string `json:"why"`
}

func pageScenarioClients() []pageScenarioClient {
	out := make([]pageScenarioClient, pageScenarioClientCount)
	for i := range out {
		id := fmt.Sprintf("client-%02d", i)
		out[i] = pageScenarioClient{ID: id, UserAgent: "dispatch-map-scenario/" + id, Name: fmt.Sprintf("map-client-%02d", i)}
	}
	return out
}

func pageScenarioOpenings() []pageScenarioOpening {
	out := make([]pageScenarioOpening, pageScenarioOpeningCount)
	for k := range out {
		out[k] = pageScenarioOpening{K: k, OffsetS: pageScenarioFirstOpeningS + pageScenarioOpeningEveryS*k}
	}
	return out
}

type pageScenarioInputs struct {
	graph           []byte
	page            *pollsPageSeed
	main, candidate []byte
}

func readPageScenario(path string, in pageScenarioInputs) (*pageScenario, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read page scenario: %w", err)
	}
	s, err := parsePageScenario(b, in)
	if err != nil {
		return nil, fmt.Errorf("page scenario %s: %w", path, err)
	}
	return s, nil
}

func parsePageScenario(b []byte, in pageScenarioInputs) (*pageScenario, error) {
	var head struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return nil, err
	}
	if head.Schema != pageScenarioSchema {
		return nil, fmt.Errorf("schema %d, want %d", head.Schema, pageScenarioSchema)
	}
	var s pageScenario
	if err := decodeStrictJSON(b, &s); err != nil {
		return nil, err
	}
	g, err := parsePageGraph(in.graph)
	if err != nil {
		return nil, err
	}
	if sum := sha256Hex(in.graph); s.GraphSHA256 != sum {
		return nil, fmt.Errorf("graph_sha256 %s is not the sha256 of the page graph given, %s", s.GraphSHA256, sum)
	}
	if in.page != nil && in.page.GraphSHA256 != s.GraphSHA256 {
		return nil, fmt.Errorf("the polls seed's page was seeded from the page graph %s, not this scenario's %s", in.page.GraphSHA256, s.GraphSHA256)
	}
	if s.Seed < 1 {
		return nil, fmt.Errorf("seed %d, want a positive seed", s.Seed)
	}
	for _, c := range []struct {
		arm   string
		cap   pageScenarioCapture
		trace []byte
	}{{"main", s.Captures.Main, in.main}, {"candidate", s.Captures.Candidate, in.candidate}} {
		if !pageHex40.MatchString(c.cap.Commit) || !pageHex64.MatchString(c.cap.TraceSHA256) || c.cap.Requests < 0 {
			return nil, fmt.Errorf("captures.%s needs a 40-hex commit, a 64-hex trace_sha256 and a request count", c.arm)
		}
		if c.trace == nil {
			continue
		}
		if sum := sha256Hex(c.trace); c.cap.TraceSHA256 != sum {
			return nil, fmt.Errorf("captures.%s.trace_sha256 %s is not the sha256 of the %s trace given, %s", c.arm, c.cap.TraceSHA256, c.arm, sum)
		}
		t, err := parsePageTrace(c.trace, c.arm)
		if err != nil {
			return nil, err
		}
		if c.cap.Commit != t.Commit || c.cap.Requests != len(t.Requests) {
			return nil, fmt.Errorf("captures.%s names commit %s and %d requests; its trace holds commit %s and %d", c.arm, c.cap.Commit, c.cap.Requests, t.Commit, len(t.Requests))
		}
	}
	if s.Replayed != "main" && s.Replayed != "candidate" {
		return nil, fmt.Errorf("replayed %q, want main or candidate", s.Replayed)
	}
	if !slices.Equal(s.Clients, pageScenarioClients()) {
		return nil, fmt.Errorf("clients are not the scenario's %d fixed clients (client-00 to client-%02d)", pageScenarioClientCount, pageScenarioClientCount-1)
	}
	if !slices.Equal(s.Openings, pageScenarioOpenings()) {
		return nil, fmt.Errorf("openings are not the scenario's %d fixed openings (offset_s = %d + %dk)", pageScenarioOpeningCount, pageScenarioFirstOpeningS, pageScenarioOpeningEveryS)
	}
	if len(s.Requests) == 0 {
		return nil, errors.New("requests is empty: a scenario replays at least one request")
	}
	ids := g.syntheticIDs()
	for i, r := range s.Requests {
		if err := checkPageScenarioRequest(i, r, g, ids, in.page); err != nil {
			return nil, err
		}
	}
	for _, k := range s.NotReplayed {
		if err := checkPageScenarioSkip(k); err != nil {
			return nil, err
		}
	}
	return &s, nil
}

func checkPageScenarioRequest(i int, r pageScenarioRequest, g pageGraph, ids []string, page *pollsPageSeed) error {
	switch {
	case r.Order != i:
		return fmt.Errorf("requests[%d] has order %d", i, r.Order)
	case r.Method == "" || r.Method != strings.ToUpper(r.Method):
		return fmt.Errorf("request %d has method %q", i, r.Method)
	case !strings.HasPrefix(r.Path, "/api/"):
		return fmt.Errorf("request %d has path %q, outside /api/", i, r.Path)
	case r.After < -1 || r.After >= r.Order:
		return fmt.Errorf("request %d is after %d, want -1 or an earlier request's order", i, r.After)
	case r.DelayMs < 0 || r.OffsetMs < 0:
		return fmt.Errorf("request %d has delay_ms %v and offset_ms %v, want neither negative", i, r.DelayMs, r.OffsetMs)
	}
	for _, m := range pagePlaceholder.FindAllStringSubmatch(r.Path, -1) {
		switch id := m[1]; {
		case id == pageActorMe:
		case id == pageActorWriter:
			if page != nil && page.Writer == "" {
				return fmt.Errorf("request %d names {%s}, and the polls seed's page names no writer", i, id)
			}
		case !slices.Contains(ids, id):
			return fmt.Errorf("request %d names {%s}, which is neither an id of the page graph nor an actor (%s)", i, id, strings.Join(pageActorIDs, ", "))
		case page != nil && page.IDs[id] == "":
			return fmt.Errorf("request %d names {%s}, which the polls seed's page.ids lacks", i, id)
		}
	}
	if tok := pageIDToken.FindString(pagePlaceholder.ReplaceAllString(r.Path, "")); tok != "" {
		return fmt.Errorf("request %d holds %s outside a {synthetic id}", i, tok)
	}
	path, query, _ := strings.Cut(r.Path, "?")
	if r.Method != "GET" || path != pageQuestionMapPath {
		if r.Target != nil || r.Source != nil || r.Document != nil {
			return fmt.Errorf("request %d is no question-map read and names a target, source or document", i)
		}
		return nil
	}
	if r.Target == nil || r.Source == nil {
		return fmt.Errorf("request %d is a question-map read with no target or source", i)
	}
	if !slices.Contains(ids, *r.Target) {
		return fmt.Errorf("request %d is a question-map read of %s, which is no object of the page graph", i, *r.Target)
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		return fmt.Errorf("request %d: %w", i, err)
	}
	if q.Get("id") != "{"+*r.Target+"}" || q.Get("kind") != *r.Source || !slices.Contains(pageSourceKinds, *r.Source) {
		return fmt.Errorf("request %d names target %s and source %s, and its query reads id=%s kind=%s", i, *r.Target, *r.Source, q.Get("id"), q.Get("kind"))
	}
	if r.Document != nil && !g.isDocument(*r.Document) {
		return fmt.Errorf("request %d names document %s, which is no document of the page graph", i, *r.Document)
	}
	return nil
}

func checkPageScenarioSkip(k pageScenarioSkip) error {
	switch k.Why {
	case pageSkipSocket:
	case pageSkipAsset, pageSkipAuth, pageSkipNotAPI, pageSkipCache:
		if k.Seq == nil {
			return fmt.Errorf("not_replayed %s (%s) carries no request seq", k.URL, k.Why)
		}
	default:
		return fmt.Errorf("not_replayed %s has reason %q, want asset, socket, auth, not_api or cache", k.URL, k.Why)
	}
	if !strings.HasPrefix(k.URL, "/") || strings.Contains(k.URL, "?") {
		return fmt.Errorf("not_replayed url %q, want a path from / with no query", k.URL)
	}
	if !strings.HasPrefix(k.URL, pageAssetsPrefix) {
		if tok := pageIDToken.FindString(pagePlaceholder.ReplaceAllString(k.URL, "")); tok != "" {
			return fmt.Errorf("not_replayed url %s holds %s outside a {synthetic id}", k.URL, tok)
		}
	}
	return nil
}

func decodeStrictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("data after the JSON value")
	}
	return nil
}
