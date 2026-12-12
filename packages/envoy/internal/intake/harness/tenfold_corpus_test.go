//go:build intake_harness && unix

package harness

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/loadtest/envoyload"
)

// The runtime descriptor of the staged corpus: the verified local directory the Job loaded it
// into and the SHA-256 of its manifest.json. Neither has a default, and neither is committed.
const (
	tenfoldCorpusDirEnv      = "CORPUS_DIR"
	tenfoldCorpusManifestEnv = "CORPUS_MANIFEST_SHA256"
)

// The generator's identity headers of a GitHub delivery that the stack's hook list does not name,
// and the headers that tenfoldGitHubHeaders gives each send in their place.
const (
	tenfoldHookHeader       = "X-GitHub-Hook-ID"
	tenfoldTargetIDHeader   = "X-GitHub-Hook-Installation-Target-ID"
	tenfoldTargetTypeHeader = "X-GitHub-Hook-Installation-Target-Type"
)

// tenfoldPhaseName, tenfoldPhaseEvent and tenfoldPhaseAction are the generator's labels of each
// supplemental line: the failing-CI-lane phase's check_run completed bodies.
const (
	tenfoldPhaseName   = "ci-lane"
	tenfoldPhaseEvent  = "check_run"
	tenfoldPhaseAction = "completed"
)

// tenfoldGeneratorManifest is the part of the generator's manifest.json the stage schedules from.
type tenfoldGeneratorManifest struct {
	Generator   string `json:"generator"`
	Seed        uint64 `json:"seed"`
	Deliveries  int    `json:"deliveries"`
	LargeBodies []struct {
		Delivery int    `json:"delivery"`
		Event    string `json:"event"`
		Bytes    int64  `json:"bytes"`
		Phase    string `json:"phase"`
		Template bool   `json:"template"`
	} `json:"large_bodies"`
	CILanePhase *struct {
		Minutes      int    `json:"minutes"`
		BodyBytes    int64  `json:"body_bytes"`
		ChunkBytes   int64  `json:"chunk_bytes"`
		Source       string `json:"source"`
		SourceSHA256 string `json:"source_sha256"`
		PaddingField string `json:"padding_field"`
	} `json:"ci_lane_phase"`
	Files []struct {
		Path   string `json:"path"`
		Bytes  int64  `json:"bytes"`
		SHA256 string `json:"sha256"`
	} `json:"files"`
}

// tenfoldGeneratorLine is one line of the generator's deliveries.jsonl.
type tenfoldGeneratorLine struct {
	Delivery int               `json:"delivery"`
	Route    string            `json:"route"`
	Event    string            `json:"event"`
	Action   string            `json:"action"`
	Large    bool              `json:"large"`
	Phase    string            `json:"phase"`
	Template bool              `json:"template"`
	Body     string            `json:"body"`
	Bytes    int64             `json:"bytes"`
	Headers  map[string]string `json:"headers"`
}

// tenfoldBody is one supplemental body the stage sends itself: its generator line, its verified
// bytes and their SHA-256.
type tenfoldBody struct {
	Line   tenfoldGeneratorLine
	Bytes  []byte
	SHA256 string
}

// tenfoldSlackBody is one verified Slack body of the mix with the byte span of its event_id's
// value, which each send of the stage's Slack feed replaces with an id of its own.
type tenfoldSlackBody struct {
	File          string
	SHA256        string
	Bytes         []byte
	IDStart       int
	IDEnd         int
	SourceEventID string
}

// tenfoldCorpus is everything the stage sends, from one verified snapshot of the staged corpus.
type tenfoldCorpus struct {
	ManifestSHA256 string
	Name           string
	// ViewDir is the GitHub-only version 1 corpus the ordinary replay reads.
	ViewDir string
	// Templates are the 2 MiB and the 25 MiB minute templates, in that order.
	Templates []tenfoldBody
	// Volume is the phase's volume bodies, in delivery order.
	Volume []tenfoldBody
	// Slack is each Slack body of the mix.
	Slack []tenfoldSlackBody
	// Minutes is ci_lane_phase.minutes, the length of the failing-lane window.
	Minutes int
	// Evidence is the selection, schedule and identity transformations, written to the run.
	Evidence map[string]any
}

