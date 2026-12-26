package main

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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

func buildPageScenario(graph, mainTrace, candidateTrace []byte, seed int) (*pageScenario, error) {
	g, err := parsePageGraph(graph)
	if err != nil {
		return nil, err
	}
	main, err := parsePageTrace(mainTrace, "main")
	if err != nil {
		return nil, err
	}
	candidate, err := parsePageTrace(candidateTrace, "candidate")
	if err != nil {
		return nil, err
	}
	for _, t := range []pageTrace{main, candidate} {
		if err := t.checkIDs(g); err != nil {
			return nil, fmt.Errorf("the traces' logical graphs differ from the page graph: %w", err)
		}
	}
	s := &pageScenario{
		Schema:      pageScenarioSchema,
		GraphSHA256: sha256Hex(graph),
		Seed:        seed,
		Captures: pageScenarioCaptures{
			Main:      pageScenarioCapture{Commit: main.Commit, TraceSHA256: sha256Hex(mainTrace), Requests: len(main.Requests)},
			Candidate: pageScenarioCapture{Commit: candidate.Commit, TraceSHA256: sha256Hex(candidateTrace), Requests: len(candidate.Requests)},
		},
		Replayed:    "candidate",
		Clients:     pageScenarioClients(),
		Openings:    pageScenarioOpenings(),
		Requests:    []pageScenarioRequest{},
		NotReplayed: []pageScenarioSkip{},
	}
	var replayed []pageTraceRequest
	for _, r := range candidate.Requests {
		pathOnly, _, _ := strings.Cut(r.URL, "?")
		why := pageSkipReason(pathOnly, r.ResourceType, *r.FromCache)
		if why != "" {
			skipped, err := normalizePagePath(pathOnly, candidate.IDs, strings.HasPrefix(pathOnly, pageAssetsPrefix))
			if err != nil {
				return nil, fmt.Errorf("candidate trace: request seq %d (%s): %w", r.Seq, why, err)
			}
			seq := r.Seq
			s.NotReplayed = append(s.NotReplayed, pageScenarioSkip{Seq: &seq, URL: skipped, Why: why})
			continue
		}
		req, err := normalizePageRequest(r, candidate.IDs, g)
		if err != nil {
			return nil, fmt.Errorf("candidate trace: request seq %d (%s %s): %w", r.Seq, r.Method, r.URL, err)
		}
		req.Order = len(s.Requests)
		s.Requests = append(s.Requests, req)
		replayed = append(replayed, r)
	}
	for _, sock := range candidate.Sockets {
		pathOnly, _, _ := strings.Cut(sock.URL, "?")
		skipped, err := normalizePagePath(pathOnly, candidate.IDs, false)
		if err != nil {
			return nil, fmt.Errorf("candidate trace: socket %s: %w", pathOnly, err)
		}
		s.NotReplayed = append(s.NotReplayed, pageScenarioSkip{URL: skipped, Why: pageSkipSocket})
	}
	for i, r := range replayed {
		after, from := -1, candidate.NavigationStartMs
		for j, prior := range replayed[:i] {
			if prior.EndMs == nil || *prior.EndMs > r.StartMs {
				continue
			}
			if after == -1 || *prior.EndMs >= from {
				after, from = j, *prior.EndMs
			}
		}
		s.Requests[i].After = after
		s.Requests[i].DelayMs = roundPageMs(r.StartMs - from)
		s.Requests[i].OffsetMs = roundPageMs(r.StartMs - candidate.NavigationStartMs)
	}
	if _, err := parsePageScenario(mustPageScenarioJSON(s), pageScenarioInputs{graph: graph, main: mainTrace, candidate: candidateTrace}); err != nil {
		return nil, fmt.Errorf("the scenario built is not one its reader accepts: %w", err)
	}
	return s, nil
}

func pageSkipReason(path, resourceType string, fromCache bool) string {
	switch {
	case fromCache:
		return pageSkipCache
	case strings.HasPrefix(path, "/api/"):
		return ""
	case strings.HasPrefix(path, "/ws/"):
		return pageSkipSocket
	case strings.HasPrefix(path, "/auth/"):
		return pageSkipAuth
	case strings.HasPrefix(path, pageAssetsPrefix):
		return pageSkipAsset
	}
	switch resourceType {
	case "script", "stylesheet", "image", "font", "media", "manifest":
		return pageSkipAsset
	}
	return pageSkipNotAPI
}

