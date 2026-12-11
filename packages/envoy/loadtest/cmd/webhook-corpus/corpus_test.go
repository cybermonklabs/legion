package main

//ci:reads packages/envoy/scripts/fixtures/github/recorded/** sharedCorpus, sharedReadCorpus, TestTheSameMixAndSeedGiveTheSameCorpus, TestAProvisionalMixIsNamedSoInTheManifest and the refusal tests generate corpora from the recorded GitHub payloads; TestADerivedPayloadThatFailsItsSchemaIsRefused and TestTheManifestNamesEachDerivedPayload derive from them
//ci:reads packages/envoy/scripts/fixtures/slack/** sharedCorpus, sharedReadCorpus, TestTheSameMixAndSeedGiveTheSameCorpus, TestAProvisionalMixIsNamedSoInTheManifest and TestTheGeneratorRefusesATokenShapedString generate the corpus's Slack deliveries from Slack's published bodies

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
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
	code := m.Run()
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

// treeFiles lists every file under dir by its slash path relative to dir, sorted.
func treeFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(at string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, at)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

func readMix(path string) (*mixFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseMix(b)
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256Hex(b)
}

// Two runs of one mix file, the committed payloads and one seed, into two directories, write the
// same files with the same bytes.
func TestTheSameMixAndSeedGiveTheSameCorpus(t *testing.T) {
	t.Parallel()
	first := sharedCorpus(t)
	second := filepath.Join(t.TempDir(), "again")
	if code, stderr := generate("-mix", provisionalMix, "-seed", "1", "-out", second); code != 0 {
		t.Fatalf("the second run: exit %d: %s", code, stderr)
	}
	a, b := treeFiles(t, first), treeFiles(t, second)
	if !slices.Equal(a, b) {
		t.Fatalf("the two runs wrote different files: %d and %d", len(a), len(b))
	}
	if len(a) != 10_301 {
		t.Fatalf("a run wrote %d files, want 10,291 bodies, eight derived payloads, the index and the manifest", len(a))
	}
	var differ []string
	for _, rel := range a {
		x, err := os.ReadFile(filepath.Join(first, rel))
		if err != nil {
			t.Fatal(err)
		}
		y, err := os.ReadFile(filepath.Join(second, rel))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(x, y) {
			differ = append(differ, rel)
		}
	}
	if len(differ) > 0 {
		t.Errorf("%d files differ between the two runs, the first %s", len(differ), differ[0])
	}
}

