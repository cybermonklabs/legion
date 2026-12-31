//go:build testhooks

package rerankcopy

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var gitleaksBinary = cmp.Or(os.Getenv("RERANK_COPY_GITLEAKS"), "/usr/local/bin/gitleaks")

const (
	gitleaksVersion = "8.30.1"
	leakTextsDir    = "texts"
	leakReportName  = "report.json"
	leadBeforeText  = "\n"
)

var (
	leakSearchID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	leakRuleID       = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	leakScannedBytes = regexp.MustCompile(`\bscanned ~([0-9]+) bytes\b`)
)

type gitleaksOutput struct {
	stdout bytes.Buffer
	stderr bytes.Buffer
}

type leakFinding struct {
	RuleID string
	File   string
}

func scanForSecrets(gitleaks string, dir string, texts map[string][]string) (flagged map[string][]string, scanned int, err error) {
	return scanForSecretsCapturing(gitleaks, dir, texts, &gitleaksOutput{})
}

func scanForSecretsCapturing(gitleaks string, dir string, texts map[string][]string, out *gitleaksOutput) (flagged map[string][]string, scanned int, err error) {
	if !filepath.IsAbs(gitleaks) {
		return nil, 0, errors.New("scanForSecrets: the gitleaks path must be absolute")
	}
	if len(texts) == 0 {
		return nil, 0, errors.New("scanForSecrets: no searches to scan")
	}
	for id, list := range texts {
		if !leakSearchID.MatchString(id) {
			return nil, 0, errors.New("scanForSecrets: a search id is not 1 to 128 of A-Z, a-z, 0-9, _ and -, beginning with a letter or digit")
		}
		if len(list) == 0 {
			return nil, 0, fmt.Errorf("scanForSecrets: search %s has no texts", id)
		}
	}
	work, err := os.MkdirTemp(dir, "leaks-")
	if err != nil {
		return nil, 0, fmt.Errorf("scanForSecrets: make the scan directory: %w", err)
	}
	defer func() {
		if left := removeScanDir(work); left != nil {
			flagged, scanned = nil, 0
			err = errors.Join(err, left)
		}
	}()
	owner, written, count, err := writeTexts(filepath.Join(work, leakTextsDir), texts)
	if err != nil {
		return nil, 0, err
	}
	cmd := exec.Command(gitleaks, "dir",
		"--no-banner", "--no-color", "--log-level=info",
		"--redact=100",
		"--report-format=json", "--report-path="+leakReportName,
		"--exit-code=0",
		"--ignore-gitleaks-allow",
		"--gitleaks-ignore-path=.",
		leakTextsDir)
	cmd.Dir = work
	cmd.Env = []string{}
	cmd.Stdout = &out.stdout
	cmd.Stderr = &out.stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, 0, fmt.Errorf("scanForSecrets: gitleaks exited %d", exit.ExitCode())
		}
		return nil, 0, fmt.Errorf("scanForSecrets: run gitleaks: %w", err)
	}
	read, err := gitleaksReadBytes(out.stderr.Bytes())
	if err != nil {
		return nil, 0, err
	}
	if read != written {
		return nil, 0, fmt.Errorf("scanForSecrets: gitleaks read %d of the %d bytes written, so some texts went unread", read, written)
	}
	findings, err := readLeakReport(filepath.Join(work, leakReportName))
	if err != nil {
		return nil, 0, err
	}
	rules := make(map[string]map[string]bool)
	for _, finding := range findings {
		name, inTexts := strings.CutPrefix(finding.File, leakTextsDir+"/")
		id, known := owner[name]
		if !inTexts || !known {
			return nil, 0, errors.New("scanForSecrets: a finding names a file this scan did not write")
		}
		if !leakRuleID.MatchString(finding.RuleID) {
			return nil, 0, errors.New("scanForSecrets: a finding carries a rule id that is no rule name")
		}
		if rules[id] == nil {
			rules[id] = make(map[string]bool)
		}
		rules[id][finding.RuleID] = true
	}
	flagged = make(map[string][]string, len(rules))
	for id, set := range rules {
		flagged[id] = slices.Sorted(maps.Keys(set))
	}
	return flagged, count, nil
}

func writeTexts(textDir string, texts map[string][]string) (owner map[string]string, written int64, count int, err error) {
	if err := os.Mkdir(textDir, 0o700); err != nil {
		return nil, 0, 0, fmt.Errorf("scanForSecrets: make the text directory: %w", err)
	}
	owner = make(map[string]string)
	for _, id := range slices.Sorted(maps.Keys(texts)) {
		for i, text := range texts[id] {
			name := id + "_" + strconv.Itoa(i)
			body := leadBeforeText + text
			if err := writeNewFile(filepath.Join(textDir, name), body); err != nil {
				return nil, 0, 0, err
			}
			owner[name] = id
			written += int64(len(body))
			count++
		}
	}
	return owner, written, count, nil
}

