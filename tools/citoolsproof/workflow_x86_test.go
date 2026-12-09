//go:build citoolsproof_workflow

// The x86-64 carrier's real install, cached/transferred refusal and final-state readings. The
// healthy jj reading and the Conftest refusal and nowhere readings also serve the arm64 carrier,
// which runs the same install-jj and install-model-tools routes on its arm64 rows.
package citoolsproof

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func init() { wfJobs["x86_64"] = x86Job() }

// x86Tool is a tool a caller puts on the job's PATH, run with its version command.
func x86Tool(row, caller, name string, version ...string) wfObject {
	return wfObject{Row: row, Caller: caller, Path: wfOnPath(name), Version: version, Exec: true}
}

func x86Objects(objects ...wfObject) func(Inventory, string) []wfObject {
	return func(Inventory, string) []wfObject { return objects }
}

func x86Job() *wfJob {
	jj := wfObject{Row: "jj", Caller: ".github/actions/install-jj", Path: wfOnPathAt("jj", wfHome(".local/bin/jj")), Version: []string{"--version"}, Mode: 0o755, Exec: true}
	omp := wfObject{Row: "omp", Caller: ".github/actions/install-omp", Path: wfFromEnv("LEGION_TEST_OMP"), Version: []string{"--version"}, Exec: true}
	installs := map[string]wfInstall{
		"healthy-omp":          {Test: "TestInstalledTool", Source: "github-release", Objects: x86Objects(omp)},
		"head-omp":             {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: x86Objects(omp)},
		"healthy-gitleaks":     {Test: "TestSingleSourceInstall", Source: "github-release", Objects: x86Objects(wfObject{Row: "no_second_source:gitleaks", Caller: ".github/scripts/release-push.sh"})},
		"healthy-baseline-bun": {Test: "TestBaselineBun", Source: "npm", Objects: x86Objects(wfBunObject("bun-linux-x64-baseline"))},
		"healthy-models":       wfModelInstall(false, "github-release"),
		"healthy-java-models":  wfModelInstall(true, "github-release"),
		"head-crane":           {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: x86Objects(x86Tool("crane", ".github/actions/install-crane", "crane", "version"))},
		"head-changie":         {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: x86Objects(x86Tool("changie", ".github/actions/install-changie", "changie", "--version"))},
		"head-jj":              {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: x86Objects(wfObject{Row: "mise", Caller: ".github/actions/install-jj", Path: wfOnPathAt("mise", wfHome(".local/bin/mise")), Version: []string{"--version"}, Exec: true}, jj)},
		"head-bun":             {Test: "TestInstalledTool", Source: "npm", Objects: func(_ Inventory, machine string) []wfObject { return []wfObject{wfBunObject(wfBunRow(machine))} }},
		"head-elan":            {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: x86Objects(wfObject{Row: "elan", Caller: ".github/actions/install-elan", Path: wfOnPath("elan"), Version: []string{"--version"}, Exec: true, Written: true})},
		"head-uv":              {Test: "TestInstalledTool", Source: "pypi", Objects: x86Objects(wfObject{Row: "uv", Caller: ".github/actions/install-uv", Path: wfFromEnv("LEGION_TEST_UV"), Version: []string{"--version"}, Mode: 0o755, Exec: true})},
		"docker-plugin":        {Test: "TestInstalledTool", Source: "pulumi-releases", Objects: x86Objects(wfObject{Row: "pulumi-docker", Caller: ".github/ci/jobs/tool-fallback.test.sh", Path: wfFromEnv("INSTALLED")})},
		"head-pulumi":          {Test: "TestInstalledTool", Source: "github-release", Objects: x86Objects(x86Tool("pulumi-cli", ".github/actions/install-pulumi", "pulumi", "version"))},
		"head-helm":            {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: x86Objects(x86Tool("helm", ".github/actions/install-helm", "helm", "version", "--short"))},
		"head-bazel":           {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: wfBazelObjects},
		"fallback-models":      wfModelInstall(false, "ghcr-mirror"),
		"fallback-java-models": wfModelInstall(true, "ghcr-mirror"),
	}
	// The copier bootstraps ORAS and jv is a native ci_tool binding: no case here installs either,
	// so the stage fetches neither.
	return &wfJob{Installs: installs, Unstaged: []string{"bazel-remote", "oras", "jv"}}
}

// ---------------------------------------------------------------- single-source installs

// x86Declined is a declined entry's caller and the state its refused install must leave.
var x86Declined = map[string]struct{ row, caller string }{
	"healthy-gitleaks":  {"no_second_source:gitleaks", ".github/scripts/release-push.sh"},
	"gitleaks-checksum": {"no_second_source:gitleaks", ".github/scripts/release-push.sh"},
}