// tenfoldLoadCorpus verifies the staged corpus once through envoyload.LoadAndVerifyCorpus, checks
// manifest.json against the run's descriptor, and builds from that one snapshot: the GitHub-only
// view of the deliveries at the mix (the ordinary replay leaves supplemental lines out), the
// supplemental schedule the generator's manifest and deliveries.jsonl give, and the Slack bodies
// of the mix. It writes no body the corpus does not hold and generates none: every byte sent is a
// verified corpus byte, but for the identity headers and Slack event ids the evidence records.
func tenfoldLoadCorpus(t testing.TB, viewDir string) *tenfoldCorpus {
	t.Helper()
	dir := os.Getenv(tenfoldCorpusDirEnv)
	wantManifest := os.Getenv(tenfoldCorpusManifestEnv)
	if dir == "" || wantManifest == "" {
		t.Fatalf("ip-v-tenfold needs the staged corpus: set %s to its verified local directory and %s to its manifest.json SHA-256", tenfoldCorpusDirEnv, tenfoldCorpusManifestEnv)
	}
	manifest, files, err := envoyload.LoadAndVerifyCorpus(dir)
	if err != nil {
		t.Fatalf("verify the staged corpus: %v", err)
	}
	raw := files["manifest.json"]
	sum := sha256.Sum256(raw)
	gotManifest := hex.EncodeToString(sum[:])
	if gotManifest != wantManifest {
		t.Fatalf("the corpus manifest.json has SHA-256 %s; the run's descriptor names %s", gotManifest, wantManifest)
	}
	var generator tenfoldGeneratorManifest
	if err := json.Unmarshal(raw, &generator); err != nil {
		t.Fatalf("read the generator's manifest.json: %v", err)
	}
	if generator.Generator == "" || generator.CILanePhase == nil {
		t.Fatalf("the corpus is not the generator's form with a ci_lane_phase: generator %q, ci_lane_phase present %t", generator.Generator, generator.CILanePhase != nil)
	}
	corpus := &tenfoldCorpus{ManifestSHA256: gotManifest, Name: manifest.Name, ViewDir: viewDir, Minutes: generator.CILanePhase.Minutes}
	view := tenfoldGitHubView(t, manifest, files, viewDir)
	schedule := tenfoldSupplemental(t, generator, files)
	corpus.Templates, corpus.Volume = schedule.templates, schedule.volume
	corpus.Slack = tenfoldSlackBodies(t, manifest, files)
	slack := make([]map[string]any, 0, len(corpus.Slack))
	for _, body := range corpus.Slack {
		slack = append(slack, map[string]any{"body_file": body.File, "body_sha256": body.SHA256, "bytes": len(body.Bytes),
			"event_id_byte_span": []int{body.IDStart, body.IDEnd}, "source_event_id": body.SourceEventID})
	}
	corpus.Evidence = map[string]any{
		"corpus_name":            manifest.Name,
		"manifest_sha256":        gotManifest,
		"generator":              generator.Generator,
		"generator_seed":         generator.Seed,
		"deliveries_at_mix":      generator.Deliveries,
		"github_view":            view,
		"supplemental":           schedule.evidence,
		"slack_feed_bodies":      slack,
		"slack_feed_transform":   "each send replaces the bytes of the body's event_id value, and nothing else, with tenfold-<run>-<n>; the receiver's sender id is that event_id",
		"github_identity_change": tenfoldIdentityEvidence(),
	}
	return corpus
}