func normalizePageRequest(r pageTraceRequest, ids map[string]string, g pageGraph) (pageScenarioRequest, error) {
	rawPath, rawQuery, hasQuery := strings.Cut(r.URL, "?")
	path, err := normalizePagePath(rawPath, ids, false)
	if err != nil {
		return pageScenarioRequest{}, err
	}
	out := pageScenarioRequest{Method: r.Method, Path: path, Failure: r.Failure}
	if r.Status != nil {
		out.Status = *r.Status
	}
	if hasQuery {
		query, err := normalizePageQuery(rawQuery, ids)
		if err != nil {
			return pageScenarioRequest{}, err
		}
		out.Path += "?" + query
	}
	if r.Method != "GET" || rawPath != pageQuestionMapPath {
		return out, nil
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return pageScenarioRequest{}, fmt.Errorf("question-map read: %w", err)
	}
	target, ok := ids[q.Get("id")]
	if !ok || slices.Contains(pageActorIDs, target) {
		return pageScenarioRequest{}, errors.New("question-map read: its id parameter is no object of the page graph that the trace's ids map")
	}
	kind := q.Get("kind")
	if !slices.Contains(pageSourceKinds, kind) {
		return pageScenarioRequest{}, fmt.Errorf("question-map read: kind %q, want one of %s", kind, strings.Join(pageSourceKinds, ", "))
	}
	if r.Document == nil {
		return pageScenarioRequest{}, errors.New("question-map read with no document field: the capture names the document each map read's answer named, or null")
	}
	var realDoc *string
	if err := json.Unmarshal(r.Document, &realDoc); err != nil {
		return pageScenarioRequest{}, fmt.Errorf("question-map read: document: %w", err)
	}
	out.Target, out.Source = &target, &kind
	if realDoc != nil {
		doc, ok := ids[*realDoc]
		if !ok || !g.isDocument(doc) {
			return pageScenarioRequest{}, fmt.Errorf("question-map read: its answer named %s, which the trace's ids map to no document of the page graph", *realDoc)
		}
		out.Document = &doc
	}
	return out, nil
}

func normalizePagePath(path string, ids map[string]string, keep bool) (string, error) {
	if keep {
		return path, nil
	}
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		out, err := normalizePageComponent(seg, ids, url.PathUnescape)
		if err != nil {
			return "", err
		}
		segments[i] = out
	}
	return strings.Join(segments, "/"), nil
}

func normalizePageQuery(query string, ids map[string]string) (string, error) {
	parts := strings.Split(query, "&")
	for i, part := range parts {
		name, value, hasValue := strings.Cut(part, "=")
		if tok := pageIDToken.FindString(name); tok != "" {
			return "", fmt.Errorf("query parameter name %q holds %s", name, tok)
		}
		if !hasValue {
			continue
		}
		out, err := normalizePageComponent(value, ids, url.QueryUnescape)
		if err != nil {
			return "", err
		}
		parts[i] = name + "=" + out
	}
	return strings.Join(parts, "&"), nil
}

func normalizePageComponent(c string, ids map[string]string, unescape func(string) (string, error)) (string, error) {
	if c == "" {
		return c, nil
	}
	if syn, ok := ids[c]; ok {
		return "{" + syn + "}", nil
	}
	decoded, err := unescape(c)
	if err != nil {
		return "", fmt.Errorf("%q does not decode: %w", c, err)
	}
	if syn, ok := ids[decoded]; ok {
		return "{" + syn + "}", nil
	}
	var unmapped string
	out := pageIDToken.ReplaceAllStringFunc(c, func(tok string) string {
		if syn, ok := ids[tok]; ok {
			return "{" + syn + "}"
		}
		if unmapped == "" {
			unmapped = tok
		}
		return tok
	})
	if unmapped == "" {
		if rest, err := unescape(out); err == nil {
			unmapped = pageIDToken.FindString(pagePlaceholder.ReplaceAllString(rest, ""))
		}
	}
	if unmapped != "" {
		return "", fmt.Errorf("it holds %s, which the trace's ids do not map", unmapped)
	}
	return out, nil
}