// TestSingleSourceInstall reads an install of a declined entry, whose one source is its exact
// release address. Success and checksum refusal must both finish inside RefusalLimit.
// Success needs an exact-address receipt and pinned bytes; refusal needs a corrupted
// receipt and no accepted object left behind.
func TestSingleSourceInstall(t *testing.T) {
	t.Run("installed", func(t *testing.T) {
		r := wfBegin(t)
		declined, ok := x86Declined[r.id]
		if !ok {
			t.Fatalf("no single-source case %q", r.id)
		}
		inventory := r.inventory()
		row, ok := wfInventoryRow(inventory, declined.row)
		if !ok || !row.Declined {
			t.Fatalf("no declined inventory row %s", declined.row)
		}
		digest := ""
		for _, entry := range wfManifest(t, wfConftest(t, r.root), r.root).Declined {
			name, _, _ := strings.Cut(entry.URL[strings.LastIndexByte(entry.URL, '/')+1:], "_")
			name, _, _ = strings.Cut(name, "-")
			if "no_second_source:"+name == row.Row {
				digest = entry.Digest
			}
		}
		if !obsDigest.MatchString(digest) {
			t.Fatalf("the manifest declares no digest for %s", row.Row)
		}
		var receipts []SourceReceipt
		data, _ := os.ReadFile(filepath.Join(r.dir, "receipts.jsonl"))
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		for {
			var receipt SourceReceipt
			if err := decoder.Decode(&receipt); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("stand-in receipt: %v", err)
			}
			if receipt.Row == row.Row && !receipt.ObservedAt.Before(r.window.StartedAt) && !receipt.ObservedAt.After(r.window.EndedAt) {
				receipt.WindowID = r.window.ID
				receipts = append(receipts, receipt)
			}
		}
		wfEvidenceJSON(t, "single-source-receipts.json", receipts)
		t.Logf("the stand-in's receipts for %s in this window: %+v", row.Row, receipts)
		temp := os.Getenv("RUNNER_TEMP")
		cache := filepath.Join(temp, "release-push-gitleaks-"+digest+".tar.gz")
		if strings.HasSuffix(r.id, "-checksum") {
			exit := wfOutcomeExit(t)
			if exit != 1 {
				t.Errorf("the install step's outcome is %s, and a changed received byte must be refused", r.outcome)
			}
			r.refusalWindow(exit)
			if len(receipts) != 1 || !receipts[0].Corrupt || receipts[0].URL != row.PrimaryURL || receipts[0].ExitStatus != 0 || receipts[0].Bytes <= 0 {
				t.Errorf("no single receipt of a changed body from %s in this window: %+v", row.PrimaryURL, receipts)
			}
			x86PathEvidence(t, "refused-state", cache)
			if _, err := os.Lstat(cache); err == nil {
				t.Errorf("the refused install left %s", cache)
			}
			r.receipts = receipts
			return
		}
		if err := x86SingleSourceWindow(r.window); err != nil {
			t.Fatal(err)
		}
		if len(receipts) != 1 {
			t.Fatalf("not one stand-in receipt for %s in this window: %+v", row.Row, receipts)
		}
		request := InstallRequest{Case: r.id, Tuple: Tuple{row.Row, r.machine, declined.caller}, Inventory: inventory, Window: r.window, ExitStatus: wfOutcomeExit(t), ExpectedSource: "github-release", SingleSource: &SingleSourceReceipt{Receipt: receipts[0]}, InstalledPath: cache, PinnedDigest: digest}
		var record bytes.Buffer
		observation, err := ObserveInstall(&record, request)
		if err != nil {
			t.Fatal(err)
		}
		if err := wfAppendRaw(filepath.Join(r.dir, "records.jsonl"), record.Bytes()); err != nil {
			t.Fatal(err)
		}
		r.receipts = []SourceReceipt{observation.SourceReceipt}
	})
}

func x86SingleSourceWindow(window ObservationWindow) error {
	elapsed := window.EndedAt.Sub(window.StartedAt)
	if elapsed < 0 || elapsed >= RefusalLimit {
		return fmt.Errorf("successful single-source install took %s, outside the %s limit", elapsed, RefusalLimit)
	}
	return nil
}

// ---------------------------------------------------------------- Bun

// TestBaselineBun reads the baseline Bun setup-bun installed while host detection saw no avx2:
// the baseline row's own bytes, which are not the AVX2 build's, executed from PATH.
func TestBaselineBun(t *testing.T) {
	r := wfBegin(t)
	cpuinfo, err := os.ReadFile("/proc/cpuinfo")
	if err != nil || bytes.Contains(cpuinfo, []byte("avx2")) {
		t.Fatalf("/proc/cpuinfo names avx2 (%v), so host detection was not masked for this install", err)
	}
	r.readInstall("TestBaselineBun")
}

// TestChangedInstalledBun establishes the bun-primary case's changed cached object before the real
// action reads it: the installed Bun of the head's install, its last byte changed, still answering
// the pinned version, so setup-bun takes its existing-install branch and must refuse those bytes.
func TestChangedInstalledBun(t *testing.T) {
	r := wfBegin(t)
	if r.id != "bun-primary" {
		t.Fatalf("no cached Bun case %q", r.id)
	}
	bun, err := wfOnPathAt("bun", wfHome(".bun/bin/bun"))(r)
	if err != nil {
		t.Fatal(err)
	}
	row := wfPayloadRow(t, r.tree(), wfBunRow(r.machine))
	if digest, err := wfSHA256(bun); err != nil || digest != row.Digest {
		t.Fatalf("%s is not the %s row's bytes before the change (%s, %v)", bun, row.Name, digest, err)
	}
	changed, err := FlipLastByte(bun)
	if err != nil {
		t.Fatal(err)
	}
	if procEvidenceEnabled() {
		wfEvidenceJSON(t, "cached.changed.json", x86Cached{Test: t.Name(), Case: r.id, Path: bun, Digest: changed, At: time.Now().UTC()})
	}
	pinned, err := os.ReadFile(filepath.Join(r.root, ".bun-version"))
	if err != nil {
		t.Fatal(err)
	}
	revision := wfVersionOf(t, row.Name, bun, []string{"--revision"})
	answer, _, _ := strings.Cut(strings.TrimSpace(string(revision.Stdout)), "+")
	t.Logf("the changed binary answers --revision %q (exit %d), and .bun-version pins %s", revision.Stdout, revision.Status, pinned)
	if revision.Status != 0 || answer != strings.TrimSpace(string(pinned)) {
		t.Fatal("the changed Bun no longer answers the pinned version, so setup-bun would take its npm branch and the case would read something else")
	}
	x86SaveCached(t, r, bun, changed)
}

