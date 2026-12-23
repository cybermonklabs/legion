package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/webhooksig"
)

var (
	recordedDir    = filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded")
	slackDir       = filepath.Join("..", "..", "..", "scripts", "fixtures", "slack")
	schemasDir     = "schemas"
	provisionalMix = filepath.Join("mix", "provisional-2026-12-07.json")
)

// shared is the corpus of the committed provisional mix at seed 1, made once for the tests that
// read a corpus, in a directory TestMain removes.
var shared struct {
	once sync.Once
	root string
	dir  string
	err  string
}

func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "webhook-corpus-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	shared.root = root
	code := testwait.Run(m)
	if err := os.RemoveAll(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

// generate runs the command with the committed payloads and schemas, which args may name others in
// place of, and answers its exit code and standard error.
func generate(args ...string) (int, string) {
	all := append([]string{"-payloads", recordedDir, "-slack", slackDir, "-schemas", schemasDir}, args...)
	var stdout, stderr bytes.Buffer
	code := run(all, &stdout, &stderr)
	return code, stderr.String()
}

func sharedCorpus(t *testing.T) string {
	t.Helper()
	shared.once.Do(func() {
		shared.dir = filepath.Join(shared.root, "provisional-seed-1")
		if code, stderr := generate("-mix", provisionalMix, "-seed", "1", "-out", shared.dir); code != 0 {
			shared.err = fmt.Sprintf("exit %d: %s", code, stderr)
		}
	})
	if shared.err != "" {
		t.Fatalf("the corpus of %s at seed 1: %s", provisionalMix, shared.err)
	}
	return shared.dir
}

const withActionRead = "testdata/prometheus/session-capture.json"

// builtReading is the reading sharedReadCorpus names in the mix it builds from withActionRead.
const builtReading = "the test read session-capture.json"

// sharedRead is the mix built from withActionRead and its corpus at seed 1, made once for the
// tests that read them, under shared.root, which TestMain removes.
var sharedRead struct {
	once sync.Once
	mix  string
	dir  string
	err  string
}

// sharedReadCorpus answers the path of the mix built from withActionRead and the directory of its
// corpus at seed 1.
func sharedReadCorpus(t *testing.T) (mixPath, dir string) {
	t.Helper()
	sharedRead.once.Do(func() {
		sharedRead.mix = filepath.Join(shared.root, "read-mix.json")
		sharedRead.dir = filepath.Join(shared.root, "read-mix-seed-1")
		var stdout, stderr bytes.Buffer
		if code := run([]string{"mix", "-read", withActionRead, "-reading", builtReading, "-out", sharedRead.mix}, &stdout, &stderr); code != 0 {
			sharedRead.err = fmt.Sprintf("the mix builder: exit %d: %s", code, stderr.String())
			return
		}
		if code, stderr := generate("-mix", sharedRead.mix, "-seed", "1", "-out", sharedRead.dir); code != 0 {
			sharedRead.err = fmt.Sprintf("the corpus of the built mix: exit %d: %s", code, stderr)
		}
	})
	if sharedRead.err != "" {
		t.Fatalf("the mix built from %s and its corpus at seed 1: %s", withActionRead, sharedRead.err)
	}
	return sharedRead.mix, sharedRead.dir
}

func readManifest(t *testing.T, dir string) manifest {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		t.Fatal(err)
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", manifestName, err)
	}
	return m
}

func readDeliveries(t *testing.T, dir string) []deliveryLine {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, deliveriesName))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []deliveryLine
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var line deliveryLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("%s line %d: %v", deliveriesName, len(lines)+1, err)
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

func readMix(path string) (*mixFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseMix(b)
}