func roundPageMs(ms float64) float64 {
	return math.Round(ms*1000) / 1000
}

func marshalPageScenario(s *pageScenario) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func mustPageScenarioJSON(s *pageScenario) []byte {
	b, err := marshalPageScenario(s)
	if err != nil {
		panic(err)
	}
	return b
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

func runPageScenarioBuild(args []string) error {
	fs := flag.NewFlagSet("page-scenario-build", flag.ExitOnError)
	graphPath := fs.String("graph", "", "the page graph, map-page-seed.json (required): it must be the one this loadgen's seed-polls seeds")
	mainPath := fs.String("main", "", "the main arm's capture trace.json (required): recorded by its digest and request count")
	candidatePath := fs.String("candidate", "", "the candidate arm's capture trace.json (required): the trace the scenario replays")
	seed := fs.Int("seed", 0, "the scenario's seed (required, positive)")
	out := fs.String("out", "", "the scenario.json to write (required)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *graphPath == "" || *mainPath == "" || *candidatePath == "" || *out == "" || *seed < 1 {
		return errors.New("--graph, --main, --candidate, --out and a positive --seed are required")
	}
	read := func(path string) ([]byte, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %w", err)
		}
		return b, nil
	}
	graph, err := read(*graphPath)
	if err != nil {
		return err
	}
	if got, seeded := sha256Hex(graph), sha256Hex(pageGraphJSON); got != seeded {
		return fmt.Errorf("--graph %s has sha256 %s, and this loadgen's seed-polls seeds the page graph %s: a scenario replays on the graph the stack was seeded with", *graphPath, got, seeded)
	}
	mainTrace, err := read(*mainPath)
	if err != nil {
		return err
	}
	candidateTrace, err := read(*candidatePath)
	if err != nil {
		return err
	}
	s, err := buildPageScenario(graph, mainTrace, candidateTrace, *seed)
	if err != nil {
		return err
	}
	b, err := marshalPageScenario(s)
	if err != nil {
		return err
	}
	tmp := *out + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, *out); err != nil {
		return err
	}
	if _, err := readPageScenario(*out, pageScenarioInputs{graph: graph, main: mainTrace, candidate: candidateTrace}); err != nil {
		return err
	}
	fmt.Printf("page-scenario-build: wrote %s (sha256 %s): %d requests replayed by %d clients at %d openings, %d not replayed; graph %s\n",
		*out, sha256Hex(b), len(s.Requests), len(s.Clients), len(s.Openings), len(s.NotReplayed), s.GraphSHA256)
	return nil
}

const pageScenarioSummaryFile = "scenario-summary.json"

const pageScenarioUnapproved = "unapproved"

var pageReplayBody = []byte("{}")

type pageReplaySetup struct {
	path         string
	scenario     *pageScenario
	sha256       string
	checkVersion string
	paths        [][]string
}

func readPageReplaySetup(path string, ps *pollsSeed, checkVersion string) (*pageReplaySetup, error) {
	switch {
	case ps == nil:
		return nil, errors.New("-page-scenario replays the page on the ids polls-seed.json's page key holds, and this step reads no polls seed: run it on seed.json's population, whose polls seed is $LOADTEST_ROOT/polls-seed.json or -polls-seed")
	case ps.Page == nil:
		return nil, errors.New("-page-scenario replays the page on the ids polls-seed.json's page key holds, and this polls seed has no page key: reseed with stack.sh seed --force --polls")
	}
	graph, err := parsePageGraph(pageGraphJSON)
	if err != nil {
		return nil, err
	}
	if err := ps.Page.check(graph, pageGraphJSON); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read page scenario: %w", err)
	}
	s, err := parsePageScenario(b, pageScenarioInputs{graph: pageGraphJSON, page: ps.Page})
	if err != nil {
		return nil, fmt.Errorf("page scenario %s: %w", path, err)
	}
	setup := &pageReplaySetup{path: path, scenario: s, sha256: sha256Hex(b), checkVersion: checkVersion}
	for _, c := range s.Clients {
		values := maps.Clone(ps.Page.IDs)
		values[pageActorMe], values[pageActorWriter] = signInLogin(c.Name), ps.Page.Writer
		paths := make([]string, len(s.Requests))
		for i, r := range s.Requests {
			if paths[i], err = renderPagePath(r.Path, values); err != nil {
				return nil, fmt.Errorf("page scenario %s: request %d of %s: %w", path, i, c.ID, err)
			}
		}
		setup.paths = append(setup.paths, paths)
	}
	return setup, nil
}