// ---------------------------------------------------------------- cached and transferred corruption

// x86Cached is the changed cached object a cached case established before its real action, and
// the test that established it.
type x86Cached struct {
	Test   string    `json:"test"`
	Case   string    `json:"case"`
	Path   string    `json:"path"`
	Digest string    `json:"digest"`
	At     time.Time `json:"at"`
}

func x86SaveCached(t *testing.T, r *wfReading, path, digest string) {
	t.Helper()
	cached := x86Cached{Test: t.Name(), Case: r.id, Path: path, Digest: digest, At: time.Now().UTC()}
	if err := wfWriteJSON(filepath.Join(r.dir, "cached.json"), cached); err != nil {
		t.Fatal(err)
	}
	if !procEvidenceEnabled() {
		return
	}
	data, err := os.ReadFile(filepath.Join(r.dir, "cached.json"))
	if err != nil {
		t.Fatal(err)
	}
	wfEvidence(t, "cached.established.json", data)
}

// x86JJSpec is the github:<owner>/<repo>@<version> spec install-jj gives mise, read from a jj
// row's mirror_from release as ci_tools_github_pin reads it. Both machines' rows name one release.
func x86JJSpec(t testing.TB, row PayloadRow) string {
	t.Helper()
	repo, ok := strings.CutPrefix(row.MirrorFrom, "https://github.com/")
	repo, _, found := strings.Cut(repo, "/releases/")
	if !ok || !found {
		t.Fatalf("jj mirror_from names no GitHub release: %q", row.MirrorFrom)
	}
	return "github:" + repo + "@" + row.Version
}

// TestHealthyJJ reads install-jj's healthy route before the fault, on either carrier: mise
// installed jj through the row's github: spec from the release itself, ci_tools_verify held that
// binary to this machine's jj row as the primary's bytes, and the action published it at
// ~/.local/bin/jj, mode 0755, beside the mise it installed from this machine's mise row. The
// release host is the real one, so the origin holds no receipt and this reading writes no install
// record: the actual composite log names the route.
func TestHealthyJJ(t *testing.T) {
	r := wfBegin(t)
	if r.id != "healthy-jj" {
		t.Fatalf("no healthy jj case %q", r.id)
	}
	if wfOutcomeExit(t) != 0 {
		t.Fatal("the healthy install-jj did not succeed")
	}
	suffix := ""
	if r.machine == "aarch64" {
		suffix = "-aarch64"
	}
	jjRow, miseRow := "jj"+suffix, "mise"+suffix
	tree := r.tree()
	row := wfPayloadRow(t, tree, jjRow)
	spec := x86JJSpec(t, row)
	held, ok := wfInventoryRow(r.inventory(), jjRow)
	if !ok || len(held.Sources) == 0 {
		t.Fatalf("no inventory row %s", jjRow)
	}
	logPath, log := x86StepLog(t, r.id)
	installed, verified := "", false
	for _, line := range strings.Split(string(log), "\n") {
		if _, path, found := strings.Cut(line, "mise installed "+spec+" at "); found {
			installed = path
		}
		if strings.Contains(line, "ci-tools: "+jjRow+": "+held.Sources[0]+" served the bytes, sha256 "+row.Digest) {
			verified = true
		}
		if strings.Contains(line, "mise did not install ") {
			t.Errorf("the healthy install read the copy instead: %s", line)
		}
	}
	if !strings.HasPrefix(installed, wfMiseEntry(spec)+"/") {
		t.Errorf("the actual caller log %s shows no mise install of %s under %s (it names %q)", logPath, spec, wfMiseEntry(spec), installed)
	}
	if !verified {
		t.Errorf("the actual caller log %s shows no ci_tools_verify of %s as %s's bytes, sha256 %s", logPath, jjRow, held.Sources[0], row.Digest)
	}
	for _, object := range []wfObject{
		{Row: miseRow, Path: wfOnPathAt("mise", wfHome(".local/bin/mise")), Version: []string{"--version"}},
		{Row: jjRow, Path: wfOnPathAt("jj", wfHome(".local/bin/jj")), Version: []string{"--version"}},
	} {
		if err := armBaselineObject(r, tree, object); err != nil {
			t.Error(err)
		}
	}
	jj := wfHome(".local/bin/jj")()
	if info, err := os.Stat(jj); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 {
		t.Errorf("jj at %s is not a regular mode 755 file: %v", jj, err)
	}
}