// The corpus's deliveries by route, event and action are the mix's shares within 1 point.
// Each route with at least two bodies has nearest-rank p50 and p99 within 5% of its histogram,
// including the provisional mix's three Slack deliveries.
func TestTheCorpusFollowsItsMixFile(t *testing.T) {
	t.Parallel()
	dir := sharedCorpus(t)
	mix, err := readMix(provisionalMix)
	if err != nil {
		t.Fatal(err)
	}
	requireFollows(t, dir, mix)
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

// Every delivery's body is the file the manifest names with its sha256, and every file of the
// corpus is in the manifest. Each GitHub delivery carries the headers GitHub sends and verifies
// with the manifest's test secret under internal/verify's check, and so does each Slack
// delivery, at its own timestamp; another secret verifies none.
func TestEveryCorpusDeliveryVerifiesWithTheManifestsSecret(t *testing.T) {
	t.Parallel()
	dir := sharedCorpus(t)
	m := readManifest(t, dir)
	if m.TestSecret == "" {
		t.Fatal("the manifest names no test secret")
	}
	listed := map[string]string{}
	for _, f := range m.Files {
		listed[f.Path] = f.SHA256
	}
	var unlisted []string
	for _, rel := range treeFiles(t, dir) {
		if rel == manifestName {
			continue
		}
		want, ok := listed[rel]
		if !ok {
			unlisted = append(unlisted, rel)
			continue
		}
		if got := fileSHA256(t, filepath.Join(dir, filepath.FromSlash(rel))); got != want {
			t.Errorf("%s: sha256 %s, the manifest's %s", rel, got, want)
		}
		delete(listed, rel)
	}
	if len(unlisted) > 0 || len(listed) > 0 {
		t.Errorf("files the manifest does not list: %v; listed files the corpus does not hold: %d", unlisted, len(listed))
	}
	ids := map[string]bool{}
	lines := readDeliveries(t, dir)
	for _, line := range lines {
		body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(line.Body)))
		if err != nil {
			t.Fatal(err)
		}
		h := line.Headers
		switch line.Route {
		case "github":
			if !verify.Github(m.TestSecret, body, h["X-Hub-Signature-256"]) {
				t.Errorf("delivery %d: its signature does not verify with the manifest's secret", line.Delivery)
			}
			if h["X-GitHub-Event"] != line.Event || h["Content-Type"] != "application/json" {
				t.Errorf("delivery %d: event header %q and content type %q, want %q and application/json", line.Delivery, h["X-GitHub-Event"], h["Content-Type"], line.Event)
			}
			for _, name := range []string{"X-GitHub-Hook-ID", "X-GitHub-Hook-Installation-Target-Type", "X-GitHub-Hook-Installation-Target-ID", "User-Agent"} {
				if h[name] == "" {
					t.Errorf("delivery %d: no %s", line.Delivery, name)
				}
			}
			id := h["X-GitHub-Delivery"]
			if id == "" || ids[id] {
				t.Errorf("delivery %d: delivery id %q is empty or another delivery's", line.Delivery, id)
			}
			ids[id] = true
		case "slack":
			ts := h["X-Slack-Request-Timestamp"]
			at, err := strconv.ParseInt(ts, 10, 64)
			if err != nil {
				t.Fatalf("delivery %d: timestamp %q: %v", line.Delivery, ts, err)
			}
			if !verify.Slack(m.TestSecret, body, ts, h["X-Slack-Signature"], time.Unix(at, 0)) {
				t.Errorf("delivery %d: its Slack signature does not verify with the manifest's secret", line.Delivery)
			}
		default:
			t.Errorf("delivery %d: route %q", line.Delivery, line.Route)
		}
	}
	if len(lines) != 10_291 || m.Deliveries != 10_000 || len(m.LargeBodies) != 291 ||
		len(lines) != m.Deliveries+len(m.LargeBodies) {
		t.Errorf("index %d lines, manifest %d mixed deliveries and %d large bodies, want 10,000 + 291", len(lines), m.Deliveries, len(m.LargeBodies))
	}
	first, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(lines[0].Body)))
	if err != nil {
		t.Fatal(err)
	}
	if lines[0].Route == "github" && verify.Github(m.TestSecret+"-not", first, lines[0].Headers["X-Hub-Signature-256"]) {
		t.Error("the first delivery verifies with another secret too")
	}
}