// A mix built from the captured session-listener answer holds the read's pair shares under the
// listener's own event and action labels, its exclusions and its route histograms, names the
// reading and is not provisional, and a corpus made at it follows it (sharedReadCorpus). The
// expectations come from the read file itself, so another capture can replace it with no change
// here.
func TestAMixFileIsBuiltFromAReading(t *testing.T) {
	t.Parallel()
	mixPath, out := sharedReadCorpus(t)
	mix, err := readMix(mixPath)
	if err != nil {
		t.Fatal(err)
	}
	if mix.Provisional || mix.Reading != builtReading || !strings.Contains(strings.Join(mix.About, " "), filepath.Base(withActionRead)) {
		t.Errorf("the built mix: provisional %v, reading %q, about %q", mix.Provisional, mix.Reading, mix.About)
	}
	b, err := os.ReadFile(withActionRead)
	if err != nil {
		t.Fatal(err)
	}
	var answer promAnswer
	if err := json.Unmarshal(b, &answer); err != nil {
		t.Fatal(err)
	}
	counts, excluded := map[pairKey]float64{}, map[pairKey]float64{}
	reasons := map[pairKey]string{}
	buckets := map[string]map[float64]float64{}
	inf, deliveries := map[string]float64{}, map[string]float64{}
	original, retained := 0.0, 0.0
	for _, sample := range answer.Data.Result {
		if len(sample.Value) != 2 {
			t.Fatalf("series %s has no [time, value] pair", seriesText(sample.Metric))
		}
		var value string
		if err := json.Unmarshal(sample.Value[1], &value); err != nil {
			t.Fatal(err)
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatal(err)
		}
		route := sample.Metric["route"]
		if le, isBucket := sample.Metric["le"]; isBucket {
			bound, err := strconv.ParseFloat(le, 64)
			if err != nil {
				t.Fatal(err)
			}
			if math.IsInf(bound, 1) {
				inf[route] += n
				continue
			}
			if buckets[route] == nil {
				buckets[route] = map[float64]float64{}
			}
			buckets[route][bound] += n
			continue
		}
		if n == 0 {
			continue
		}
		key := pairKey{route, sample.Metric["event"], sample.Metric["action"]}
		reason := ""
		switch {
		case route == "github" && key.Action == "other":
			reason = "outside the listener's action list"
		case route == "github" && !hasUpstreamSchema(key.Event, key.Action):
			reason = "no schema at octokit/webhooks " + octokitCommit
		case route == "slack" && slackBodies[key.Event] == "":
			reason = "no generator body of Slack kind " + key.Event
		}
		original += n
		deliveries[route] += n
		if reason != "" {
			excluded[key] += n
			reasons[key] = reason
		} else {
			counts[key] += n
			retained += n
		}
	}
	if len(mix.Pairs) != len(counts) {
		t.Errorf("the mix holds %d pairs, the read %d", len(mix.Pairs), len(counts))
	}
	for _, p := range mix.Pairs {
		key := pairKey{p.Route, p.Event, p.Action}
		n, ok := counts[key]
		if want := n / retained; !ok || math.Abs(p.Share-want) > 1e-9 {
			t.Errorf("%s: share %v, the read's %v (present %v)", key, p.Share, want, ok)
		}
	}
	if len(mix.Excluded) != len(excluded) {
		t.Errorf("the mix excludes %d pairs, the read %d", len(mix.Excluded), len(excluded))
	}
	for _, p := range mix.Excluded {
		key := pairKey{p.Route, p.Event, p.Action}
		n, ok := excluded[key]
		if want := n / original; !ok || math.Abs(p.Share-want) > 1e-9 || p.Reason != reasons[key] {
			t.Errorf("excluded %+v, want original share %v and reason %q (present %v)", p, want, reasons[key], ok)
		}
	}
	if len(mix.Routes) != len(deliveries) {
		t.Errorf("the mix holds %d routes, the read %d", len(mix.Routes), len(deliveries))
	}
	for _, route := range mix.Routes {
		var bounds []float64
		for le := range buckets[route.Route] {
			bounds = append(bounds, le)
		}
		slices.Sort(bounds)
		if len(route.BodyBytes) != len(bounds) {
			t.Errorf("%s: %d buckets, the read %d", route.Route, len(route.BodyBytes), len(bounds))
			continue
		}
		for i, le := range bounds {
			want := buckets[route.Route][le] / inf[route.Route]
			if i == len(bounds)-1 {
				want = 1
			}
			if got := route.BodyBytes[i]; got.LE != le || math.Abs(got.Share-want) > 1e-9 {
				t.Errorf("%s bucket %d: %+v, want le %v and share %v", route.Route, i, got, le, want)
			}
		}
	}
	requireFollows(t, out, mix)
	if m := readManifest(t, out).Mix; m.Provisional || m.File != "read-mix.json" {
		t.Errorf("the manifest names the built mix %+v", m)
	}
}

