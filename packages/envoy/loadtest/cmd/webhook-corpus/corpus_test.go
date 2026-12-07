package main

//ci:reads packages/envoy/scripts/fixtures/github/recorded/** sharedCorpus, TestTheSameMixAndSeedGiveTheSameCorpus, TestAProvisionalMixIsNamedSoInTheManifest and the refusal tests generate corpora from the recorded GitHub payloads; TestADerivedPayloadThatFailsItsSchemaIsRefused and TestTheManifestNamesEachDerivedPayload derive from them
//ci:reads packages/envoy/internal/intake/receiver/testdata/slack/** sharedCorpus, TestTheSameMixAndSeedGiveTheSameCorpus, TestAProvisionalMixIsNamedSoInTheManifest and TestTheGeneratorRefusesATokenShapedString generate the corpus's Slack deliveries from Slack's published bodies

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
)

var (
	recordedDir    = filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded")
	slackDir       = filepath.Join("..", "..", "..", "internal", "intake", "receiver", "testdata", "slack")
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
	sort.Strings(files)
	return files
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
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
	if len(a) < 10_002+2 {
		t.Fatalf("a run wrote %d files, want at least the 10,002 bodies, the index and the manifest", len(a))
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

// The corpus's deliveries by route, event and action are the mix's shares within 1 point, and
// each route's body sizes at p50 and p99 are the mix's histogram's within 5%. A route of fewer
// than 100 deliveries (Slack's 3) has no delivery above its p99, so only its share is held.
func TestTheCorpusFollowsItsMixFile(t *testing.T) {
	t.Parallel()
	dir := sharedCorpus(t)
	mix, err := readMix(provisionalMix)
	if err != nil {
		t.Fatal(err)
	}
	requireFollows(t, dir, mix)
}

// A mix file built from a traffic read whose series carry the action label holds the read's
// share of each route, event and action and each route's histogram, names the reading and is not
// provisional, and a corpus made at it follows it: each share within 1 point of the read's, p50
// and p99 within 5% of its histogram's. The read is not captured (its note); the captured read
// the corpus's check needs replaces it once a listener serves the label.
func TestAMixFileIsBuiltFromAReading(t *testing.T) {
	t.Parallel()
	mixPath := filepath.Join(t.TempDir(), "read-mix.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"mix", "-read", withActionRead, "-reading", "the test read with-action-label.json", "-out", mixPath}, &stdout, &stderr); code != 0 {
		t.Fatalf("the mix builder: exit %d: %s", code, stderr.String())
	}
	mix, err := readMix(mixPath)
	if err != nil {
		t.Fatal(err)
	}
	if mix.Provisional || mix.Reading != "the test read with-action-label.json" || !strings.Contains(strings.Join(mix.About, " "), "with-action-label.json") {
		t.Errorf("the built mix: provisional %v, reading %q, about %q", mix.Provisional, mix.Reading, mix.About)
	}
	const total = 4000.0 + 3800 + 700 + 120 + 60 + 80 + 3
	read := map[pairKey]float64{
		{"github", "check_run", "completed"}:          4000,
		{"github", "check_run", "created"}:            3800,
		{"github", "check_suite", "completed"}:        700,
		{"github", "workflow_run", "in_progress"}:     120,
		{"github", "pull_request", "edited"}:          60,
		{"github", "push", ""}:                        80,
		{"slack", "event_callback", "reaction_added"}: 3,
	}
	if len(mix.Pairs) != len(read) {
		t.Errorf("the mix holds %d pairs, the read %d", len(mix.Pairs), len(read))
	}
	for _, p := range mix.Pairs {
		key := pairKey{p.Route, p.Event, p.Action}
		if want := read[key] / total; math.Abs(p.Share-want) > 1e-9 {
			t.Errorf("%s: share %v, the read's %v", key, p.Share, want)
		}
	}
	github := []bucket{{8192, 130.0 / 8760}, {16384, 5670.0 / 8760}, {32768, 8508.0 / 8760}, {65536, 8735.0 / 8760}, {1048576, 1}}
	for i, want := range github {
		got := mix.route("github").BodyBytes
		if i >= len(got) || got[i].LE != want.LE || math.Abs(got[i].Share-want.Share) > 1e-9 {
			t.Errorf("github's bucket %d: %+v, want %+v (all: %+v)", i, got, want, got)
			break
		}
	}
	out := filepath.Join(t.TempDir(), "corpus")
	if code, stderr := generate("-mix", mixPath, "-seed", "1", "-out", out); code != 0 {
		t.Fatalf("the corpus of the built mix: exit %d: %s", code, stderr)
	}
	requireFollows(t, out, mix)
	if m := readManifest(t, out).Mix; m.Provisional || m.File != "read-mix.json" {
		t.Errorf("the manifest names the built mix %+v", m)
	}
}

// requireFollows holds the corpus in dir to mix: its share of each pair within 1 point, and each
// route of 100 deliveries or more at the histogram's p50 and p99 within 5%.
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
		if len(got) < 100 {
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
		t.Errorf("the corpus holds %d GitHub deliveries, too few to hold its p99", len(sizes["github"]))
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
	if len(lines) != corpusDeliveries+2 {
		t.Errorf("the index holds %d deliveries, want %d and the two large bodies", len(lines), corpusDeliveries)
	}
	first, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(lines[0].Body)))
	if err != nil {
		t.Fatal(err)
	}
	if lines[0].Route == "github" && verify.Github(m.TestSecret+"-not", first, lines[0].Headers["X-Hub-Signature-256"]) {
		t.Error("the first delivery verifies with another secret too")
	}
}

// The corpus holds one GitHub delivery of a 2 MiB body and one of a 25 MiB body, each a whole
// JSON body, signed, named in the manifest, and outside the mix's shares.
func TestTheCorpusHoldsItsLargeBodies(t *testing.T) {
	t.Parallel()
	dir := sharedCorpus(t)
	m := readManifest(t, dir)
	var got []int64
	for _, line := range readDeliveries(t, dir) {
		if !line.Large {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(line.Body)))
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(body)) != line.Bytes || !json.Valid(body) || line.Route != "github" {
			t.Errorf("large delivery %d: %d bytes (index %d), valid JSON %v, route %q", line.Delivery, len(body), line.Bytes, json.Valid(body), line.Route)
		}
		if !verify.Github(m.TestSecret, body, line.Headers["X-Hub-Signature-256"]) {
			t.Errorf("large delivery %d: its signature does not verify", line.Delivery)
		}
		got = append(got, int64(len(body)))
	}
	slices.Sort(got)
	if want := []int64{2 << 20, 25 << 20}; !slices.Equal(got, want) {
		t.Errorf("large bodies of %v bytes, want %v", got, want)
	}
	var named []int64
	for _, l := range m.LargeBodies {
		named = append(named, l.Bytes)
	}
	slices.Sort(named)
	if !slices.Equal(named, got) {
		t.Errorf("the manifest names large bodies of %v bytes, the corpus holds %v", named, got)
	}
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
