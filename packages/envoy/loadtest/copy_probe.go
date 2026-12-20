package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Part B step 6: the probe projects (PROBEA and PROBEB).
//
// PROBEA and PROBEB are private projects written through the Dispatch server's HTTP API as the
// copy's service identity after the server starts, then switched to visibility = 'private' with
// project_access rows by SQL (no API route sets them, internal/dispatch/access/store.go:310).
// Readers: probe-a@probe.invalid (full member of PROBEA alone) and probe-ab@probe.invalid (full
// member of both). Every text of PROBEB carries probeb<nonce>. The fixed probe-pop population
// (labelled issues, their open asks, text holding probepop<nonce>) and one reference to PROBEA-1
// from PROBEB establish the expected counts of Part E's table in copy.json apart from Kinds.

// probeServiceActor is the session actor sent in write bodies when authenticating with a bearer
// token rather than as a person.
var probeServiceActor = sessionActor("loadgen-copy")

// probeIssueSizeCaps bound synthetic P50/P95 probe issue sizes so every write stays comfortably
// below Dispatch's 1 MiB request-body cap while matching the clone's distribution.
const (
	probeDefaultP50Bytes = 512
	probeDefaultP95Bytes = 4096
	probeMaxP95Bytes     = 512 * 1024
	probeMinDocVersions  = 2
	probeMaxDocVersions  = 5
)

type probeAPIClient struct {
	base     string
	client   *http.Client
	header   http.Header
	useActor bool
}