func writeNewFile(path string, body string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("scanForSecrets: create a text file: %w", err)
	}
	if _, err := file.WriteString(body); err != nil {
		file.Close()
		return fmt.Errorf("scanForSecrets: write a text file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("scanForSecrets: close a text file: %w", err)
	}
	return nil
}

func gitleaksReadBytes(stderr []byte) (int64, error) {
	counts := leakScannedBytes.FindAllSubmatch(stderr, -1)
	if len(counts) != 1 {
		return 0, fmt.Errorf("scanForSecrets: gitleaks printed %d byte counts, not 1, so nothing shows what it read", len(counts))
	}
	read, err := strconv.ParseInt(string(counts[0][1]), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("scanForSecrets: gitleaks' byte count: %w", err)
	}
	return read, nil
}

func readLeakReport(path string) ([]leakFinding, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("scanForSecrets: read the gitleaks report: %w", err)
	}
	var findings []leakFinding
	if err := json.Unmarshal(raw, &findings); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return nil, fmt.Errorf("scanForSecrets: the gitleaks report is not JSON at byte %d", syntax.Offset)
		}
		return nil, errors.New("scanForSecrets: the gitleaks report is not a list of findings")
	}
	if findings == nil {
		return nil, errors.New("scanForSecrets: the gitleaks report holds no list")
	}
	return findings, nil
}

func removeScanDir(work string) error {
	if err := os.RemoveAll(work); err != nil {
		return fmt.Errorf("scanForSecrets: remove the scan directory: %w", err)
	}
	if _, err := os.Lstat(work); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("scanForSecrets: the scan directory %s is still there", work)
	}
	return nil
}

const (
	base32Chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	alnumChars  = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	base64Chars = alnumChars + "+/"
	digitChars  = "0123456789"
)

type plantedSecret struct {
	label string
	value string
}

func madeUp(label string, alphabet string, n int) string {
	var made strings.Builder
	for round := 0; made.Len() < n; round++ {
		sum := sha256.Sum256([]byte(label + "/" + strconv.Itoa(round)))
		for _, b := range sum {
			if made.Len() == n {
				break
			}
			made.WriteByte(alphabet[int(b)%len(alphabet)])
		}
	}
	return made.String()
}

func requireGitleaks(t *testing.T) {
	t.Helper()
	version, err := exec.Command(gitleaksBinary, "version").Output()
	if err != nil {
		t.Fatalf("%s version: %v", gitleaksBinary, err)
	}
	if got := strings.TrimSpace(string(version)); got != gitleaksVersion {
		t.Fatalf("%s is gitleaks %s; these tests are written against %s", gitleaksBinary, got, gitleaksVersion)
	}
}

func scriptBinary(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gitleaks")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func recordWorkDir(marker string) string {
	return "pwd > '" + marker + "'\n"
}

func requireScanDirGone(t *testing.T, marker string, parent string) {
	t.Helper()
	recorded, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("the binary recorded no working directory: %v", err)
	}
	ran := strings.TrimSpace(string(recorded))
	realParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(ran) != realParent {
		t.Errorf("gitleaks ran in %s, not in a directory of its own inside %s", ran, realParent)
	}
	if _, err := os.Lstat(ran); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the scan directory %s is still there (%v)", ran, err)
	}
	requireEmptyDir(t, parent)
}

func requireEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%s holds %d entries after the scan, want 0", dir, len(entries))
	}
}

func plantedIn(output []byte, planted []plantedSecret) []string {
	var labels []string
	for _, secret := range planted {
		if bytes.Contains(output, []byte(secret.value)) {
			labels = append(labels, secret.label)
		}
	}
	return labels
}

func runGitleaksOver(t *testing.T, texts map[string][]string, args ...string) (stdout []byte, stderr []byte) {
	t.Helper()
	work := t.TempDir()
	if _, _, _, err := writeTexts(filepath.Join(work, leakTextsDir), texts); err != nil {
		t.Fatal(err)
	}
	return runGitleaksIn(t, work, nil, args...)
}

func runGitleaksIn(t *testing.T, work string, env []string, args ...string) (stdout []byte, stderr []byte) {
	t.Helper()
	var out gitleaksOutput
	cmd := exec.Command(gitleaksBinary, append(append([]string{"dir", "--no-banner", "--no-color", "--exit-code=0"}, args...), leakTextsDir)...)
	cmd.Dir = work
	cmd.Env = append([]string{}, env...)
	cmd.Stdout = &out.stdout
	cmd.Stderr = &out.stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("gitleaks over %s: %v", work, err)
	}
	return out.stdout.Bytes(), out.stderr.Bytes()
}