// Every supplemental body is a signed check_run, padded only in output.text.
// The minute templates and the CI-lane volume stay outside the mixed distribution.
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
		if !verify.Github(m.TestSecret, body, h["X-Hub-Signature-256"]) ||
			verify.Github(m.TestSecret+"-not", body, h["X-Hub-Signature-256"]) {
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

// The manifest of the committed mix names it, its sha256 and that it is provisional, and the
// mix's ratio of the deliveries that publish nothing is the one its capture gives: each check run
// one created and one completed delivery, each check suite of github-actions one completed, and
// each head one check_suite requested. A copy of the mix that is not provisional is named so.
func TestAProvisionalMixIsNamedSoInTheManifest(t *testing.T) {
	t.Parallel()
	m := readManifest(t, sharedCorpus(t))
	if !m.Mix.Provisional || m.Mix.File != filepath.Base(provisionalMix) || m.Mix.SHA256 != fileSHA256(t, provisionalMix) {
		t.Errorf("the manifest names the mix %+v, want %s, provisional, with its sha256", m.Mix, filepath.Base(provisionalMix))
	}
	mix, err := readMix(provisionalMix)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mix.Reading, "Provisional") || !strings.Contains(strings.Join(mix.About, " "), "testdata/ratio") {
		t.Errorf("the mix's own text does not say it is provisional and built from testdata/ratio: %q", mix.Reading)
	}
	if len(mix.Excluded) != 1 {
		t.Fatalf("provisional exclusions: %+v, want issues status_changed", mix.Excluded)
	}
	excluded := mix.Excluded[0]
	wantExcludedShare := (12892939.0 / 12896602) * 0.09 * (2.0 / 2338)
	if excluded.Route != "github" || excluded.Event != "issues" || excluded.Action != "status_changed" ||
		math.Abs(excluded.Share-wantExcludedShare) > 1e-15 || !strings.Contains(excluded.Reason, octokitCommit) {
		t.Errorf("provisional exclusion %+v, want issues status_changed at original share %.17g", excluded, wantExcludedShare)
	}

	var runs []struct {
		SHA   string         `json:"sha"`
		Total int            `json:"total_count"`
		ByApp map[string]int `json:"check_runs_by_app"`
	}
	var suites []struct {
		SHA   string         `json:"sha"`
		Total int            `json:"total_count"`
		ByApp map[string]int `json:"check_suites_by_app"`
	}
	for name, into := range map[string]any{"check-runs.json": &runs, "check-suites.json": &suites} {
		b, err := os.ReadFile(filepath.Join("testdata", "ratio", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, into); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	checkRuns, actionsSuites := 0, 0
	for i, head := range runs {
		sum := 0
		for _, n := range head.ByApp {
			sum += n
		}
		if sum != head.Total || suites[i].SHA != head.SHA {
			t.Errorf("head %s: %d check runs by App of %d, or its suites are another head's (%s)", head.SHA, sum, head.Total, suites[i].SHA)
		}
		checkRuns += head.Total
		actionsSuites += suites[i].ByApp["github-actions"]
	}
	want := map[pairKey]int{
		{"github", "check_run", "created"}:     checkRuns,
		{"github", "check_run", "completed"}:   checkRuns,
		{"github", "check_suite", "completed"}: actionsSuites,
		{"github", "check_suite", "requested"}: len(runs),
	}
	for _, p := range mix.Pairs {
		key := pairKey{p.Route, p.Event, p.Action}
		if got := p.Basis["ratio"]; got != want[key] {
			t.Errorf("%s: the mix's ratio basis %d, the capture gives %d", key, got, want[key])
		}
	}

	b, err := os.ReadFile(provisionalMix)
	if err != nil {
		t.Fatal(err)
	}
	settled := bytes.Replace(b, []byte(`"provisional": true`), []byte(`"provisional": false`), 1)
	if bytes.Equal(settled, b) {
		t.Fatal("the mix holds no provisional mark to clear")
	}
	copyPath := filepath.Join(t.TempDir(), "settled.json")
	if err := os.WriteFile(copyPath, settled, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "corpus")
	if code, stderr := generate("-mix", copyPath, "-seed", "1", "-out", out); code != 0 {
		t.Fatalf("the settled copy: exit %d: %s", code, stderr)
	}
	if got := readManifest(t, out).Mix; got.Provisional || got.File != "settled.json" {
		t.Errorf("the manifest of a settled mix names it %+v, want settled.json, not provisional", got)
	}
}

// The committed provisional mix keeps the listener's labels: GitHub push with the action none,
// and Slack's message kind with the action none. A copy, relabelled in its decoded JSON and
// encoded again by encodeMix, that brings back the empty action or names a Slack inner event and
// action is refused by parseMix, naming the pair, and the generator writes no manifest of it; a
// copy with Slack's other kind, mention, parses.
func TestAMixFileUsesTheListenersLabels(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(provisionalMix)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseMix(b); err != nil {
		t.Fatalf("the committed provisional mix: %v", err)
	}
	push := pairKey{"github", "push", "none"}
	message := pairKey{"slack", "message", "none"}
	excluded := pairKey{"github", "issues", "status_changed"}
	for _, row := range []struct {
		name          string
		old           pairKey // the committed pair to relabel, an exclusion where excluded is set
		excluded      bool
		event, action string
		refusal       string
	}{
		{name: "push with an empty action", old: push, event: "push", action: "", refusal: "github/push/: "},
		{name: "Slack's inner event and action", old: message, event: "event_callback", action: "reaction_added", refusal: "slack/event_callback/reaction_added: "},
		{name: "Slack's outer event with action none", old: message, event: "event_callback", action: "none", refusal: "slack/event_callback/none: "},
		{name: "Slack's message with a payload action", old: message, event: "message", action: "reaction_added", refusal: "slack/message/reaction_added: "},
		{name: "Slack's message with an empty action", old: message, event: "message", action: "", refusal: "slack/message/: "},
		{name: "an exclusion with an empty action", old: excluded, excluded: true, event: "issues", action: "", refusal: "excluded github/issues/: "},
		{name: "Slack's mention kind", old: message, event: "mention", action: "none"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mix mixFile
			if err := json.Unmarshal(b, &mix); err != nil {
				t.Fatal(err)
			}
			relabelled := false
			if row.excluded {
				for i := range mix.Excluded {
					p := &mix.Excluded[i]
					if (pairKey{p.Route, p.Event, p.Action}) == row.old {
						p.Event, p.Action = row.event, row.action
						relabelled = true
					}
				}
			} else {
				for i := range mix.Pairs {
					p := &mix.Pairs[i]
					if (pairKey{p.Route, p.Event, p.Action}) == row.old {
						p.Event, p.Action = row.event, row.action
						relabelled = true
					}
				}
			}
			if !relabelled {
				t.Fatalf("%s holds no %s to relabel", provisionalMix, row.old)
			}
			planted, err := encodeMix(&mix)
			if err != nil {
				t.Fatal(err)
			}
			_, err = parseMix(planted)
			if row.refusal == "" {
				if err != nil {
					t.Errorf("parseMix: %v, want the copy to parse", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("parseMix: %v, want a refusal naming %q", err, row.refusal)
			}
			dir := t.TempDir()
			mixPath := filepath.Join(dir, "planted.json")
			if err := os.WriteFile(mixPath, planted, 0o600); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "corpus")
			if code, stderr := generate("-mix", mixPath, "-seed", "1", "-out", out); code != 1 || !strings.Contains(stderr, row.refusal) {
				t.Errorf("the generator: exit %d, want 1 naming %q; stderr:\n%s", code, row.refusal, stderr)
			}
			if _, err := os.Stat(filepath.Join(out, manifestName)); !os.IsNotExist(err) {
				t.Errorf("a refused mix wrote %s (stat: %v)", manifestName, err)
			}
		})
	}
}

// Sparse routes pin distinct nearest-rank p50 and p99 positions, preserve the other midpoint
// samples and stay ordered. Dense routes retain every midpoint sample.
func TestSparseRoutesKeepTheirHistogramQuantiles(t *testing.T) {
	t.Parallel()
	route := mixRoute{BodyBytes: []bucket{{LE: 10_000, Share: 1}}}
	for count := 2; count < 100; count++ {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			samples := make([]float64, count)
			for index := range count {
				samples[index] = targetQuantile(index, count)
			}
			if !slices.IsSorted(samples) {
				t.Fatalf("%d targets are not ordered: %v", count, samples)
			}
			pinned := map[int]bool{}
			for _, q := range []float64{0.5, 0.99} {
				rank := int(math.Ceil(q*float64(count))) - 1
				pinned[rank] = true
				if got, want := route.quantile(samples[rank]), route.quantile(q); math.Abs(got-want) > 1e-9 {
					t.Errorf("%d bodies: nearest-rank p%g target %g bytes, want %g", count, q*100, got, want)
				}
			}
			if len(pinned) != 2 {
				t.Fatalf("%d bodies did not give p50 and p99 distinct ranks", count)
			}
			for index, got := range samples {
				if want := (float64(index) + 0.5) / float64(count); !pinned[index] && got != want {
					t.Errorf("%d bodies: unpinned sample %d = %g, want midpoint %g", count, index, got, want)
				}
			}
		})
	}
	for _, count := range []int{100, 101, 1000, corpusDeliveries} {
		for index := range count {
			if got, want := targetQuantile(index, count), (float64(index)+0.5)/float64(count); got != want {
				t.Errorf("%d bodies: dense sample %d = %g, want unchanged midpoint %g", count, index, got, want)
			}
		}
	}
}