func renderPagePath(p string, values map[string]string) (string, error) {
	var missing string
	render := func(s string, escape func(string) string) string {
		return pagePlaceholder.ReplaceAllStringFunc(s, func(m string) string {
			v, ok := values[m[1:len(m)-1]]
			if !ok {
				missing = cmp.Or(missing, m)
				return m
			}
			return escape(v)
		})
	}
	path, query, hasQuery := strings.Cut(p, "?")
	out := render(path, url.PathEscape)
	if hasQuery {
		out += "?" + render(query, url.QueryEscape)
	}
	if missing != "" {
		return "", fmt.Errorf("%s names no value the polls seed holds", missing)
	}
	return out, nil
}

func (s *pageReplaySetup) clientNames() []string {
	names := make([]string, len(s.scenario.Clients))
	for i, c := range s.scenario.Clients {
		names[i] = c.Name
	}
	return names
}

type pageReplayOpening struct {
	k  int
	at time.Duration
}

func pageReplayOpenings(s *pageScenario, window time.Duration) []pageReplayOpening {
	var out []pageReplayOpening
	for _, o := range s.Openings {
		if at := time.Duration(o.OffsetS) * time.Second; at < window {
			out = append(out, pageReplayOpening{k: o.K, at: at})
		}
	}
	return out
}

type pageReplay struct {
	setup            *pageReplaySetup
	openings         []pageReplayOpening
	lg               *log.Logger
	winStart, winEnd time.Time
	opened           [][]time.Time
	missed           [][]bool
	outcomes         [][][]pageReplayOutcome
}

type pageReplayOutcome struct {
	dropped bool
	sent    bool
	status  int
}

func newPageReplay(setup *pageReplaySetup, openings []pageReplayOpening, lg *log.Logger) *pageReplay {
	clients, requests := len(setup.scenario.Clients), len(setup.scenario.Requests)
	r := &pageReplay{setup: setup, openings: openings, lg: lg,
		opened: make([][]time.Time, clients), missed: make([][]bool, clients), outcomes: make([][][]pageReplayOutcome, clients)}
	for c := range clients {
		r.opened[c], r.missed[c] = make([]time.Time, len(openings)), make([]bool, len(openings))
		r.outcomes[c] = make([][]pageReplayOutcome, len(openings))
		for o := range openings {
			r.outcomes[c][o] = make([]pageReplayOutcome, requests)
		}
	}
	return r
}

func (r *pageReplay) run(ctx context.Context, a *api, inflight *atomic.Int64, winStart, winEnd time.Time) <-chan struct{} {
	r.winStart, r.winEnd = winStart, winEnd
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithDeadline(ctx, winEnd)
		defer cancel()
		var openings sync.WaitGroup
		for o := range r.openings {
			var clients sync.WaitGroup
			for c := range r.setup.scenario.Clients {
				clients.Go(func() { r.open(ctx, a, inflight, c, o) })
			}
			openings.Go(func() {
				clients.Wait()
				var t pageScenarioOpeningSummary
				for c := range r.setup.scenario.Clients {
					t.add(r.openingSummary(c, o))
				}
				r.lg.Printf("page scenario: opening k=%d, due %s into the window, done for its %d clients: %s",
					r.openings[o].k, r.openings[o].at, len(r.setup.scenario.Clients), t.text())
			})
		}
		openings.Wait()
	}()
	return done
}