func TestLeaksCatchPlantedSecrets(t *testing.T) {
	requireGitleaks(t)
	awsKeyID := "AKIA" + madeUp("aws access key id", base32Chars, 16)
	awsSecretKey := madeUp("aws secret access key", base64Chars, 40)
	githubToken := "ghp_" + madeUp("github personal access token", alnumChars, 36)
	pemBody := madeUp("pem private key body", base64Chars, 256)
	pemLines := strings.Join([]string{pemBody[:64], pemBody[64:128], pemBody[128:192], pemBody[192:]}, "\n")
	pemBlock := "-----BEGIN " + "RSA PRIVATE KEY-----\n" + pemLines + "\n-----END " + "RSA PRIVATE KEY-----"
	slackToken := "xoxb-" + madeUp("slack team", digitChars, 12) + "-" + madeUp("slack bot", digitChars, 13) + "-" + madeUp("slack bot secret", alnumChars, 24)
	texts := map[string][]string{
		"aws": {
			"copy run setup",
			"Before the run, export aws_access_key_id=" + awsKeyID + " and aws_secret_access_key=" + awsSecretKey + " in the shell.",
		},
		"github": {
			"push with " + githubToken + " from the runner",
			"The runner pushes the branch after the build.",
		},
		"pem": {
			"retired signing material",
			"The retired signing material follows.\n" + pemBlock + "\nIt was rotated in November.",
		},
		"slack": {
			"bot posts",
			"The bot posts a summary each morning.",
			"It posts as " + slackToken + " in the build channel.",
		},
		"clean": {
			"how the reranker orders lists",
			"Tonight the paired comparison reads the copy and grades each list by hand before anyone looks at the scores.",
		},
	}
	want := map[string]string{
		"aws":    "aws-access-token",
		"github": "github-pat",
		"pem":    "private-key",
		"slack":  "slack-bot-token",
	}
	planted := []plantedSecret{
		{"aws access key id", awsKeyID},
		{"aws secret access key", awsSecretKey},
		{"github token", githubToken},
		{"pem block", pemBlock},
		{"pem body line", pemBody[:64]},
		{"slack token", slackToken},
	}

	parent := t.TempDir()
	marker := filepath.Join(t.TempDir(), "scan-dir")
	binary := scriptBinary(t, recordWorkDir(marker)+"exec '"+gitleaksBinary+"' \"$@\"\n")
	var out gitleaksOutput
	flagged, scanned, err := scanForSecretsCapturing(binary, parent, texts, &out)
	if err != nil {
		t.Fatalf("scanForSecrets: %v", err)
	}
	t.Logf("scanned %d texts; flagged %v", scanned, flagged)

	total := 0
	for _, list := range texts {
		total += len(list)
	}
	if scanned != total {
		t.Errorf("scanned %d texts, want %d", scanned, total)
	}
	for id, rule := range want {
		if !slices.Contains(flagged[id], rule) {
			t.Errorf("search %s is flagged with %v, want %s among them", id, flagged[id], rule)
		}
	}
	if rules, ok := flagged["clean"]; ok {
		t.Errorf("the clean search is flagged with %v, want no flag", rules)
	}
	if len(flagged) != len(want) {
		t.Errorf("%d searches are flagged, want %d: %v", len(flagged), len(want), slices.Sorted(maps.Keys(flagged)))
	}
	for id, rules := range flagged {
		if !slices.IsSorted(rules) || len(slices.Compact(slices.Clone(rules))) != len(rules) {
			t.Errorf("search %s has rules %v, want them sorted and distinct", id, rules)
		}
	}

	requireScanDirGone(t, marker, parent)

	if !leakScannedBytes.Match(out.stderr.Bytes()) {
		t.Fatalf("the captured stderr holds no scan summary, so the capture did not see gitleaks")
	}
	if labels := plantedIn(out.stdout.Bytes(), planted); len(labels) != 0 {
		t.Errorf("gitleaks' stdout holds the planted %v", labels)
	}
	if labels := plantedIn(out.stderr.Bytes(), planted); len(labels) != 0 {
		t.Errorf("gitleaks' stderr holds the planted %v", labels)
	}

	controlOut, controlErr := runGitleaksOver(t, texts, "--redact=0", "--verbose")
	seen := plantedIn(append(slices.Clone(controlOut), controlErr...), planted)
	for _, label := range []string{"aws access key id", "github token", "pem block", "slack token"} {
		if !slices.Contains(seen, label) {
			t.Errorf("the unredacted verbose control run does not show the planted %s, so the output check above could not see it either", label)
		}
	}
}