// TestMiseSeedLocation seeds the actual manifest-backed github spec install-jj reads,
// with staged jj bytes changed once. No removed worker ARG default is parsed.
func TestMiseSeedLocation(t *testing.T) {
	r := wfBegin(t)
	if r.id != "jj-primary" {
		t.Fatalf("no seeded case %q", r.id)
	}
	tree := r.tree()
	row := wfPayloadRow(t, tree, "jj")
	spec := x86JJSpec(t, row)
	dir := wfMiseEntry(spec)
	payload, err := tree.PayloadPath("jj")
	if err != nil {
		t.Fatal(err)
	}
	staged, err := os.ReadFile(payload)
	if err != nil || len(staged) == 0 {
		t.Fatalf("no staged jj: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	seeded := filepath.Join(dir, "jj")
	if err := os.WriteFile(seeded, staged, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(seeded, 0o755); err != nil {
		t.Fatal(err)
	}
	changed, err := FlipLastByte(seeded)
	if err != nil {
		t.Fatal(err)
	}
	if procEvidenceEnabled() {
		wfEvidenceJSON(t, "cached.changed.json", x86Cached{Test: t.Name(), Case: r.id, Path: seeded, Digest: changed, At: time.Now().UTC()})
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "jj" {
		t.Fatalf("%s holds %v (%v), not the one seeded jj", dir, entries, err)
	}
	info, err := os.Stat(seeded)
	held, readErr := os.ReadFile(seeded)
	last := len(staged) - 1
	if err != nil || readErr != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 || len(held) != len(staged) || !bytes.Equal(held[:last], staged[:last]) || held[last] != staged[last]^1 {
		t.Fatalf("%s is not the staged jj with its last byte changed at mode 0755", seeded)
	}
	if changed == wfPayloadRow(t, tree, "jj").Digest {
		t.Fatal("the changed jj still has the row's digest")
	}
	x86SaveCached(t, r, seeded, changed)
	t.Logf("mise's install of %s is now %s, sha256 %s", spec, seeded, changed)
}

// x86Corruption is a retained corrupted-payload case: the row, the source whose changed bytes the
// install must refuse, the source that must stay untried, whether the source is read exactly
// once, whether the changed object is cached on the runner rather than served, and whether the
// caller is install-model-tools, whose prepare-conftest.sh refuses on an empty prerequisite cache.
type x86Corruption struct {
	Name, Row, Source, Untried string
	Once, Cached, Model        bool
}

var x86Corruptions = []x86Corruption{
	{Name: "jj-primary", Row: "jj", Source: "github-release", Cached: true},
	{Name: "crane-primary", Row: "crane", Source: "github-release", Untried: "ghcr-mirror"},
	{Name: "crane-second-source", Row: "crane", Source: "ghcr-mirror"},
	{Name: "changie-primary", Row: "changie", Source: "github-release", Untried: "ghcr-mirror"},
	{Name: "changie-second-source", Row: "changie", Source: "ghcr-mirror"},
	{Name: "jj-second-source", Row: "jj", Source: "ghcr-mirror"},
	{Name: "bun-primary", Row: "bun-linux-x64", Source: "github-release", Cached: true},
	{Name: "bun-second-source", Row: "bun-linux-x64", Source: "npm"},
	{Name: "elan-primary", Row: "elan", Source: "github-release", Untried: "ghcr-mirror"},
	{Name: "elan-second-source", Row: "elan", Source: "ghcr-mirror"},
	{Name: "uv-primary", Row: "uv", Source: "github-release", Untried: "pypi"},
	{Name: "uv-second-source", Row: "uv", Source: "pypi"},
	{Name: "pulumi-docker-primary", Row: "pulumi-docker", Source: "github-release", Untried: "pulumi-releases"},
	{Name: "pulumi-docker-second-source", Row: "pulumi-docker", Source: "pulumi-releases"},
	{Name: "pulumi-cli-primary", Row: "pulumi-cli", Source: "pulumi-releases", Untried: "github-release"},
	{Name: "pulumi-cli-second-source", Row: "pulumi-cli", Source: "github-release"},
	{Name: "helm-primary", Row: "helm", Source: "helm-releases", Untried: "ghcr-mirror"},
	{Name: "helm-second-source", Row: "helm", Source: "ghcr-mirror"},
	{Name: "omp-primary", Row: "omp", Source: "github-release", Untried: "ghcr-mirror"},
	{Name: "omp-second-source", Row: "omp", Source: "ghcr-mirror"},
	{Name: "conftest-primary", Row: "conftest", Source: "github-release", Untried: "ghcr-mirror", Once: true, Model: true},
	{Name: "conftest-second-source", Row: "conftest", Source: "ghcr-mirror", Model: true},
	{Name: "arm-conftest-primary", Row: "conftest-aarch64", Source: "github-release", Untried: "ghcr-mirror", Once: true, Model: true},
	{Name: "arm-conftest-second-source", Row: "conftest-aarch64", Source: "ghcr-mirror", Model: true},
}

func x86CorruptionCase(t testing.TB, name string) x86Corruption {
	t.Helper()
	i := slices.IndexFunc(x86Corruptions, func(c x86Corruption) bool { return c.Name == name })
	if i < 0 {
		t.Fatalf("no corrupted-payload case %q", name)
	}
	return x86Corruptions[i]
}

// x86TransferredEvidence reads a transferred case's request records: a positive corrupted-body
// receipt for this row, from the case's source, inside this window; one fetch of that source where
// the case says once; and no request of the untried source. Zero activity, an early failure,
// healthy bytes, another row's body and a prior window's each leave no such receipt.
func x86TransferredEvidence(c x86Corruption, origin []OriginRecord, window ObservationWindow) []string {
	route, _ := payloadRoute(c.Source)
	untried := ""
	if c.Untried != "" {
		untried, _ = payloadRoute(c.Untried)
	}
	var problems []string
	corrupted, served := 0, 0
	for _, record := range origin {
		if record.Row != c.Row || record.Method != "GET" || record.Time.Before(window.StartedAt) || record.Time.After(window.EndedAt) {
			continue
		}
		if record.Route == route && record.Status == 200 && record.Bytes > 0 {
			served++
			if record.Corrupted {
				corrupted++
			}
		}
		if untried != "" && record.Route == untried {
			problems = append(problems, fmt.Sprintf("the origin was asked for %s on its %s route, and a digest mismatch is never a reason to read another source", c.Row, untried))
		}
	}
	if corrupted == 0 {
		problems = append(problems, fmt.Sprintf("no body of %s with one byte changed was served on the %s route in this window, so the install never read the bytes this case is about", c.Row, route))
	}
	if c.Once && served != 1 {
		problems = append(problems, fmt.Sprintf("%s was served on its %s route %d times, and this case refuses its one native fetch", c.Row, route, served))
	}
	return problems
}

// TestCorruptInstall correlates the failed actual caller's captured output with its
// changed cached object or positive corrupted-body receipt, source, window and final state.
func TestCorruptInstall(t *testing.T) {
	if err := wfCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	c := x86CorruptionCase(t, os.Getenv("CASE"))
	t.Run(c.Name, func(t *testing.T) {
		r := wfBeginCase(t, c.Name)
		exit := wfOutcomeExit(t)
		if exit <= 0 {
			t.Errorf("the install step's outcome is %s, and this case is the proof that it refuses", r.outcome)
		}
		elapsed := r.refusalWindow(exit)
		logPath, log := x86StepLog(t, c.Name)
		source := c.Source
		if c.Name == "bun-primary" {
			source = "existing-install"
		}
		diagnostic := false
		for _, line := range strings.Split(string(log), "\n") {
			if !strings.Contains(line, c.Row+":") || !strings.Contains(line, source) {
				continue
			}
			digest := strings.Contains(line, "not the pinned ones") && strings.Contains(line, "refusing")
			member := strings.Contains(line, "served the bytes") && strings.Contains(line, "did not give up") && (strings.Contains(line, "unzip exit ") || strings.Contains(line, "tar exit "))
			if digest || member {
				diagnostic = true
				t.Logf("caller log %s, source %s, window %s: %s", logPath, source, r.window.ID, line)
			}
		}
		if !diagnostic {
			t.Errorf("case %s has no source-correlated integrity/member refusal in its actual caller log %s", c.Name, logPath)
		}
		for _, record := range r.origin {
			t.Logf("origin: %s %s row=%s corrupted=%v status=%d bytes=%d", record.Method, record.Path, record.Row, record.Corrupted, record.Status, record.Bytes)
		}
		for _, line := range r.proxy {
			t.Logf("fault proxy: %s %s %s", line.Status, line.Method, line.Target)
		}
		t.Logf("the install took %s, against the %s no timed install may reach", elapsed, RefusalLimit)
		inventory := r.inventory()
		row, _ := wfInventoryRow(inventory, c.Row)
		refused := ""
		if c.Cached {
			refused = x86CachedEvidence(t, r, c).Digest
		} else {
			for _, problem := range x86TransferredEvidence(c, r.origin, r.window) {
				t.Errorf("case %s: %s", c.Name, problem)
			}
			// A Conftest copy case, which leaves no source untried, had its primary held by the
			// fault rather than skipped.
			if c.Model && c.Untried == "" {
				if err := x86PrimaryHeld(r, row); err != nil {
					t.Errorf("case %s: %v", c.Name, err)
				}
			}
		}
		for _, receipt := range r.rowReceipts(row, exit) {
			if receipt.Kind == "transfer" {
				r.receipts = append(r.receipts, receipt)
			}
		}
		x86FinalState(t, r, c, inventory, refused)
	})
}

// x86StepLog is the actual composite output the carrier captured for the case's step.
func x86StepLog(t *testing.T, id string) (string, []byte) {
	t.Helper()
	path := os.Getenv("CI_TOOLS_STEP_LOG")
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no actual caller log for %s: %v", id, err)
	}
	return path, log
}

// x86PrimaryHeld finds the fault proxy's own 504 for the row's primary host in this window: the
// refusal that held the primary, so the install met its alternate for that reason.
func x86PrimaryHeld(r *wfReading, row InventoryRow) error {
	primary, err := url.Parse(row.PrimaryURL)
	if err != nil || primary.Hostname() == "" {
		return fmt.Errorf("%s has no primary host: %q", row.Row, row.PrimaryURL)
	}
	for _, line := range r.proxy {
		if line.Status == "504" && line.Host == primary.Hostname() {
			return nil
		}
	}
	return fmt.Errorf("the fault proxy refused no request to %s in this window, so nothing shows that the primary of %s was held", primary.Hostname(), row.Row)
}

// x86CachedEvidence holds a cached case to the changed object the reading before its action
// established, and to no alternate: the origin served this row nothing in this window, which only
// the origin's own log can show. The seeded jj must still be the changed bytes, since a download
// in its place would have installed, and install-jj must have bootstrapped its own mise in this
// window, since a failure before mise read the seed refused nothing.
func x86CachedEvidence(t *testing.T, r *wfReading, c x86Corruption) x86Cached {
	var cached x86Cached
	file := filepath.Join(r.dir, "cached.json")
	data, err := os.ReadFile(file)
	if err == nil {
		wfEvidence(t, "cached.input.json", data)
	}
	// The reading right before this case's action must be the one that changed the object: an
	// earlier case's object, or one this case already read, establishes nothing for this window.
	established := err == nil && json.Unmarshal(data, &cached) == nil && cached.Case == c.Name && cached.Test != "" && r.mark.Test == cached.Test && r.mark.ID == c.Name && !cached.At.After(r.window.StartedAt)
	if err == nil {
		if err := os.Remove(file); err != nil {
			t.Error(err)
		}
	}
	if !established {
		t.Errorf("no changed cached object established for %s by the reading right before its action (%s; the last reading was %s %s)", c.Name, bytes.TrimSpace(data), r.mark.Test, r.mark.ID)
		return x86Cached{}
	}
	if !r.originLogged {
		t.Errorf("no origin log at %s when this reading began, so nothing shows that the origin served %s nothing after the cached bytes were refused", filepath.Join(r.dir, "origin.jsonl"), c.Row)
	}
	for _, record := range r.origin {
		if record.Row == c.Row && record.Method == "GET" {
			t.Errorf("the origin served %s on %s after the cached bytes were refused: an alternate was read", c.Row, record.Route)
		}
	}
	if !strings.HasPrefix(c.Row, "bun-") {
		if digest, err := wfSHA256(cached.Path); err != nil || digest != cached.Digest {
			t.Errorf("the seeded %s holds sha256 %s (%v), not the changed %s this case established", cached.Path, digest, err, cached.Digest)
		}
		if err := x86BootstrappedMise(t, r); err != nil {
			t.Errorf("the step failed before mise read the seeded install: %v", err)
		}
	}
	return cached
}

// x86BootstrappedMise reads the mise install-jj's first step writes at ~/.local/bin/mise: a regular
// executable, changed inside this case's window, holding the member of the mise row's verified
// archive. A mise an earlier step or a declared support tool on PATH left satisfies none of that.
// The cached jj case is the x86 carrier's, so the row is mise.
func x86BootstrappedMise(t *testing.T, r *wfReading) error {
	t.Helper()
	path := wfHome(".local/bin/mise")()
	x86PathEvidence(t, "bootstrapped-mise", path)
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("install-jj bootstrapped no mise at %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not a regular executable file (mode %v)", path, info.Mode())
	}
	changedAt := info.ModTime()
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		changedAt = time.Unix(stat.Ctim.Sec, stat.Ctim.Nsec)
	}
	if changedAt.Before(r.window.StartedAt) {
		return fmt.Errorf("%s last changed at %s, before this case's step started at %s, so this step did not bootstrap it", path, changedAt.UTC().Format(time.RFC3339Nano), r.window.StartedAt.Format(time.RFC3339Nano))
	}
	tree := r.tree()
	if _, err := wfPinnedDigest(tree, wfPayloadRow(t, tree, "mise"), path, ""); err != nil {
		return fmt.Errorf("%s is not the mise row's pinned member: %w", path, err)
	}
	return nil
}

// x86FinalState is what a refused install must leave: no Bun at all for the Bun cases, no jj
// written for the seeded case, nothing published by a refused Conftest preparation, and for every
// other row each object the job recorded for it still its pinned bytes or gone. Each install case
// of this job that leaves an object of the row ran and was read before the refusals, so its
// successful record must be there to hold.
func x86FinalState(t *testing.T, r *wfReading, c x86Corruption, inventory Inventory, refused string) {
	// These snapshots contain filesystem facts, including read errors, not refusal verdicts.
	home, _ := os.UserHomeDir()
	switch {
	case strings.HasPrefix(c.Row, "bun-"):
		for _, path := range []string{filepath.Join(home, ".bun/bin/bun"), filepath.Join(home, ".bun/bin/bunx")} {
			x86PathEvidence(t, "refused-"+filepath.Base(path), path)
			if _, err := os.Lstat(path); err == nil {
				t.Errorf("%s is still here after the refusal", path)
			}
		}
		return
	case c.Cached:
		// A valid jj an earlier install left may stay; the refused bytes may not be installed.
		x86PathEvidence(t, "refused-jj", filepath.Join(home, ".local/bin/jj"))
		if digest, err := wfSHA256(filepath.Join(home, ".local/bin/jj")); err == nil && digest == refused {
			t.Error("install-jj installed the changed jj it must refuse at ~/.local/bin/jj")
		}
		return
	case c.Model:
		x86ModelRefusedState(t, r, c.Row)
		return
	}
	recorded := filepath.Join(r.dir, "records.jsonl")
	file, err := os.Open(recorded)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	records, err := ReadObservations(file, inventory, r.machine)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if record.Row != c.Row {
			continue
		}
		x86PathEvidence(t, "refused-"+record.Row+"-"+record.Case, record.InstalledPath)
		digest, err := wfSHA256(record.InstalledPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || digest != record.PinnedDigest {
			t.Errorf("%s, which %s installed, holds sha256 %s (%v) after the refusal, not its pinned %s", record.InstalledPath, record.Case, digest, err, record.PinnedDigest)
		}
	}
	// Without the record of each install case of this row, the loop above reads nothing of what
	// the refusal left, and an empty records.jsonl would read as the required final state.
	// TestModelAssignments cases name their objects through the model footprint rather than
	// Objects; of their rows only Conftest has corrupted-payload cases, read above.
	job := wfThisJob(t, r.machine)
	expected := 0
	for _, id := range slices.Sorted(maps.Keys(job.Installs)) {
		install := job.Installs[id]
		if install.Objects == nil {
			continue
		}
		for _, object := range install.Objects(inventory, r.machine) {
			if object.Row != c.Row {
				continue
			}
			expected++
			tuple := Tuple{c.Row, r.machine, object.Caller}
			if !slices.ContainsFunc(records, func(o Observation) bool {
				return o.Case == id && o.Tuple() == tuple && o.SourceReceipt.Source == install.Source && o.ExitStatus == 0
			}) {
				t.Errorf("%s holds no successful record of %s from install case %s (caller %s, source %s), so nothing shows what the refusal %s left of it", recorded, c.Row, id, object.Caller, install.Source, c.Name)
			}
		}
	}
	if expected == 0 {
		t.Errorf("no install case of the %s job leaves an object of %s, so %s holds no record the refusal %s can be read against", r.machine, c.Row, recorded, c.Name)
	}
}

// x86PathEvidence reads a path while the refusal's object still exists. A missing path is an
// observation too; other errors stay separate rather than being reported as absence. An empty
// path from a failed lookup is kept as that lookup's diagnostic, never as a present or absent object.
func x86PathEvidence(t *testing.T, label, path string) {
	t.Helper()
	if !procEvidenceEnabled() {
		return
	}
	if path == "" {
		wfEvidenceJSON(t, label+".json", []InstalledState{})
		wfEvidence(t, label+".errors.log", []byte(fmt.Sprintf("%s: the lookup supplied no path to read\n", label)))
		return
	}
	state := InstalledState{Name: filepath.Base(path), Path: path}
	info, err := os.Lstat(path)
	if err == nil {
		state.Present = true
		info, err = os.Stat(path)
		if err == nil {
			state.Mode = uint32(info.Mode().Perm())
			if info.Mode().IsRegular() {
				state.Digest, err = wfSHA256(path)
			}
		}
	}
	wfEvidenceJSON(t, label+".json", []InstalledState{state})
	if err != nil && (state.Present || !errors.Is(err, os.ErrNotExist)) {
		wfEvidence(t, label+".errors.log", []byte(fmt.Errorf("%s: %w", path, err).Error()+"\n"))
	}
}

// x86ModelRefusedState is what install-model-tools must leave when prepare-conftest.sh refuses
// Conftest on an empty prerequisite cache: no archive, executable or staging entry in the action's
// private cache, no model tools directory, and no model assignment in the step's GITHUB_ENV,
// which steps.sh would export to every later step.
func x86ModelRefusedState(t *testing.T, r *wfReading, row string) {
	t.Helper()
	temp := os.Getenv("RUNNER_TEMP")
	cache := filepath.Join(temp, "model-tools-prerequisites")
	prepared := filepath.Join(cache, row+"-"+wfPayloadRow(t, r.tree(), row).Digest)
	for _, path := range []string{prepared, prepared + ".tar.gz"} {
		x86PathEvidence(t, "refused-"+filepath.Base(path), path)
	}
	entries, err := os.ReadDir(cache)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Errorf("reading the prerequisite cache %s: %v", cache, err)
	}
	for _, entry := range entries {
		t.Errorf("the refused preparation left %s in its empty prerequisite cache", filepath.Join(cache, entry.Name()))
	}
	tools := filepath.Join(temp, "model-tools")
	x86PathEvidence(t, "refused-model-tools", tools)
	if _, err := os.Lstat(tools); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s exists after the refused preparation (%v), so the model installation ran", tools, err)
	}
	assignments := filepath.Join(filepath.Dir(os.Getenv("CI_TOOLS_STEP_LOG")), "env")
	if written, err := os.ReadFile(assignments); err != nil || len(written) != 0 {
		t.Errorf("the refused action's GITHUB_ENV %s holds %q (%v); a refused preparation publishes no model assignment", assignments, written, err)
	}
}