func (r *pageReplay) open(ctx context.Context, a *api, inflight *atomic.Int64, c, o int) {
	reached := sleepUntil(ctx, r.winStart.Add(r.openings[o].at))
	opened := time.Now()
	r.opened[c][o], r.missed[c][o] = opened, !reached
	if !reached {
		return
	}
	reqs := r.setup.scenario.Requests
	ended := make([]time.Time, len(reqs))
	endedCh := make([]chan struct{}, len(reqs))
	for i := range endedCh {
		endedCh[i] = make(chan struct{})
	}
	var wg sync.WaitGroup
	for i, req := range reqs {
		wg.Go(func() {
			defer close(endedCh[i])
			from := opened
			if req.After >= 0 {
				<-endedCh[req.After]
				from = ended[req.After]
			}
			due := from.Add(time.Duration(req.DelayMs * float64(time.Millisecond)))
			ended[i] = r.send(ctx, a, inflight, c, i, due, &r.outcomes[c][o][i])
		})
	}
	wg.Wait()
}

func (r *pageReplay) send(ctx context.Context, a *api, inflight *atomic.Int64, c, i int, due time.Time, out *pageReplayOutcome) time.Time {
	if !sleepUntil(ctx, due) {
		return time.Now()
	}
	if inflight.Load() >= maxRequestsInFlight {
		out.dropped = true
		return time.Now()
	}
	inflight.Add(1)
	defer inflight.Add(-1)
	req, client := r.setup.scenario.Requests[i], r.setup.scenario.Clients[c]
	var contentType string
	var body []byte
	switch req.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		contentType, body = "application/json", pageReplayBody
	}
	res := a.callRaw(ctx, req.Method, r.setup.paths[c][i], who{person: client.Name, userAgent: client.UserAgent}, contentType, body)
	end := time.Now()
	out.sent = !errors.Is(res.err, errNotSignedIn)
	if res.err == nil && end.Before(r.winEnd) {
		out.status = res.status
	}
	return end
}

type pageScenarioSummary struct {
	ScenarioSHA256 string                              `json:"scenario_sha256"`
	CheckVersion   string                              `json:"check_version"`
	WindowStart    time.Time                           `json:"window_start"`
	Clients        []pageScenarioClientSummary         `json:"clients"`
	Routes         map[string]pageScenarioRouteSummary `json:"routes"`
	SetAside       *pageScenarioSetAside               `json:"set_aside"`
}

type pageScenarioClientSummary struct {
	ID        string                       `json:"id"`
	UserAgent string                       `json:"user_agent"`
	Login     string                       `json:"login"`
	Openings  []pageScenarioOpeningSummary `json:"openings"`
	Scheduled int                          `json:"scheduled"`
	Sent      int                          `json:"sent"`
	Dropped   int                          `json:"dropped"`
	Answered  int                          `json:"answered"`
}

type pageScenarioOpeningSummary struct {
	K                int     `json:"k"`
	ScheduledOffsetS float64 `json:"scheduled_offset_s"`
	ActualOffsetS    float64 `json:"actual_offset_s"`
	Scheduled        int     `json:"scheduled"`
	Sent             int     `json:"sent"`
	Dropped          int     `json:"dropped"`
	Answered         int     `json:"answered"`
	Failed           int     `json:"failed"`
	NotModified      int     `json:"not_modified"`
}

type pageScenarioRouteSummary struct {
	Scheduled int `json:"scheduled"`
	Sent      int `json:"sent"`
	Answered  int `json:"answered"`
}

type pageScenarioSetAside struct {
	Why string `json:"why"`
}

func (r *pageReplay) openingSummary(c, o int) pageScenarioOpeningSummary {
	opening := r.openings[o]
	op := pageScenarioOpeningSummary{K: opening.k, ScheduledOffsetS: opening.at.Seconds(),
		ActualOffsetS: math.Round(r.opened[c][o].Sub(r.winStart).Seconds()*1000) / 1000}
	for _, oc := range r.outcomes[c][o] {
		op.Scheduled++
		switch {
		case oc.dropped:
			op.Dropped++
		case !oc.sent:
			op.Failed++
		default:
			op.Sent++
			if oc.status != 0 {
				op.Answered++
			}
			if oc.status/100 != 2 {
				op.Failed++
			}
			if oc.status == http.StatusNotModified {
				op.NotModified++
			}
		}
	}
	return op
}