func TestLeaksCatchWhatGitleaksPassesByDefault(t *testing.T) {
	requireGitleaks(t)
	githubToken := "ghp_" + madeUp("github token gitleaks passes by default", alnumChars, 36)
	texts := map[string][]string{
		"exe":   {"MZ " + githubToken},
		"pdf":   {"%PDF-1.7 " + githubToken},
		"rtf":   {`{\rtf1 ` + githubToken},
		"flash": {"CWS " + githubToken},
		"allow": {"export GH=" + githubToken + " # gitleaks:allow"},
	}
	noRules := "GITLEAKS_CONFIG_TOML=title = \"no rules\"\n"
	name, value, _ := strings.Cut(noRules, "=")
	t.Setenv(name, value)

	flagged, scanned, err := scanForSecrets(gitleaksBinary, t.TempDir(), texts)
	if err != nil {
		t.Fatalf("scanForSecrets: %v", err)
	}
	if scanned != len(texts) {
		t.Errorf("scanned %d texts, want %d", scanned, len(texts))
	}
	for id := range texts {
		if !slices.Contains(flagged[id], "github-pat") {
			t.Errorf("search %s is flagged with %v, want github-pat among them", id, flagged[id])
		}
	}

	raw := t.TempDir()
	if err := os.Mkdir(filepath.Join(raw, leakTextsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	for id, list := range texts {
		if err := writeNewFile(filepath.Join(raw, leakTextsDir, id), list[0]); err != nil {
			t.Fatal(err)
		}
	}
	runGitleaksIn(t, raw, nil, "--redact=100", "--report-format=json", "--report-path="+leakReportName)
	if findings, err := readLeakReport(filepath.Join(raw, leakReportName)); err != nil || len(findings) != 0 {
		t.Errorf("gitleaks with its own defaults found %d leaks (%v), want 0: the leading newline and --ignore-gitleaks-allow guard nothing", len(findings), err)
	}

	inherited := t.TempDir()
	if _, _, _, err := writeTexts(filepath.Join(inherited, leakTextsDir), texts); err != nil {
		t.Fatal(err)
	}
	runGitleaksIn(t, inherited, []string{noRules}, "--redact=100", "--ignore-gitleaks-allow", "--report-format=json", "--report-path="+leakReportName)
	if findings, err := readLeakReport(filepath.Join(inherited, leakReportName)); err != nil || len(findings) != 0 {
		t.Errorf("gitleaks under %s found %d leaks (%v), want 0: an emptied environment guards nothing", name, len(findings), err)
	}
}

func TestLeaksRefusesAMissingBinary(t *testing.T) {
	texts := map[string][]string{"q1": {"how the reranker orders lists", "The reranker moves the design note up two places."}}
	requireRefused := func(t *testing.T, flagged map[string][]string, scanned int, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("scanForSecrets returned no error")
		}
		if flagged != nil || scanned != 0 {
			t.Errorf("scanForSecrets returned flags %v over %d texts, want none over 0", flagged, scanned)
		}
	}

	t.Run("a path with no file", func(t *testing.T) {
		parent := t.TempDir()
		flagged, scanned, err := scanForSecrets(filepath.Join(t.TempDir(), "gitleaks"), parent, texts)
		requireRefused(t, flagged, scanned, err)
		requireEmptyDir(t, parent)
	})

	t.Run("a relative path", func(t *testing.T) {
		parent := t.TempDir()
		flagged, scanned, err := scanForSecrets("gitleaks", parent, texts)
		requireRefused(t, flagged, scanned, err)
		requireEmptyDir(t, parent)
	})

	t.Run("a binary that fails", func(t *testing.T) {
		parent := t.TempDir()
		marker := filepath.Join(t.TempDir(), "scan-dir")
		flagged, scanned, err := scanForSecrets(scriptBinary(t, recordWorkDir(marker)+"exit 1\n"), parent, texts)
		requireRefused(t, flagged, scanned, err)
		requireScanDirGone(t, marker, parent)
	})

	t.Run("a binary that writes no report", func(t *testing.T) {
		parent := t.TempDir()
		marker := filepath.Join(t.TempDir(), "scan-dir")
		script := recordWorkDir(marker) + "echo 'INF scanned ~" + strconv.Itoa(len(leadBeforeText)*2+len(texts["q1"][0])+len(texts["q1"][1])) + " bytes' >&2\nexit 0\n"
		flagged, scanned, err := scanForSecrets(scriptBinary(t, script), parent, texts)
		requireRefused(t, flagged, scanned, err)
		requireScanDirGone(t, marker, parent)
	})

	t.Run("a binary that reads nothing", func(t *testing.T) {
		parent := t.TempDir()
		marker := filepath.Join(t.TempDir(), "scan-dir")
		script := recordWorkDir(marker) + "printf '[]' > " + leakReportName + "\necho 'INF scanned ~0 bytes (0) in 1ms' >&2\nexit 0\n"
		flagged, scanned, err := scanForSecrets(scriptBinary(t, script), parent, texts)
		requireRefused(t, flagged, scanned, err)
		requireScanDirGone(t, marker, parent)
	})
}