// tenfoldIdentityEvidence records the request metadata the stage changes on every GitHub send.
func tenfoldIdentityEvidence() map[string]any {
	return map[string]any{
		"replaced_headers": map[string]string{
			tenfoldHookHeader:       GitHubHookID,
			tenfoldTargetIDHeader:   GitHubAppID,
			tenfoldTargetTypeHeader: "integration",
		},
		"reason":             "the stack's hook list names one App hook, GitHubHookID with App GitHubAppID; the generator's test hook is on no list, and the CI lane publishes only for the listed App's hook",
		"per_send_headers":   "X-GitHub-Delivery is a new id and X-Hub-Signature-256 the HMAC of the exact body under the receiver's secret, as envoyload.ReplayCorpus sends",
		"body_bytes_changed": false,
	}
}

// tenfoldGitHubView writes a version 1 corpus of every GitHub delivery at the mix, so the
// replay's rate is GitHub's own while preserving the full provisional mix unmodified. Each body
// is byte for byte from the verified snapshot, and each delivery's headers are the corpus's but
// for the identity headers tenfoldIdentityEvidence names. Each body file keeps its corpus path
// and SHA-256. It answers the view's evidence.
func tenfoldGitHubView(t testing.TB, manifest envoyload.CorpusManifest, files map[string][]byte, dir string) map[string]any {
	t.Helper()
	view := envoyload.CorpusManifest{Schema: 1, Source: "ip-v-tenfold-github-view"}
	written := map[string]bool{}
	slackLeft := 0
	var large []map[string]any
	for _, d := range manifest.Deliveries {
		if d.Route != "/webhook/github" {
			slackLeft++
			continue
		}
		body, ok := files[d.BodyFile]
		if !ok {
			t.Fatalf("the verified snapshot holds no %s", d.BodyFile)
		}
		if int64(len(body)) > delivery.InlineLimit {
			large = append(large, map[string]any{"body_file": d.BodyFile, "event": d.Event, "action": d.Action, "bytes": len(body), "sha256": d.BodySHA256})
		}
		headers := make(map[string]string, len(d.Headers))
		for key, value := range d.Headers {
			headers[key] = value
		}
		headers[tenfoldHookHeader] = GitHubHookID
		headers[tenfoldTargetIDHeader] = GitHubAppID
		headers[tenfoldTargetTypeHeader] = "integration"
		d.Headers = headers
		view.Deliveries = append(view.Deliveries, d)
		if !written[d.BodyFile] {
			written[d.BodyFile] = true
			view.Files = append(view.Files, envoyload.CorpusFileEntry{Path: d.BodyFile, SHA256: d.BodySHA256, Bytes: int64(len(body))})
			target := filepath.Join(dir, filepath.FromSlash(d.BodyFile))
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(view.Deliveries) == 0 {
		t.Fatal("the corpus holds no GitHub delivery at the mix")
	}
	sum := sha256.Sum256(mustJSON(t, view.Deliveries))
	view.Name = "ip-v-tenfold-github-" + hex.EncodeToString(sum[:])[:16]
	data, err := json.MarshalIndent(view, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	// The replay verifies the view again before each segment; this read proves the view now.
	if _, _, err := envoyload.LoadAndVerifyCorpus(dir); err != nil {
		t.Fatalf("verify the GitHub-only view: %v", err)
	}
	viewSum := sha256.Sum256(data)
	return map[string]any{
		"name":                                 view.Name,
		"manifest_sha256":                      hex.EncodeToString(viewSum[:]),
		"github_deliveries":                    len(view.Deliveries),
		"body_files":                           len(view.Files),
		"slack_deliveries_left_out":            slackLeft,
		"github_bodies_above_512_kib_included": large,
		"selection":                            "every delivery at the mix whose route is /webhook/github, in the snapshot's order; supplemental lines are not at the mix and are scheduled apart",
		"replay_rate_counts_route":             "/webhook/github only",
		"source_corpus_name":                   manifest.Name,
		"source_deliveries_at_the_mix":         len(manifest.Deliveries),
	}
}

// tenfoldSchedule is the supplemental schedule read from the generator's manifest and index.
type tenfoldSchedule struct {
	templates []tenfoldBody
	volume    []tenfoldBody
	evidence  map[string]any
}

// tenfoldSupplemental reads the supplemental lines from the verified deliveries.jsonl and holds
// them to the generator's manifest: one large_bodies entry for each line, every line a check_run
// completed body of the ci-lane phase above 512 KiB, two minute templates of 2 MiB and 25 MiB of
// whole chunks, and volume bodies whose bytes sum to ci_lane_phase.body_bytes, each of whole
// chunks but the last. It refuses any difference rather than send another schedule.
func tenfoldSupplemental(t testing.TB, m tenfoldGeneratorManifest, files map[string][]byte) tenfoldSchedule {
	t.Helper()
	phase := m.CILanePhase
	if phase.Minutes <= 0 || phase.ChunkBytes <= 0 || phase.BodyBytes <= 0 {
		t.Fatalf("ci_lane_phase gives %d minutes, %d-byte chunks and %d bytes", phase.Minutes, phase.ChunkBytes, phase.BodyBytes)
	}
	entries := map[int]int{}
	for i, entry := range m.LargeBodies {
		if _, twice := entries[entry.Delivery]; twice {
			t.Fatalf("large_bodies names delivery %d twice", entry.Delivery)
		}
		entries[entry.Delivery] = i
	}
	index, ok := files["deliveries.jsonl"]
	if !ok {
		t.Fatal("the verified snapshot holds no deliveries.jsonl")
	}
	var schedule tenfoldSchedule
	var volumeBytes int64
	seen := 0
	for n, line := range bytes.Split(bytes.TrimSuffix(index, []byte{'\n'}), []byte{'\n'}) {
		var d tenfoldGeneratorLine
		if err := json.Unmarshal(line, &d); err != nil {
			t.Fatalf("deliveries.jsonl line %d: %v", n+1, err)
		}
		if !d.Large && d.Phase == "" {
			continue
		}
		seen++
		at, listed := entries[d.Delivery]
		if !listed {
			t.Fatalf("supplemental delivery %d has no large_bodies entry", d.Delivery)
		}
		entry := m.LargeBodies[at]
		body, ok := files[d.Body]
		if !ok {
			t.Fatalf("the verified snapshot holds no %s", d.Body)
		}
		switch {
		case !d.Large || d.Phase != tenfoldPhaseName || d.Route != "github" || d.Event != tenfoldPhaseEvent || d.Action != tenfoldPhaseAction:
			t.Fatalf("supplemental delivery %d is %s/%s/%s large=%t phase %q, not github/%s/%s of phase %s", d.Delivery, d.Route, d.Event, d.Action, d.Large, d.Phase, tenfoldPhaseEvent, tenfoldPhaseAction, tenfoldPhaseName)
		case entry.Event != d.Event || entry.Bytes != d.Bytes || entry.Phase != d.Phase || entry.Template != d.Template:
			t.Fatalf("supplemental delivery %d differs from its large_bodies entry: line %+v, entry %+v", d.Delivery, d, entry)
		case int64(len(body)) != d.Bytes || d.Bytes <= delivery.InlineLimit:
			t.Fatalf("supplemental delivery %d has %d bytes (line %d), not one body above %d bytes", d.Delivery, len(body), d.Bytes, delivery.InlineLimit)
		}
		sum := sha256.Sum256(body)
		item := tenfoldBody{Line: d, Bytes: body, SHA256: hex.EncodeToString(sum[:])}
		if d.Template {
			schedule.templates = append(schedule.templates, item)
		} else {
			schedule.volume = append(schedule.volume, item)
			volumeBytes += d.Bytes
		}
	}
	if seen != len(m.LargeBodies) {
		t.Fatalf("deliveries.jsonl has %d supplemental lines and large_bodies %d entries", seen, len(m.LargeBodies))
	}
	slices.SortFunc(schedule.templates, func(a, b tenfoldBody) int { return int(a.Line.Bytes - b.Line.Bytes) })
	slices.SortFunc(schedule.volume, func(a, b tenfoldBody) int { return a.Line.Delivery - b.Line.Delivery })
	if len(schedule.templates) != 2 || schedule.templates[0].Line.Bytes != 2<<20 || schedule.templates[1].Line.Bytes != 25<<20 {
		sizes := []int64{}
		for _, template := range schedule.templates {
			sizes = append(sizes, template.Line.Bytes)
		}
		t.Fatalf("the corpus's minute templates are %v bytes, not one of 2 MiB and one of 25 MiB", sizes)
	}
	for _, template := range schedule.templates {
		if template.Line.Bytes%phase.ChunkBytes != 0 {
			t.Fatalf("minute template %d of %d bytes is not whole %d-byte chunks", template.Line.Delivery, template.Line.Bytes, phase.ChunkBytes)
		}
	}
	if len(schedule.volume) == 0 || volumeBytes != phase.BodyBytes {
		t.Fatalf("the phase's %d volume bodies hold %d bytes; ci_lane_phase.body_bytes is %d", len(schedule.volume), volumeBytes, phase.BodyBytes)
	}
	for i, body := range schedule.volume[:len(schedule.volume)-1] {
		if body.Line.Bytes%phase.ChunkBytes != 0 {
			t.Fatalf("volume body %d (delivery %d) of %d bytes is not whole chunks, and only the last may end in a partial chunk", i, body.Line.Delivery, body.Line.Bytes)
		}
	}
	list := func(bodies []tenfoldBody) []map[string]any {
		out := make([]map[string]any, 0, len(bodies))
		for _, body := range bodies {
			out = append(out, map[string]any{"delivery": body.Line.Delivery, "body": body.Line.Body, "bytes": body.Line.Bytes, "sha256": body.SHA256})
		}
		return out
	}
	pairBytes := int64(phase.Minutes) * (schedule.templates[0].Line.Bytes + schedule.templates[1].Line.Bytes)
	schedule.evidence = map[string]any{
		"phase":                      tenfoldPhaseName,
		"minutes":                    phase.Minutes,
		"chunk_bytes":                phase.ChunkBytes,
		"volume_body_bytes":          volumeBytes,
		"padding_source":             phase.Source,
		"padding_source_sha256":      phase.SourceSHA256,
		"padding_field":              phase.PaddingField,
		"templates":                  list(schedule.templates),
		"volume":                     list(schedule.volume),
		"template_rule":              "each template once each minute of the failing-lane window: one pair a minute",
		"volume_rule":                "each volume body once over the same window, evenly spaced",
		"failing_lane_pairs":         phase.Minutes,
		"failing_lane_pair_bytes":    pairBytes,
		"failing_lane_total_bytes":   pairBytes + volumeBytes,
		"failing_lane_deliveries":    2*phase.Minutes + len(schedule.volume),
		"other_phases_template_rule": "the same two templates once each minute of every other minute of the run, the check's one 2 MiB and one 25 MiB body each minute",
	}
	return schedule
}

// tenfoldSlackBodies takes each verified Slack body of the mix and the byte span of its
// top-level event_id value: the one field each send of the Slack feed replaces.
func tenfoldSlackBodies(t testing.TB, manifest envoyload.CorpusManifest, files map[string][]byte) []tenfoldSlackBody {
	t.Helper()
	var out []tenfoldSlackBody
	for _, d := range manifest.Deliveries {
		if d.Route != "/webhook/slack" {
			continue
		}
		body := files[d.BodyFile]
		var top struct {
			Type    string `json:"type"`
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(body, &top); err != nil || top.Type != "event_callback" || top.EventID == "" {
			t.Fatalf("Slack body %s is no event_callback with an event_id: %v", d.BodyFile, err)
		}
		start, end, err := tenfoldEventIDSpan(body, top.EventID)
		if err != nil {
			t.Fatalf("Slack body %s: %v", d.BodyFile, err)
		}
		slack := tenfoldSlackBody{File: d.BodyFile, SHA256: d.BodySHA256, Bytes: body, IDStart: start, IDEnd: end, SourceEventID: top.EventID}
		// The feed's sends are read back by their envelopes on notifications.slack, so each body
		// must map to at least one envelope the processor publishes, as its Slack route maps it.
		var payload map[string]any
		probe := "tenfold-probe-0"
		if err := json.Unmarshal(tenfoldSlackSend(slack, probe), &payload); err != nil {
			t.Fatalf("Slack body %s with its event_id replaced: %v", d.BodyFile, err)
		}
		valid := 0
		for _, item := range contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: payload, EventID: probe, TraceID: probe}) {
			if item.Validate() == nil && item.SourceEventID == probe {
				valid++
			}
		}
		if valid == 0 {
			t.Fatalf("Slack body %s maps to no valid envelope carrying its event_id, so the Slack feed could not be read back", d.BodyFile)
		}
		out = append(out, slack)
	}
	if len(out) == 0 {
		t.Fatal("the corpus holds no Slack body at the mix for the Slack feed")
	}
	return out
}

// tenfoldEventIDSpan finds the one "event_id":"<id>" member of body, compact or spaced as the
// generator writes it, and answers the span of the id's bytes.
func tenfoldEventIDSpan(body []byte, id string) (int, int, error) {
	quoted, err := json.Marshal(id)
	if err != nil {
		return 0, 0, err
	}
	key := []byte(`"event_id"`)
	found := -1
	for at := 0; ; {
		i := bytes.Index(body[at:], key)
		if i < 0 {
			break
		}
		i += at
		rest := bytes.TrimLeft(body[i+len(key):], " \t\r\n")
		if len(rest) > 0 && rest[0] == ':' {
			value := bytes.TrimLeft(rest[1:], " \t\r\n")
			if bytes.HasPrefix(value, quoted) {
				if found >= 0 {
					return 0, 0, errors.New("event_id appears more than once")
				}
				found = len(body) - len(value) + 1
			}
		}
		at = i + len(key)
	}
	if found < 0 {
		return 0, 0, fmt.Errorf("no event_id member with the value %q", id)
	}
	return found, found + len(quoted) - 2, nil
}

// tenfoldSlackSend is body with its event_id's bytes replaced by id, which must need no escape.
func tenfoldSlackSend(body tenfoldSlackBody, id string) []byte {
	out := make([]byte, 0, len(body.Bytes)-(body.IDEnd-body.IDStart)+len(id))
	out = append(out, body.Bytes[:body.IDStart]...)
	out = append(out, id...)
	return append(out, body.Bytes[body.IDEnd:]...)
}

// tenfoldGitHubHeaders is a supplemental line's headers as sent: the generator's, but for the
// identity headers tenfoldIdentityEvidence names and the per-send delivery id and signature,
// which the sender sets.
func tenfoldGitHubHeaders(line tenfoldGeneratorLine) map[string]string {
	headers := map[string]string{}
	for key, value := range line.Headers {
		switch strings.ToLower(key) {
		case "x-hub-signature-256", "x-hub-signature", "x-github-delivery":
			continue
		}
		headers[key] = value
	}
	headers[tenfoldHookHeader] = GitHubHookID
	headers[tenfoldTargetIDHeader] = GitHubAppID
	headers[tenfoldTargetTypeHeader] = "integration"
	headers["X-GitHub-Event"] = line.Event
	headers["Content-Type"] = "application/json"
	return headers
}

func mustJSON(t testing.TB, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// tenfoldBodyName is a supplemental body's base name for the evidence.
func tenfoldBodyName(body tenfoldBody) string { return path.Base(body.Line.Body) }