func (t *pageScenarioOpeningSummary) add(o pageScenarioOpeningSummary) {
	t.Scheduled, t.Sent, t.Dropped, t.Answered = t.Scheduled+o.Scheduled, t.Sent+o.Sent, t.Dropped+o.Dropped, t.Answered+o.Answered
	t.Failed, t.NotModified = t.Failed+o.Failed, t.NotModified+o.NotModified
}

func (t pageScenarioOpeningSummary) text() string {
	return fmt.Sprintf("%d requests scheduled, %d sent, %d dropped at the in-flight cap, %d answered, %d failed (%d of them 304)",
		t.Scheduled, t.Sent, t.Dropped, t.Answered, t.Failed, t.NotModified)
}

func (r *pageReplay) summary() pageScenarioSummary {
	s := r.setup.scenario
	out := pageScenarioSummary{ScenarioSHA256: r.setup.sha256, CheckVersion: r.setup.checkVersion, WindowStart: r.winStart,
		Clients: make([]pageScenarioClientSummary, 0, len(s.Clients)), Routes: map[string]pageScenarioRouteSummary{}}
	for c, client := range s.Clients {
		cs := pageScenarioClientSummary{ID: client.ID, UserAgent: client.UserAgent, Login: signInLogin(client.Name),
			Openings: make([]pageScenarioOpeningSummary, 0, len(r.openings))}
		for o := range r.openings {
			for i, oc := range r.outcomes[c][o] {
				path, _, _ := strings.Cut(s.Requests[i].Path, "?")
				key := s.Requests[i].Method + " " + path
				rs := out.Routes[key]
				rs.Scheduled++
				if oc.sent {
					rs.Sent++
				}
				if oc.status != 0 {
					rs.Answered++
				}
				out.Routes[key] = rs
			}
			op := r.openingSummary(c, o)
			cs.Openings = append(cs.Openings, op)
			cs.Scheduled += op.Scheduled
			cs.Sent += op.Sent
			cs.Dropped += op.Dropped
			cs.Answered += op.Answered
		}
		out.Clients = append(out.Clients, cs)
	}
	var missed int
	var first string
	for o, opening := range r.openings {
		for c, client := range s.Clients {
			late := r.opened[c][o].Sub(r.winStart.Add(opening.at))
			if !r.missed[c][o] && late <= lateTolerance {
				continue
			}
			missed++
			if first != "" {
				continue
			}
			first = fmt.Sprintf("%s's opening k=%d, due %s into the window, which it opened %.3f s late, more than the %s an arrival may be late (pacing.go lateTolerance)",
				client.ID, opening.k, opening.at, late.Seconds(), lateTolerance)
			if r.missed[c][o] {
				first = fmt.Sprintf("%s's opening k=%d, due %s into the window, which the window's end came before", client.ID, opening.k, opening.at)
			}
		}
	}
	if missed > 0 {
		out.SetAside = &pageScenarioSetAside{Why: fmt.Sprintf("the page scenario did not keep its schedule: %d of its %d client openings missed their time, the first %s; its load is not the scenario's",
			missed, len(s.Clients)*len(r.openings), first)}
	}
	return out
}

func (r *pageReplay) write(dir string) pageScenarioSummary {
	s := r.summary()
	writeJSONFile(filepath.Join(dir, pageScenarioSummaryFile), s, 0o644, r.lg)
	var t pageScenarioOpeningSummary
	for _, c := range s.Clients {
		for _, o := range c.Openings {
			t.add(o)
		}
	}
	r.lg.Printf("page scenario: %d clients at %d openings: %s (%s)", len(s.Clients), len(r.openings), t.text(), filepath.Join(dir, pageScenarioSummaryFile))
	if s.SetAside != nil {
		r.lg.Printf("page scenario SET ASIDE, neither a pass nor a failure: %s (%s set_aside)", s.SetAside.Why, pageScenarioSummaryFile)
	}
	return s
}
