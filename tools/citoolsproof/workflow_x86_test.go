//go:build citoolsproof_workflow

// The x86-64 carrier's real install, cached/transferred refusal and final-state readings.
package citoolsproof

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	mise := func(only ...string) func(Inventory, string) []wfObject {
		return func(inventory Inventory, machine string) []wfObject { return wfMiseRows(inventory, machine, only...) }
	}
	jj := wfObject{Row: "jj", Caller: ".github/actions/install-jj", Path: wfOnPathAt("jj", wfHome(".local/bin/jj")), Version: []string{"--version"}, Mode: 0o755, Exec: true}
	omp := wfObject{Row: "omp", Caller: ".github/actions/install-omp", Path: wfFromEnv("LEGION_TEST_OMP"), Version: []string{"--version"}, Exec: true}
	installs := map[string]wfInstall{
		"healthy-omp":          {Test: "TestInstalledTool", Source: "github-release", Objects: x86Objects(omp)},
		"head-omp":             {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: x86Objects(omp)},
		"healthy-gitleaks":     {Test: "TestSingleSourceInstall", Source: "github-release", Objects: x86Objects(wfObject{Row: "no_second_source:gitleaks", Caller: ".github/scripts/release-push.sh"})},
		"healthy-baseline-bun": {Test: "TestBaselineBun", Source: "npm", Objects: x86Objects(wfBunObject("bun-linux-x64-baseline"))},
		"healthy-models":       wfModelInstall(false, "github-release"),
		"healthy-java-models":  wfModelInstall(true, "github-release"),
		"healthy-mise-rows":    {Test: "TestInstalledTool", Source: "github-release", Objects: mise()},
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
		"head-mise-rows":       {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: mise()},
		"fallback-models":      wfModelInstall(false, "ghcr-mirror"),
		"fallback-java-models": wfModelInstall(true, "ghcr-mirror"),
		"cold-oras":            {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: mise("oras")},
	}
	return &wfJob{Installs: installs, Unstaged: []string{"bazel-remote"}}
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

// TestMiseSeedLocation seeds the actual manifest-backed github spec install-jj reads,
// with staged jj bytes changed once. No removed worker ARG default is parsed.
func TestMiseSeedLocation(t *testing.T) {
	r := wfBegin(t)
	if r.id != "jj-primary" {
		t.Fatalf("no seeded case %q", r.id)
	}
	tree := r.tree()
	row := wfPayloadRow(t, tree, "jj")
	repo, ok := strings.CutPrefix(row.MirrorFrom, "https://github.com/")
	repo, _, found := strings.Cut(repo, "/releases/")
	if !ok || !found {
		t.Fatalf("jj mirror_from names no GitHub release: %q", row.MirrorFrom)
	}
	spec := "github:" + repo + "@" + row.Version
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

// x86Corruption is a retained corrupted-payload case: the row, the source whose
// changed bytes the install must refuse, the source that must stay untried, whether the source
// is read exactly once (mise's own fetch, which install-mise stops after), and whether the
// changed object is cached on the runner rather than served.
type x86Corruption struct {
	Name, Row, Source, Untried string
	Once, Cached               bool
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
	{Name: "conftest-primary", Row: "conftest", Source: "github-release", Untried: "ghcr-mirror", Once: true},
	{Name: "conftest-second-source", Row: "conftest", Source: "ghcr-mirror"},
	{Name: "oras-primary", Row: "oras", Source: "github-release", Untried: "ghcr-mirror", Once: true},
	{Name: "oras-second-source", Row: "oras", Source: "ghcr-mirror"},
	{Name: "jv-primary", Row: "jv", Source: "github-release", Untried: "ghcr-mirror", Once: true},
	{Name: "jv-second-source", Row: "jv", Source: "ghcr-mirror"},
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
		logPath := os.Getenv("CI_TOOLS_STEP_LOG")
		log, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("no actual caller log for %s: %v", c.Name, err)
		}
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
			native := strings.Contains(line, "mise refused the bytes") && strings.Contains(line, "not the tarball mise.lock pins") && bytes.Contains(log, []byte("Checksum mismatch"))
			if digest || member || native {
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
		}
		for _, receipt := range r.rowReceipts(row, exit) {
			if receipt.Kind == "transfer" {
				r.receipts = append(r.receipts, receipt)
			}
		}
		x86FinalState(t, r, c, inventory, refused)
	})
}