// requireFollows holds the corpus in dir to mix: its share of each pair within 1 point, and each
// route with at least two deliveries at the histogram's nearest-rank p50 and p99 within 5%.
func requireFollows(t *testing.T, dir string, mix *mixFile) {
	t.Helper()
	counts := map[pairKey]int{}
	sizes := map[string][]int64{}
	total := 0
	for _, line := range readDeliveries(t, dir) {
		if line.Large {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(line.Body)))
		if err != nil {
			t.Fatal(err)
		}
		counts[pairKey{line.Route, line.Event, line.Action}]++
		sizes[line.Route] = append(sizes[line.Route], info.Size())
		total++
	}
	if total != corpusDeliveries {
		t.Fatalf("the corpus holds %d deliveries at the mix, want %d", total, corpusDeliveries)
	}
	inMix := map[pairKey]bool{}
	for _, p := range mix.Pairs {
		key := pairKey{p.Route, p.Event, p.Action}
		inMix[key] = true
		got := float64(counts[key]) / float64(total)
		if math.Abs(got-p.Share) > 0.01 {
			t.Errorf("%s: share %.4f, the mix's %.4f: more than 1 point apart", key, got, p.Share)
		}
	}
	for key := range counts {
		if !inMix[key] {
			t.Errorf("%s: %d deliveries of a pair the mix does not hold", key, counts[key])
		}
	}
	for _, route := range mix.Routes {
		got := sizes[route.Route]
		if len(got) < 2 {
			continue
		}
		slices.Sort(got)
		for _, q := range []float64{0.5, 0.99} {
			rank := int(math.Ceil(q*float64(len(got)))) - 1
			want := route.quantile(q)
			if diff := math.Abs(float64(got[rank])-want) / want; diff > 0.05 {
				t.Errorf("%s: p%g %d bytes, the mix's %.0f: %.1f%% apart, more than 5%%", route.Route, q*100, got[rank], want, diff*100)
			}
		}
	}
	if len(sizes["github"]) < 100 {
		t.Errorf("the corpus holds %d GitHub deliveries, too few to exercise dense-route sampling", len(sizes["github"]))
	}
}