// ---------------------------------------------------------------- installs with nowhere to go

// x86Nowhere are the groups of installs with nowhere to go, each in the order its job runs them.
// A Conftest group is one install-model-tools run on an empty prerequisite cache, on the row of
// its carrier's machine.
var x86Nowhere = map[string][]string{
	"nowhere-baseline":     {"crane", "changie", "jj", "bun", "elan", "uv", "pulumi-docker", "pulumi-cli"},
	"nowhere-conftest":     {"conftest"},
	"arm-nowhere-conftest": {"conftest"},
}

// TestNowhereInstalls reads one group of installs with nowhere to go (CASE): each failed, and
// each failed in its own time, its window from its own mark to the next install's mark (the last
// to now) short of RefusalLimit, since a step the runner ends at timeout-minutes also fails. A
// Conftest install must also name both sources' failures in its actual composite log and leave
// no accepted executable and no model installation.
func TestNowhereInstalls(t *testing.T) {
	if err := wfCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	group := os.Getenv("CASE")
	installs, ok := x86Nowhere[group]
	if !ok {
		t.Fatalf("no nowhere group %q", group)
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	for i, install := range installs {
		t.Run(install, func(t *testing.T) {
			r := wfBeginCase(t, install)
			name := strings.ToUpper(strings.ReplaceAll(install, "-", "_"))
			r.outcome = os.Getenv(name)
			end := ClockReading{UnixSeconds: now}
			if i+1 < len(installs) {
				end.UnixSeconds = os.Getenv(strings.ToUpper(strings.ReplaceAll(installs[i+1], "-", "_")) + "_AT")
			}
			start := ClockReading{UnixSeconds: os.Getenv(name + "_AT")}
			exit := 1
			if r.outcome != "failure" {
				exit = 0
				t.Errorf("the install with nowhere to go for %s ended in %q, so it read something this job did not serve: a cache, a tool the runner image carries, or a request that went around the proxy", install, r.outcome)
			}
			elapsed, err := CheckRefusalWindow(start, end, exit)
			if err != nil {
				t.Errorf("the install with nowhere to go for %s, from %q to %q: %v", install, start.UnixSeconds, end.UnixSeconds, err)
			}
			t.Logf("the install with nowhere to go for %s ended in %s after %s", install, r.outcome, elapsed)
			if started, err := strconv.ParseInt(start.UnixSeconds, 10, 64); err == nil {
				r.window = ObservationWindow{ID: install, StartedAt: time.Unix(started, 0).UTC(), EndedAt: time.Now().UTC()}
			}
			if install == "conftest" {
				x86NowhereConftest(t, r)
			}
		})
	}
}

// x86NowhereConftest reads install-model-tools with both Conftest sources unavailable: the actual
// composite log names each source's own failure, the fault proxy held the primary, the origin
// served the row nothing in this window, and the refusal published nothing.
func x86NowhereConftest(t *testing.T, r *wfReading) {
	t.Helper()
	_, _, crow, _ := wfModelRows(r.machine)
	row, ok := wfInventoryRow(r.inventory(), crow)
	if !ok || len(row.Sources) != 2 {
		t.Fatalf("no two-source inventory row %s", crow)
	}
	logPath, log := x86StepLog(t, r.id)
	both := crow + ": no source served the bytes; " + row.Sources[0] + ": "
	diagnostic := false
	for _, line := range strings.Split(string(log), "\n") {
		if _, rest, found := strings.Cut(line, both); found && strings.Contains(rest, "; "+row.Sources[1]+": ") {
			diagnostic = true
			t.Logf("caller log %s, window %s: %s", logPath, r.window.ID, line)
		}
	}
	if !diagnostic {
		t.Errorf("the actual caller log %s names no failure of both %s sources", logPath, crow)
	}
	if err := x86PrimaryHeld(r, row); err != nil {
		t.Error(err)
	}
	if !r.originLogged {
		t.Errorf("no origin log at %s when this reading began, so nothing shows that the origin served %s nothing", filepath.Join(r.dir, "origin.jsonl"), crow)
	}
	for _, record := range r.origin {
		if record.Row == crow && record.Method == "GET" {
			t.Errorf("the origin served %s on %s, and neither of its sources was to answer", crow, record.Route)
		}
	}
	x86ModelRefusedState(t, r, crow)
}

// ---------------------------------------------------------------- what the runner holds

// TestFinalInstalledTools reads what the runner holds after the retained refusals. Each tool
// still answers its pinned version through a version process whose status is read apart from
// its output, jj is its row's bytes, the model action's verified Conftest prerequisite is still
// the member its row pins, and neither the refused bun nor its bunx remains. Every failure is
// collected and every later tool is still read.
func TestFinalInstalledTools(t *testing.T) {
	t.Run("installed", func(t *testing.T) {
		r := wfBegin(t)
		states, err := x86FinalInstalledTools(r, r.tree())
		wfEvidenceJSON(t, "installed-state.json", states)
		if err != nil {
			wfEvidence(t, "installed-state.errors.log", []byte(err.Error()+"\n"))
		}
		for _, state := range states {
			t.Logf("%s %s present=%v sha256=%s mode=%o", state.Name, state.Path, state.Present, state.Digest, state.Mode)
		}
		if err != nil {
			t.Errorf("not the required final state after the retained refusals:\n%v", err)
		}
	})
}

func x86FinalInstalledTools(r *wfReading, tree *PayloadTree) ([]InstalledState, error) {
	t := r.t
	home, _ := os.UserHomeDir()
	var tools []InstalledToolReading
	var problems []error
	read := func(name, row, path string, err error, args []string, digest string) {
		reading := InstalledToolReading{Name: name, Path: path, PinnedDigest: digest, VersionPin: wfPayloadRow(t, tree, row).Version, ExitStatus: -1}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
		} else {
			version := wfVersionOf(t, row, path, args)
			reading.ExitStatus, reading.Stdout, reading.Stderr = version.Status, wfVersionAnswer(row, version.Stdout), version.Stderr
		}
		tools = append(tools, reading)
	}
	for _, tool := range []struct {
		name string
		args []string
	}{{"crane", []string{"version"}}, {"changie", []string{"--version"}}} {
		path, err := exec.LookPath(tool.name)
		read(tool.name, tool.name, path, err, tool.args, "")
	}
	jj, err := exec.LookPath("jj")
	read("jj", "jj", jj, err, []string{"--version"}, "")
	// The version belongs to PATH's jj, but the separately documented installed object
	// must still have its pinned bytes and exact mode at ~/.local/bin/jj.
	installedJJ := filepath.Join(home, ".local/bin/jj")
	tools[len(tools)-1].Path = installedJJ
	tools[len(tools)-1].PinnedDigest = wfPayloadRow(t, tree, "jj").Digest
	if info, err := os.Stat(installedJJ); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 {
		problems = append(problems, fmt.Errorf("jj at %s is not a regular mode 755 file: %v", installedJJ, err))
	}
	helm, err := exec.LookPath("helm")
	read("helm", "helm", helm, err, []string{"version", "--short"}, "")
	// Conftest is read where install-model-tools' prepare-conftest.sh published it: the verified
	// prerequisite of the job's last model install, which the Conftest refusals ran before. It is
	// compared with its row's verified archive member as its install reading compares it.
	_, _, crow, _ := wfModelRows(r.machine)
	conftestRow := wfPayloadRow(t, tree, crow)
	conftest := filepath.Join(os.Getenv("RUNNER_TEMP"), "model-tools-prerequisites", crow+"-"+conftestRow.Digest)
	pinned, err := wfPinnedDigest(tree, conftestRow, conftest, "conftest")
	read(crow, crow, conftest, err, []string{"--version"}, pinned)
	states, err := ReadFinalInstalledState(tools, []string{filepath.Join(home, ".bun/bin/bun"), filepath.Join(home, ".bun/bin/bunx")})
	return states, errors.Join(append(problems, err)...)
}