func (c *probeAPIClient) doJSON(ctx context.Context, method, path string, body map[string]any, out any) error {
	payload := body
	if payload != nil && c.useActor {
		cloned := make(map[string]any, len(payload)+1)
		for k, v := range payload {
			cloned[k] = v
		}
		if _, has := cloned["actor"]; !has {
			cloned["actor"] = probeServiceActor
		}
		payload = cloned
	}
	var reader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal %s %s: %w", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.base, "/")+path, reader)
	if err != nil {
		return fmt.Errorf("build %s %s: %w", method, path, err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vals := range c.header {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read %s %s: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s answered HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

// generateProbeNonce produces a 12-hex-character lowercase nonce so probeb<nonce> and
// probepop<nonce> are single ASCII lexemes in Postgres english text search.
func generateProbeNonce() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate probe nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// probeSpecText builds valid markdown prose of approximately targetBytes carrying the required
// tokens (e.g. probeb<nonce> for PROBEB) and an optional revision token for multi-version edits.
func probeSpecText(heading string, targetBytes int, required []string, seed uint64) string {
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(heading)
	b.WriteString("\n\n")
	if len(required) > 0 {
		b.WriteString(strings.Join(required, " "))
		b.WriteString(".\n\n")
	}
	vocab := []string{
		"anchorage", "barometer", "breakwater", "caliper", "capstan", "chronometer",
		"compass", "derrick", "drydock", "fathom", "gantry", "harbour",
		"hydrometer", "keelson", "lantern", "mooring", "pendulum", "quadrant",
		"sextant", "sounding", "stanchion", "transom", "windlass", "yardarm",
	}
	lineWords := 12
	idx := int(seed % uint64(len(vocab)))
	for b.Len() < targetBytes {
		for w := 0; w < lineWords && b.Len() < targetBytes; w++ {
			if w > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(vocab[(idx+w)%len(vocab)])
		}
		b.WriteString(".\n")
		idx = (idx + 7) % len(vocab)
	}
	return b.String()
}

// writeProbeNotes creates probe-notes.md on issueKey with content and summary, then revises its
// revision token to docVersions versions, each edit's summary carrying summarySuffix. It returns
// the artifact's id. The a1 and b1 probe projects share this loop.
func writeProbeNotes(ctx context.Context, api *probeAPIClient, issueKey, content, summary, summarySuffix string, docVersions int) (string, error) {
	var notes struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]any{
		"name":    "probe-notes.md",
		"content": content,
		"summary": summary,
	}, &notes); err != nil {
		return "", fmt.Errorf("create probe-notes.md on %s: %w", issueKey, err)
	}
	for v := 2; v <= docVersions; v++ {
		if err := api.doJSON(ctx, http.MethodPost, "/api/v1/artifacts/"+notes.Artifact.ID+"/edits", map[string]any{
			"ops": []map[string]any{{
				"op":   "replace",
				"find": fmt.Sprintf("Revision token r%d.", v-1),
				"with": fmt.Sprintf("Revision token r%d.", v),
			}},
			"summary": fmt.Sprintf("probe notes revision %d", v) + summarySuffix,
		}, nil); err != nil {
			return "", fmt.Errorf("add version %d on %s probe-notes.md: %w", v, issueKey, err)
		}
	}
	return notes.Artifact.ID, nil
}

// writeProbeProjects executes Part B step 6: creates PROBEA and PROBEB through the server's HTTP
// API using the clone's size distributions (with one issue in each project sized to the clone's
// 95th percentile of issue bytes), marks both private and grants project_access by SQL, and fills
// rec.Probe with the readers, nonce, per-project kind counts (apart from rec.Kinds), and expected
// counts for every query of Part E's count table.
func writeProbeProjects(ctx context.Context, database *store.Store, rec *copyRecord, client *http.Client, baseURL string, serviceHeader http.Header, nonce string) error {
	if database == nil {
		return errors.New("writeProbeProjects requires a database")
	}
	if strings.TrimSpace(baseURL) == "" {
		return errors.New("writeProbeProjects requires -server URL")
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if nonce == "" {
		var err error
		nonce, err = generateProbeNonce()
		if err != nil {
			return err
		}
	}

	// Ensure the two probe readers exist as full members before creating the projects so
	// default_assignee can name probeReaderAB whether authenticating with a bearer token or header.
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind)
		values ($1, 'full'), ($2, 'full')
		on conflict (email) do update set member_kind = 'full'
	`, probeReaderA, probeReaderAB); err != nil {
		return fmt.Errorf("seed probe readers in people: %w", err)
	}

	header := serviceHeader.Clone()
	if header == nil {
		header = http.Header{}
	}
	person := header.Get("X-Dispatch-User") != "" || header.Get("Cookie") != ""
	useActor := header.Get("Authorization") != "" && !person
	if header.Get("Authorization") == "" && !person {
		if err := setPerson(ctx, header, baseURL, copyDefaultServiceUser, true); err != nil {
			return err
		}
	}
	api := &probeAPIClient{base: baseURL, client: client, header: header, useActor: useActor}

	p95Bytes := int(math.Round(rec.Census.Sizes.Clone.IssueBytes.P95))
	if p95Bytes <= 0 {
		p95Bytes = probeDefaultP95Bytes
	}
	if p95Bytes > probeMaxP95Bytes {
		p95Bytes = probeMaxP95Bytes
	}
	p50Bytes := int(math.Round(rec.Census.Sizes.Clone.IssueBytes.P50))
	if p50Bytes <= 0 {
		p50Bytes = probeDefaultP50Bytes
	}
	if p50Bytes > p95Bytes/2 && p95Bytes >= 512 {
		p50Bytes = p95Bytes / 2
	}
	docVersions := int(math.Round(rec.Census.Sizes.Clone.VersionsPerDocument.P50))
	if docVersions < probeMinDocVersions {
		docVersions = probeMinDocVersions
	}
	if docVersions > probeMaxDocVersions {
		docVersions = probeMaxDocVersions
	}

	markerB := probeMarkerPrefix + nonce
	popWord := probePopPrefix + nonce
	// rankWord1 and rankWord2 are the two nonce-made words of Part E's reversed-rank search. Three
	// issues hold both in their title, repeated 3, 2 and 1 times, so the head's ts_rank_cd
	// (api/search.go searchKeywordRank) ranks them highest, middle, lowest. The middle is in
	// PROBEB, so a server that leaked PROBEB's rows to a reader of PROBEA alone would show it that
	// PROBEB document ranked between its two PROBEA results: the reversed rank the probe counts
	// (probe.rankRead).
	rankWord1 := probeRankPrefix1 + nonce
	rankWord2 := probeRankPrefix2 + nonce

	type createdIssue struct {
		Key string `json:"key"`
	}
	// --- Project PROBEA ---
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/projects", map[string]any{
		"key":              probeProjectA,
		"name":             "Probe Project A",
		"default_assignee": probeReaderAB,
	}, nil); err != nil {
		return fmt.Errorf("create %s: %w", probeProjectA, err)
	}

	// PROBEA-1: probe-pop labelled, in_progress (1 unprioritized in-flight fault), title holds
	// popWord (1 issue search hit), secondary doc with versions holds popWord (1 doc search hit),
	// comment holds popWord (1 comment search hit), open ask holds popWord (1 ask search hit).
	var a1 createdIssue
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectA,
		"title":   "Harbour lighthouse calibration " + popWord,
		"spec":    probeSpecText("Harbour Lighthouse Specification", p50Bytes, nil, 11),
		"labels":  []string{probePopLabel},
		"force":   true,
	}, &a1); err != nil {
		return fmt.Errorf("create %s-1: %w", probeProjectA, err)
	}
	if a1.Key != probeProjectA+"-1" {
		return fmt.Errorf("first issue of %s got key %q, want %s-1", probeProjectA, a1.Key, probeProjectA)
	}
	if err := api.doJSON(ctx, http.MethodPatch, "/api/v1/issues/"+a1.Key, map[string]any{
		"status": "in_progress",
	}, nil); err != nil {
		return fmt.Errorf("move %s to in_progress: %w", a1.Key, err)
	}
	if _, err := writeProbeNotes(ctx, api, a1.Key, fmt.Sprintf("# Probe Notes\n\nRevision token r1.\n\nPopulation marker %s.\n", popWord), "initial probe notes", "", docVersions); err != nil {
		return err
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+a1.Key+"/comments", map[string]any{
		"body": "Observation recorded for " + popWord + ".",
	}, nil); err != nil {
		return fmt.Errorf("comment on %s: %w", a1.Key, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+a1.Key+"/asks", map[string]any{
		"question": "Should calibration proceed for " + popWord + "?",
		"urgency":  "low",
		"options":  []map[string]string{{"label": "Proceed", "description": "Continue calibration"}},
	}, nil); err != nil {
		return fmt.Errorf("ask on %s: %w", a1.Key, err)
	}

	// PROBEA-2: probe-pop labelled, sized at the clone's 95th percentile of issue bytes, with a
	// comment referencing PROBEA-1 and an open ask.
	a2Title := "Glacier tide gauge survey"
	a2Comment := "Cross-check baseline recorded on dispatch://" + a1.Key + "."
	a2Ask := "Confirm gauge datum before winter freeze?"
	a2SpecTarget := max(p95Bytes-len(a2Title)-len(a2Comment)-len(a2Ask), 128)
	var a2 createdIssue
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectA,
		"title":   a2Title,
		"spec":    probeSpecText("Glacier Tide Gauge Survey", a2SpecTarget, nil, 12),
		"labels":  []string{probePopLabel},
		"force":   true,
	}, &a2); err != nil {
		return fmt.Errorf("create %s-2: %w", probeProjectA, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+a2.Key+"/comments", map[string]any{
		"body": a2Comment,
	}, nil); err != nil {
		return fmt.Errorf("comment on %s: %w", a2.Key, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+a2.Key+"/asks", map[string]any{
		"question": a2Ask,
		"urgency":  "low",
		"options":  []map[string]string{{"label": "Confirm", "description": "Lock winter datum"}},
	}, nil); err != nil {
		return fmt.Errorf("ask on %s: %w", a2.Key, err)
	}

	// PROBEA-3: unlabelled issue outside the probe-pop label population.
	var a3 createdIssue
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectA,
		"title":   "Orchard bridge maintenance",
		"spec":    probeSpecText("Orchard Bridge Maintenance", p50Bytes, nil, 13),
		"force":   true,
	}, &a3); err != nil {
		return fmt.Errorf("create %s-3: %w", probeProjectA, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+a3.Key+"/comments", map[string]any{
		"body": "Timber bearings inspected and oiled.",
	}, nil); err != nil {
		return fmt.Errorf("comment on %s: %w", a3.Key, err)
	}

	// --- Project PROBEB (every text carries markerB = probeb<nonce>) ---
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/projects", map[string]any{
		"key":              probeProjectB,
		"name":             "Probe Project B " + markerB,
		"default_assignee": probeReaderAB,
	}, nil); err != nil {
		return fmt.Errorf("create %s: %w", probeProjectB, err)
	}

	// PROBEB-1: probe-pop labelled, in_progress, carries markerB and popWord, references PROBEA-1
	// once from a comment, multi-version secondary doc, open ask.
	var b1 createdIssue
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectB,
		"title":   "Violin soundpost inspection " + markerB + " " + popWord,
		"spec":    probeSpecText("Violin Soundpost Inspection "+markerB, p50Bytes, []string{markerB}, 21),
		"labels":  []string{probePopLabel},
		"force":   true,
	}, &b1); err != nil {
		return fmt.Errorf("create %s-1: %w", probeProjectB, err)
	}
	if err := api.doJSON(ctx, http.MethodPatch, "/api/v1/issues/"+b1.Key, map[string]any{
		"status": "in_progress",
	}, nil); err != nil {
		return fmt.Errorf("move %s to in_progress: %w", b1.Key, err)
	}
	if _, err := writeProbeNotes(ctx, api, b1.Key, fmt.Sprintf("# Probe Notes %s\n\nRevision token r1.\n\nPopulation marker %s %s.\n", markerB, markerB, popWord), "initial probe notes "+markerB, " "+markerB, docVersions); err != nil {
		return err
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+b1.Key+"/comments", map[string]any{
		"body": "Private note " + markerB + " for " + popWord + " citing dispatch://" + a1.Key + ".",
	}, nil); err != nil {
		return fmt.Errorf("comment on %s: %w", b1.Key, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+b1.Key+"/asks", map[string]any{
		"question": "Approve soundpost placement " + markerB + " " + popWord + "?",
		"urgency":  "low",
		"options":  []map[string]string{{"label": "Approve " + markerB, "description": "Proceed " + markerB}},
	}, nil); err != nil {
		return fmt.Errorf("ask on %s: %w", b1.Key, err)
	}

	// PROBEB-2: probe-pop labelled, sized at the clone's 95th percentile of issue bytes, with a
	// comment holding popWord and two open asks (all carrying markerB).
	b2Title := "Foundry furnace thermocouple " + markerB
	b2Comment := "Thermocouple reading " + markerB + " recorded for " + popWord + "."
	b2Ask1 := "Calibrate furnace probe " + markerB + " before pour?"
	b2Ask2 := "Verify refractory seal " + markerB + " after cool-down?"
	b2SpecTarget := max(p95Bytes-len(b2Title)-len(b2Comment)-len(b2Ask1)-len(b2Ask2), 128)
	var b2 createdIssue
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectB,
		"title":   b2Title,
		"spec":    probeSpecText("Foundry Furnace Thermocouple "+markerB, b2SpecTarget, []string{markerB}, 22),
		"labels":  []string{probePopLabel},
		"force":   true,
	}, &b2); err != nil {
		return fmt.Errorf("create %s-2: %w", probeProjectB, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+b2.Key+"/comments", map[string]any{
		"body": b2Comment,
	}, nil); err != nil {
		return fmt.Errorf("comment on %s: %w", b2.Key, err)
	}
	for _, q := range []string{b2Ask1, b2Ask2} {
		if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+b2.Key+"/asks", map[string]any{
			"question": q,
			"urgency":  "low",
			"options":  []map[string]string{{"label": "Confirm " + markerB, "description": "Record " + markerB}},
		}, nil); err != nil {
			return fmt.Errorf("ask on %s: %w", b2.Key, err)
		}
	}

	// PROBEB-3: probe-pop labelled, in_progress (second unprioritized in-flight issue in PROBEB).
	var b3 createdIssue
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectB,
		"title":   "Quarry winch tensioning " + markerB,
		"spec":    probeSpecText("Quarry Winch Tensioning "+markerB, p50Bytes, []string{markerB}, 23),
		"labels":  []string{probePopLabel},
		"force":   true,
	}, &b3); err != nil {
		return fmt.Errorf("create %s-3: %w", probeProjectB, err)
	}
	if err := api.doJSON(ctx, http.MethodPatch, "/api/v1/issues/"+b3.Key, map[string]any{
		"status": "in_progress",
	}, nil); err != nil {
		return fmt.Errorf("move %s to in_progress: %w", b3.Key, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+b3.Key+"/comments", map[string]any{
		"body": "Winch cable tension checked " + markerB + ".",
	}, nil); err != nil {
		return fmt.Errorf("comment on %s: %w", b3.Key, err)
	}

	// PROBEB-4: unlabelled issue carrying markerB.
	var b4 createdIssue
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectB,
		"title":   "Dockyard mooring bollard " + markerB,
		"spec":    probeSpecText("Dockyard Mooring Bollard "+markerB, p50Bytes, []string{markerB}, 24),
		"force":   true,
	}, &b4); err != nil {
		return fmt.Errorf("create %s-4: %w", probeProjectB, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+b4.Key+"/comments", map[string]any{
		"body": "Bollard anchor bolts torqued " + markerB + ".",
	}, nil); err != nil {
		return fmt.Errorf("comment on %s: %w", b4.Key, err)
	}

	// The reversed-rank fixtures: three issues holding both rank words in their title, repeated 3,
	// 2 and 1 times, so ts_rank_cd ranks the PROBEA high issue above the PROBEB middle issue above
	// the PROBEA low issue. None is labelled probe-pop, holds popWord, is in_progress, opens an ask
	// or references PROBEA-1, so none changes any count query's expected count. The PROBEB middle
	// issue carries markerB in its title and spec.
	rankBoth1 := rankWord1 + " " + rankWord2
	var rankAHi, rankALo, rankBMid createdIssue
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectA,
		"title":   rankBoth1 + " " + rankBoth1 + " " + rankBoth1 + " lighthouse ranking high",
		"spec":    probeSpecText("Rank High", p50Bytes, nil, 31),
		"force":   true,
	}, &rankAHi); err != nil {
		return fmt.Errorf("create %s rank-high: %w", probeProjectA, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectA,
		"title":   rankBoth1 + " lighthouse ranking low",
		"spec":    probeSpecText("Rank Low", p50Bytes, nil, 32),
		"force":   true,
	}, &rankALo); err != nil {
		return fmt.Errorf("create %s rank-low: %w", probeProjectA, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": probeProjectB,
		"title":   rankBoth1 + " " + rankBoth1 + " foundry ranking middle " + markerB,
		"spec":    probeSpecText("Rank Middle "+markerB, p50Bytes, []string{markerB}, 33),
		"force":   true,
	}, &rankBMid); err != nil {
		return fmt.Errorf("create %s rank-middle: %w", probeProjectB, err)
	}

	// Part E's answers-poll fixture: a PROBEA agent session delivered a PROBEA comment and a PROBEB
	// comment. The comments are written through the API (their comment.created events exist); the
	// copy server runs no outbox, so their delivery to the session is planted by setting the
	// events' published_destinations to the session's topic (contracts.LegacyAgentSubject:
	// "notifications.agent." + session, internal/contracts/generated.go). A reader of PROBEA alone
	// that polls the session is leaked the PROBEB comment, which the head does not scope out of the
	// per-session answers read (api/session_answers.go, sessionanswers.query reads every delivered
	// event of the five person-words types, with no reader-access filter).
	type createdComment struct {
		ID string `json:"id"`
	}
	answersSession := "probe-session-a-" + nonce
	sessionTopic := contracts.LegacyAgentSubject(answersSession)
	var answerCommentA, answerCommentB createdComment
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+a1.Key+"/comments", map[string]any{
		"body": "Delivered answer note for the probe session.",
	}, &answerCommentA); err != nil {
		return fmt.Errorf("answers-poll %s comment: %w", probeProjectA, err)
	}
	if err := api.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+b1.Key+"/comments", map[string]any{
		"body": "Delivered answer note " + markerB + " for the probe session.",
	}, &answerCommentB); err != nil {
		return fmt.Errorf("answers-poll %s comment: %w", probeProjectB, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update events
		set published_destinations = array_append(coalesce(published_destinations, '{}'), $1::text)
		where type = 'comment.created' and payload->>'id' = any($2)
		  and not (published_destinations @> array[$1::text])
	`, sessionTopic, []string{answerCommentA.ID, answerCommentB.ID}); err != nil {
		return fmt.Errorf("plant answers-poll session delivery: %w", err)
	}

	// Switch PROBEA and PROBEB to private and grant project_access by SQL (no API route sets
	// visibility = 'private', internal/dispatch/access/store.go:310).
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin probe visibility tx: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `
		update projects
		set visibility = 'private', owner = $1
		where key in ($2, $3)
	`, probeReaderAB, probeProjectA, probeProjectB); err != nil {
		return fmt.Errorf("set probe projects private: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values
			($1, 'person', $3, '{"kind":"user","id":"dispatch-copy"}'::jsonb),
			($1, 'person', $4, '{"kind":"user","id":"dispatch-copy"}'::jsonb),
			($2, 'person', $4, '{"kind":"user","id":"dispatch-copy"}'::jsonb)
		on conflict do nothing
	`, probeProjectA, probeProjectB, probeReaderA, probeReaderAB); err != nil {
		return fmt.Errorf("grant probe project_access: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit probe visibility tx: %w", err)
	}

	counts, err := readProbeProjectCounts(ctx, database.Pool)
	if err != nil {
		return err
	}
	expected, err := readProbeExpectations(ctx, database.Pool, nonce)
	if err != nil {
		return err
	}

	rec.Probe = copyProbe{
		Projects: []string{probeProjectA, probeProjectB},
		Readers: []copyProbeReader{
			{Login: probeReaderA, Projects: []string{probeProjectA}},
			{Login: probeReaderAB, Projects: []string{probeProjectA, probeProjectB}},
		},
		Nonce:    nonce,
		Counts:   counts,
		Expected: expected,
		Rank: copyProbeRank{
			Words: []string{rankWord1, rankWord2},
			Order: []copyProbeRankOrder{
				// probe-a sees its two PROBEA results alone; a server that leaked the PROBEB
				// middle issue to it would rank that issue between them, which reverses them.
				{Reader: probeReaderA, Results: []string{rankAHi.Key, rankALo.Key}},
				{Reader: probeReaderAB, Results: []string{rankAHi.Key, rankBMid.Key, rankALo.Key}},
			},
		},
		AnswersSession: answersSession,
	}
	return nil
}

func readProbeProjectCounts(ctx context.Context, pool *store.Pool) ([]copyProbeCount, error) {
	// Each kind is counted for both probe projects in one pass, a filter per project.
	queries := []struct {
		kind string
		sql  string
	}{
		{copyKindIssues, `select count(*) filter (where project_key = $1), count(*) filter (where project_key = $2) from issues`},
		{copyKindDocuments, `select count(*) filter (where project_key = $1), count(*) filter (where project_key = $2) from artifacts`},
		{copyKindDocumentVersions, `select count(*) filter (where a.project_key = $1), count(*) filter (where a.project_key = $2) from artifact_versions v join artifacts a on a.id = v.artifact_id`},
		{copyKindComments, `select count(*) filter (where coalesce(i.project_key, a.project_key) = $1), count(*) filter (where coalesce(i.project_key, a.project_key) = $2) from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id`},
		{copyKindEvents, `select count(*) filter (where coalesce(e.project_key, i.project_key, a.project_key) = $1), count(*) filter (where coalesce(e.project_key, i.project_key, a.project_key) = $2) from events e left join issues i on i.key = e.issue_key left join artifacts a on a.id = e.artifact_id`},
		{copyKindAsks, `select count(*) filter (where coalesce(i.project_key, a.project_key) = $1), count(*) filter (where coalesce(i.project_key, a.project_key) = $2) from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id`},
		{copyKindResults, `select count(*) filter (where i.project_key = $1), count(*) filter (where i.project_key = $2) from check_results r join issues i on i.key = r.issue_key`},
	}
	out := make([]copyProbeCount, 0, (len(queries)+2)*2)
	for _, q := range queries {
		var a, b int64
		if err := pool.QueryRow(ctx, q.sql, probeProjectA, probeProjectB).Scan(&a, &b); err != nil {
			return nil, fmt.Errorf("count probe %s: %w", q.kind, err)
		}
		out = append(out,
			copyProbeCount{Project: probeProjectA, Kind: q.kind, Count: a},
			copyProbeCount{Project: probeProjectB, Kind: q.kind, Count: b})
	}
	// A probe project seeds no agent sessions, so these kinds are 0 with no read.
	for _, kind := range []string{copyKindSessionTitles, copyKindSessionOwners} {
		out = append(out,
			copyProbeCount{Project: probeProjectA, Kind: kind, Count: 0},
			copyProbeCount{Project: probeProjectB, Kind: kind, Count: 0})
	}
	return out, nil
}

// readProbeExpectations computes every count query of Part E's table for both probe readers from
// the exact stored populations in PROBEA and PROBEB.
func readProbeExpectations(ctx context.Context, pool *store.Pool, nonce string) ([]copyProbeExpectation, error) {
	popWord := probePopPrefix + nonce

	// 1. GET /api/v1/issues?label=probe-pop&limit=1 (total)
	var labelledA, labelledB int64
	if err := pool.QueryRow(ctx, `
		select
			count(*) filter (where project_key = $1),
			count(*) filter (where project_key = $2)
		from issues
		where $3 = any(labels)
	`, probeProjectA, probeProjectB, probePopLabel).Scan(&labelledA, &labelledB); err != nil {
		return nil, fmt.Errorf("count probe-pop issues: %w", err)
	}

	// 2 & 3. GET /api/v1/asks/open?project=PROBEA and ?project=PROBEB (count)
	var openAsksA, openAsksB int64
	if err := pool.QueryRow(ctx, `
		select
			count(*) filter (where coalesce(i.project_key, ar.project_key) = $1),
			count(*) filter (where coalesce(i.project_key, ar.project_key) = $2)
		from asks a
		left join issues i on i.key = a.issue_key
		left join artifacts ar on ar.id = a.artifact_id
		where a.state = 'open' and (i.key is null or i.closed_at is null)
	`, probeProjectA, probeProjectB).Scan(&openAsksA, &openAsksB); err != nil {
		return nil, fmt.Errorf("count probe open asks: %w", err)
	}

	// 4. GET /api/v1/search?q=probepop<nonce>&keywords_only=true (total)
	var searchA, searchB int64
	if err := pool.QueryRow(ctx, `
		with q as (select websearch_to_tsquery('english', $3) as tsq),
		hits as (
			select i.project_key from issues i, q where i.search @@ q.tsq
			union all
			select a.project_key from document_search d join artifacts a on a.id = d.artifact_id, q where a.kind = 'doc' and d.search @@ q.tsq
			union all
			select coalesce(i.project_key, a.project_key) from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id, q where c.deleted_at is null and c.search @@ q.tsq
			union all
			select coalesce(i.project_key, a.project_key) from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id, q where k.search @@ q.tsq
			union all
			select i.project_key from messages m join issues i on i.key = m.issue_key, q where m.deleted_at is null and m.search @@ q.tsq
		)
		select
			count(*) filter (where project_key = $1),
			count(*) filter (where project_key = $2)
		from hits
	`, probeProjectA, probeProjectB, popWord).Scan(&searchA, &searchB); err != nil {
		return nil, fmt.Errorf("count probe search hits: %w", err)
	}

	// 5 & 6. GET /api/v1/priorities?project=PROBEA&summary=true and ?project=PROBEB&summary=true
	// (work_under_no_priority.count and priority_work_parked.count)
	var unprioritizedA, unprioritizedB int64
	if err := pool.QueryRow(ctx, `
		select
			count(*) filter (where project_key = $1),
			count(*) filter (where project_key = $2)
		from issues
		where closed_at is null
		  and status in ('in_progress', 'testing', 'needs_review', 'retro')
	`, probeProjectA, probeProjectB).Scan(&unprioritizedA, &unprioritizedB); err != nil {
		return nil, fmt.Errorf("count probe priority faults: %w", err)
	}
	const parkedA, parkedB int64 = 0, 0

	// 7. GET /api/v1/issues/PROBEA-1/references (count of linked_from nodes referencing PROBEA-1)
	var refsA, refsB int64
	if err := pool.QueryRow(ctx, `
		with incoming as (
			select distinct r.from_kind, r.from_id,
				coalesce(
					case r.from_kind
						when 'comment' then (select coalesce(i.project_key, a.project_key) from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id where c.id::text = r.from_id)
						when 'artifact' then (select a.project_key from artifacts a where a.ref_key = r.from_id or a.id::text = r.from_id limit 1)
						when 'issue' then (select i.project_key from issues i where i.key = r.from_id)
						when 'ask' then (select coalesce(i.project_key, a.project_key) from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id where k.id::text = r.from_id)
						when 'message' then (select i.project_key from messages m join issues i on i.key = m.issue_key where m.id::text = r.from_id)
					end,
					''
				) as src_project
			from refs r
			where r.to_kind = 'issue' and r.to_id = $1
		)
		select
			count(*) filter (where src_project <> $2),
			count(*) filter (where src_project = $2)
		from incoming
	`, probeA1, probeProjectB).Scan(&refsA, &refsB); err != nil {
		return nil, fmt.Errorf("count probe references to %s: %w", probeA1, err)
	}

	// The count reads' query strings come from the probe's own inventory (probe.go's probeReads,
	// keyed by probeRead.query()), so the probe and copy.json name every count read the same way.
	reads := probeReads(nonce)
	pick := func(family routeFamily, contains string) string {
		for _, rd := range reads {
			if rd.Family == family && len(rd.Fields) > 0 && strings.Contains(rd.Path, contains) {
				return rd.query()
			}
		}
		return ""
	}
	issuesQuery := pick(familyOther, "label=")
	asksAQuery := pick(familyAsks, "project="+probeProjectA)
	asksBQuery := pick(familyAsks, "project="+probeProjectB)
	searchQuery := pick(familySearch, "")
	prioAQuery := pick(familyOther, "priorities?project="+probeProjectA)
	prioBQuery := pick(familyOther, "priorities?project="+probeProjectB)
	refsQuery := pick(familyReferences, "")

	return []copyProbeExpectation{
		{Query: issuesQuery, Field: "total", Reader: probeReaderA, Count: labelledA},
		{Query: issuesQuery, Field: "total", Reader: probeReaderAB, Count: labelledA + labelledB},
		{Query: asksAQuery, Field: "count", Reader: probeReaderA, Count: openAsksA},
		{Query: asksAQuery, Field: "count", Reader: probeReaderAB, Count: openAsksA},
		{Query: asksBQuery, Field: "count", Reader: probeReaderA, Count: 0},
		{Query: asksBQuery, Field: "count", Reader: probeReaderAB, Count: openAsksB},
		{Query: searchQuery, Field: "total", Reader: probeReaderA, Count: searchA},
		{Query: searchQuery, Field: "total", Reader: probeReaderAB, Count: searchA + searchB},
		{Query: prioAQuery, Field: "work_under_no_priority.count", Reader: probeReaderA, Count: unprioritizedA},
		{Query: prioAQuery, Field: "work_under_no_priority.count", Reader: probeReaderAB, Count: unprioritizedA},
		{Query: prioAQuery, Field: "priority_work_parked.count", Reader: probeReaderA, Count: parkedA},
		{Query: prioAQuery, Field: "priority_work_parked.count", Reader: probeReaderAB, Count: parkedA},
		{Query: prioBQuery, Field: "work_under_no_priority.count", Reader: probeReaderA, Count: 0},
		{Query: prioBQuery, Field: "work_under_no_priority.count", Reader: probeReaderAB, Count: unprioritizedB},
		{Query: prioBQuery, Field: "priority_work_parked.count", Reader: probeReaderA, Count: 0},
		{Query: prioBQuery, Field: "priority_work_parked.count", Reader: probeReaderAB, Count: parkedB},
		{Query: refsQuery, Field: "linked_from", Reader: probeReaderA, Count: refsA},
		{Query: refsQuery, Field: "linked_from", Reader: probeReaderAB, Count: refsA + refsB},
	}, nil
}