// Every supplemental body is a signed check_run, padded only in output.text.
// The minute templates and the CI-lane volume stay outside the mixed distribution.
// If this test fails because it is brittle, delete it.
func TestTheCorpusHoldsItsLargeBodies(t *testing.T) {
	t.Parallel()
	dir := sharedCorpus(t)
	m := readManifest(t, dir)
	lines := readDeliveries(t, dir)
	if m.Deliveries != 10_000 || len(m.LargeBodies) != 291 || len(lines) != 10_291 ||
		len(lines) != m.Deliveries+len(m.LargeBodies) {
		t.Fatalf("manifest/index counts: %d mixed + %d large, %d lines, want 10,000 + 291", m.Deliveries, len(m.LargeBodies), len(lines))
	}
	source, err := os.ReadFile(filepath.Join(recordedDir, "check_run-completed.json"))
	if err != nil {
		t.Fatal(err)
	}
	sourceDoc, err := decodeJSON(source)
	if err != nil {
		t.Fatal(err)
	}
	sourceShape := compact(sourceDoc)
	sourceText, ok := lookup(sourceDoc, "check_run.output.text")
	original, isString := sourceText.(string)
	if !ok || (sourceText != nil && !isString) {
		t.Fatal("check_run-completed.json has no string or null output.text field")
	}
	files := map[string]manifestFile{}
	for _, file := range m.Files {
		files[file.Path] = file
	}
	listed := map[int]largeBody{}
	for _, entry := range m.LargeBodies {
		if _, duplicate := listed[entry.Delivery]; duplicate {
			t.Fatalf("large delivery %d is listed twice", entry.Delivery)
		}
		listed[entry.Delivery] = entry
	}
	var templates, phase []deliveryLine
	for i, line := range lines {
		if line.Delivery != i+1 {
			t.Fatalf("index line %d names delivery %d", i+1, line.Delivery)
		}
		if !line.Large {
			if _, exists := listed[line.Delivery]; exists || line.Phase != "" || line.Template {
				t.Errorf("mixed delivery %d has supplemental metadata", line.Delivery)
			}
			continue
		}
		entry, exists := listed[line.Delivery]
		if !exists || entry.Event != line.Event || entry.Bytes != line.Bytes ||
			entry.Phase != line.Phase || entry.Template != line.Template {
			t.Errorf("delivery %d: index and large-body inventory disagree: %+v", line.Delivery, entry)
		}
		delete(listed, line.Delivery)
		if line.Template {
			templates = append(templates, line)
		} else {
			phase = append(phase, line)
		}
	}
	if len(listed) != 0 {
		t.Fatalf("the manifest lists %d large bodies absent from the index", len(listed))
	}
	requireBody := func(t *testing.T, line deliveryLine) int64 {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(line.Body)))
		if err != nil {
			t.Fatal(err)
		}
		size := int64(len(body))
		file, exists := files[line.Body]
		if !exists || file.Bytes != size || file.SHA256 != sha256Hex(body) || line.Bytes != size {
			t.Errorf("delivery %d: actual size/hash disagree with index or manifest: %d bytes, %+v", line.Delivery, size, file)
		}
		if line.Route != "github" || line.Event != "check_run" || line.Action != "completed" || line.Phase != "ci-lane" {
			t.Errorf("delivery %d: route/event/action/phase = %q/%q/%q/%q", line.Delivery, line.Route, line.Event, line.Action, line.Phase)
		}
		h := line.Headers
		for name, want := range map[string]string{
			"Content-Type": "application/json", "X-GitHub-Event": "check_run",
			"X-GitHub-Hook-ID": "1000001", "X-GitHub-Hook-Installation-Target-Type": "integration",
			"X-GitHub-Hook-Installation-Target-ID": "1000002", "User-Agent": "GitHub-Hookshot/webhook-corpus",
		} {
			if h[name] != want {
				t.Errorf("delivery %d: %s = %q, want %q", line.Delivery, name, h[name], want)
			}
		}
		if h["X-GitHub-Delivery"] == "" || h["X-Slack-Signature"] != "" || h["X-Hub-Signature"] != "" {
			t.Errorf("delivery %d: wrong sender headers", line.Delivery)
		}
		if !webhooksig.Github(m.TestSecret, body, h["X-Hub-Signature-256"]) ||
			webhooksig.Github(m.TestSecret+"-not", body, h["X-Hub-Signature-256"]) {
			t.Errorf("delivery %d: signature does not verify exclusively with the manifest's secret", line.Delivery)
		}
		if size <= 512*1024 {
			t.Fatalf("delivery %d: %d bytes, want a body above 512 KiB", line.Delivery, size)
		}
		doc, err := decodeJSON(body)
		if err != nil {
			t.Fatalf("delivery %d: invalid JSON: %v", line.Delivery, err)
		}
		text, _ := lookup(doc, "check_run.output.text")
		padded, ok := text.(string)
		if !ok || !strings.HasPrefix(padded, original) || len(padded) <= len(original) {
			t.Fatalf("delivery %d: output.text is not the source text with padding appended", line.Delivery)
		}
		for _, c := range padded[len(original):] {
			if c != ' ' && (c < 'a' || c > 'z') {
				t.Fatalf("delivery %d: output.text padding contains %q", line.Delivery, c)
			}
		}
		if err := setField(doc, "check_run.output.text", sourceText); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(compact(doc), sourceShape) {
			t.Errorf("delivery %d changes fields other than check_run.output.text", line.Delivery)
		}
		return size
	}
	t.Run("minute templates", func(t *testing.T) {
		if len(templates) != 2 {
			t.Fatalf("got %d minute templates, want two", len(templates))
		}
		for i, line := range templates {
			want := []int64{2_097_152, 26_214_400}[i]
			if line.Delivery != 10_001+i || requireBody(t, line) != want || line.Bytes%(128*1024) != 0 {
				t.Errorf("minute template %d: delivery %d, %d bytes, want delivery %d and %d whole-chunk bytes", i, line.Delivery, line.Bytes, 10_001+i, want)
			}
		}
	})
	t.Run("CI-lane phase", func(t *testing.T) {
		if len(phase) != 289 {
			t.Fatalf("got %d phase deliveries, want 288 whole 2 MiB bodies and one remainder", len(phase))
		}
		meta := m.CILanePhase
		if meta.Minutes != 61 || meta.BodyBytes != 604_604_194 || meta.ChunkBytes != 131_072 ||
			meta.Source != "check_run-completed.json" || meta.SourceSHA256 != sha256Hex(source) ||
			meta.PaddingField != "check_run.output.text" {
			t.Errorf("CI-lane manifest metadata: %+v", meta)
		}
		var total, fullChunks, partial int64
		for i, line := range phase {
			size := requireBody(t, line)
			want := int64(2_097_152)
			if i == 288 {
				want = 624_418
			}
			if line.Delivery != 10_003+i || size != want {
				t.Errorf("phase body %d: delivery %d and %d bytes, want delivery %d and %d bytes", i, line.Delivery, size, 10_003+i, want)
			}
			remainder := size % 131_072
			if (i < 288 && remainder != 0) || (i == 288 && remainder != 100_130) {
				t.Errorf("phase body %d: final chunk %d bytes, only the last body's final chunk may be partial (100,130 bytes)", i, remainder)
			}
			total += size
			fullChunks += size / 131_072
			partial += remainder
		}
		if total != 604_604_194 || fullChunks != 4_612 || partial != 100_130 {
			t.Errorf("CI-lane actual bodies: %d bytes, %d full chunks + %d partial bytes, want 604,604,194 = 4,612*131,072 + 100,130", total, fullChunks, partial)
		}
		if total != meta.BodyBytes {
			t.Errorf("CI-lane actual total %d differs from manifest %d", total, meta.BodyBytes)
		}
	})
}
