package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/url"
	"os"
	"slices"
	"strings"
)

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