// x86CachedEvidence holds a cached case to the changed object the reading before its action
// established, and to no alternate: the origin served this row nothing in this window, which only
// the origin's own log can show. The seeded jj must still be the changed bytes, since a download
// in its place would have installed, and mise must be in place, since a failure before mise read
// the seed refused nothing.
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
		if _, err := exec.LookPath("mise"); err != nil {
			t.Errorf("no mise is in place, so the step failed before mise read the seeded install: %v", err)
		}
	}
	return cached
}

// x86FinalState is what a refused install must leave: no Bun at all for the Bun cases, mise
// holding exactly the head's tools put back before this row and none from this row on, no jj
// written for the seeded case, and for every other row each object the job recorded for it still
// its pinned bytes or gone. Each install case of this job that leaves an object of the row ran
// and was read before the refusals, so its successful record must be there to hold.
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
	}
	mise := wfMiseRows(inventory, r.machine)
	if i := slices.IndexFunc(mise, func(o wfObject) bool { return o.Row == c.Row }); i >= 0 {
		tree := r.tree()
		for j, object := range mise {
			spec, err := wfMiseSpec(wfPayloadRow(t, tree, object.Row))
			if err != nil {
				t.Fatal(err)
			}
			x86PathEvidence(t, "refused-"+object.Row, wfMiseEntry(spec))
			if held := wfMiseHolds(spec); held != (j < i) {
				t.Errorf("mise holds %s: %v; before %s only the tools put back after their own cases are installed", spec, held, c.Name)
			}
		}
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
	// Objects; of their rows only Conftest has a corrupted-payload case, a subject read above.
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

// ---------------------------------------------------------------- installs with nowhere to go

// x86Nowhere are the two groups of installs with nowhere to go, in the order the job runs them.
var x86Nowhere = map[string][]string{
	"nowhere-baseline":  {"crane", "changie", "jj", "bun", "elan", "uv", "pulumi-docker", "pulumi-cli"},
	"nowhere-mise-rows": {"jv", "oras", "conftest"},
}

// TestNowhereInstalls reads one group of installs with nowhere to go (CASE): each failed, and
// each failed in its own time, its window from its own mark to the next install's mark (the last
// to now) short of RefusalLimit, since a step the runner ends at timeout-minutes also fails. A
// mise-row install must also leave mise holding none of its tool.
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
			if group == "nowhere-mise-rows" {
				spec, err := wfMiseSpec(wfPayloadRow(t, r.tree(), install))
				if err != nil {
					t.Fatal(err)
				}
				x86PathEvidence(t, "refused-"+install, wfMiseEntry(spec))
				if wfMiseHolds(spec) {
					t.Errorf("mise holds %s after its install with nowhere to go failed", spec)
				}
			}
		})
	}
}

// ---------------------------------------------------------------- what the runner holds

// TestFinalInstalledTools reads what the runner holds after the retained refusals. Each tool
// still answers its pinned version through a version process whose status is read apart from
// its output, jj is its row's bytes, each installer subject is still the member its row pins,
// jv still applies a schema, and neither the refused bun nor its bunx remains. Every failure is
// collected and every later tool is still read.
func TestFinalInstalledTools(t *testing.T) {
	t.Run("installed", func(t *testing.T) {
		r := wfBegin(t)
		states, err := x86FinalInstalledTools(r, r.tree(), r.inventory())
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

func x86FinalInstalledTools(r *wfReading, tree *PayloadTree, inventory Inventory) ([]InstalledState, error) {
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
	// Each installer subject (Conftest, ORAS and jv) must still be the member its row's verified
	// archive pins, compared as its install reading compares it. jv's schema reading stands in for
	// a version answer and adds to that comparison; it does not replace it.
	for _, object := range wfMiseRows(inventory, r.machine) {
		path, err := r.miseInstalled(object.Row)
		pinned := ""
		if err == nil {
			var pinErr error
			if pinned, pinErr = wfPinnedDigest(tree, wfPayloadRow(t, tree, object.Row), path, object.Member); pinErr != nil {
				problems = append(problems, fmt.Errorf("%s: %w", object.Row, pinErr))
			}
		}
		if object.Check != nil {
			x86PathEvidence(t, "final-"+object.Row, path)
			if err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", object.Row, err))
			} else if err := object.Check(r, path); err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", object.Row, err))
			}
			continue
		}
		read(object.Row, object.Row, path, err, object.Version, pinned)
	}
	states, err := ReadFinalInstalledState(tools, []string{filepath.Join(home, ".bun/bin/bun"), filepath.Join(home, ".bun/bin/bunx")})
	return states, errors.Join(append(problems, err)...)
}
