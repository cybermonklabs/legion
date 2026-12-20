package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
)

const trainHead = "0123456789abcdef0123456789abcdef01234567"

// TestScanTrainLinesRefusesEveryLineOutsideItsForms: a reduced train file passes only in the line
// forms the private adapter writes. A line with any other text, an issue key, a Dispatch link, a
// hostname or a session id among it, is refused for its form; none is refused for naming one.
func TestScanTrainLinesRefusesEveryLineOutsideItsForms(t *testing.T) {
	t.Parallel()
	valid := "READY #12 " + trainHead + " 2026-12-08T15:08:03Z\nSTACKED #13 " + trainHead + " 2026-12-08T15:09:00Z\nWITHDRAW #12 2026-12-08T16:00:00Z\n"
	if err := scanTrainLines([]byte(valid)); err != nil {
		t.Fatalf("the allowed forms are refused: %v", err)
	}
	for _, line := range []string{
		"READY #14 " + trainHead + " 2026-12-08T15:10:00Z KEY-7",
		"WITHDRAW #14 2026-12-08T15:10:00Z dispatch://",
		"STACKED #14 " + trainHead + " 2026-12-08T15:10:00Z reader.example.com",
		"READY #14 00000000-0000-4000-8000-000000000000 2026-12-08T15:10:00Z",
		"READY 14 2026-12-08T15:10:00Z",
		"WITHDRAW #14 " + trainHead + " 2026-12-08T15:10:00Z",
		"READY #14 " + trainHead + " 2026-12-08 15:10:00",
	} {
		err := scanTrainLines([]byte(valid + line + "\n"))
		if err == nil || !strings.Contains(err.Error(), "train line 4 is not READY") {
			t.Errorf("%q: %v, want the refusal of its form", line, err)
		}
	}
	if err := scanTrainLines([]byte(strings.TrimSuffix(valid, "\n"))); err == nil {
		t.Error("a file whose last line has no newline is accepted")
	}
}

// needPython skips where the pod's Python is absent; the reducer runs only in the issue pod.
func needPython(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skipf("the reducer runs version 23's own classification with python3: %v", err)
	}
}

// v23TrainLines is the oracle: the pinned version 23 copy's own train_lines over a whole comment
// list, served as its cached Dispatch read, so it makes no call. Its JSON answer holds lines,
// no_pr, no_head and error, or raised, the exception v23 raised, when it cannot read the list.
func v23TrainLines(t *testing.T, comments []byte) string {
	t.Helper()
	copied := filepath.Join(t.TempDir(), "ci-reading.py")
	if err := os.WriteFile(copied, readingSources["ci-reading-v23"], 0o600); err != nil {
		t.Fatal(err)
	}
	const oracle = `import importlib.util, json, sys
spec = importlib.util.spec_from_file_location("ci_reading_v23", sys.argv[1])
v23 = importlib.util.module_from_spec(spec)
spec.loader.exec_module(v23)
class Cached:
    def __init__(self, comments): self.comments = comments
    def _file(self, key): return None
    def _load(self, path): return self.comments
    def stamp(self, *args): pass
try:
    got = v23.train_lines(Cached(json.load(sys.stdin)))
except Exception as e:
    got = {"raised": f"{type(e).__name__}: {e}"}
print(json.dumps(got))
`
	cmd := exec.Command("python3", "-I", "-B", "-c", oracle, copied)
	cmd.Stdin = bytes.NewReader(comments)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("version 23's train_lines: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestReduceTrainCommentsWritesWhatV23Reads(t *testing.T) {
	t.Parallel()
	needPython(t)
	comments := []map[string]string{
		{"id": "a", "body": "READY #7806 " + trainHead + " KEY-7\n\nThe tests pass.", "created_at": "2026-12-08T15:08:03.473616Z"},
		{"id": "b", "body": "  STACKED 7807 " + trainHead + " on top of #7806", "created_at": "2026-12-08T15:09:00Z"},
		{"id": "c", "body": "WITHDRAWN READY #7806 because KEY-7 changed", "created_at": "2026-12-08T16:00:00Z"},
		{"id": "d", "body": "WITHDRAW 7807 " + trainHead, "created_at": "2026-12-08T16:01:00Z"},
		{"id": "e", "body": "READY #7808 abc123 KEY-7", "created_at": "2026-12-08T16:02:00Z"},
		{"id": "h", "body": "STACKED 7810, the head comes later", "created_at": "2026-12-08T16:02:30Z"},
		{"id": "g", "body": "Merged; READY #7809 " + trainHead + " is next.", "created_at": "2026-12-08T16:04:00Z"},
		{"id": "i", "body": "Hello", "created_at": "2026-12-08T16:05:00Z"},
	}
	raw, err := json.Marshal(comments)
	if err != nil {
		t.Fatal(err)
	}
	content, err := reduceTrainComments(context.Background(), raw, "KEY-1")
	if err != nil {
		t.Fatal(err)
	}
	want := "READY #7806 " + trainHead + " 2026-12-08T15:08:03Z\nSTACKED #7807 " + trainHead + " 2026-12-08T15:09:00Z\nWITHDRAW #7806 2026-12-08T16:00:00Z\nWITHDRAW #7807 2026-12-08T16:01:00Z\nREADY #7808 2026-12-08T16:02:00Z\nSTACKED #7810 2026-12-08T16:02:30Z\n"
	if string(content) != want {
		t.Errorf("reduced lines:\n%s\nwant:\n%s", content, want)
	}
	cache, err := trainCache(content)
	if err != nil {
		t.Fatal(err)
	}
	var read []struct {
		Body      string `json:"body"`
		CreatedAt string `json:"created_at"`
	}
	if err := json.Unmarshal(cache, &read); err != nil || len(read) != 6 || read[0].Body != "READY #7806 "+trainHead || read[0].CreatedAt != "2026-12-08T15:08:03Z" || read[4].Body != "READY #7808" {
		t.Errorf("the cache version 23 reads is %s (%v)", cache, err)
	}
	if got, want := v23TrainLines(t, cache), v23TrainLines(t, raw); got != want {
		t.Errorf("version 23 over the reduced file reads %s, over the comments %s", got, want)
	}
}

func TestReduceTrainCommentsMatchesV23OnTheReviewersCases(t *testing.T) {
	t.Parallel()
	needPython(t)
	// The nine cases of the review at f17b6d96: an ASCII control, then Unicode separators,
	// decimal digits and word boundaries, Python's wider strip() and an integer outside int64,
	// where a Go mirror of v23's patterns read another result than v23.
	for _, c := range []struct{ name, body string }{
		{"ASCII_no_PR", "WITHDRAWN as discussed"},
		{"NBSP_no_PR", "\u00a0WITHDRAWN as discussed"},
		{"Unicode_separator", "READY\u00a0#12 " + trainHead},
		{"Unicode_decimal_digits", "READY #\u0661\u0662 " + trainHead},
		{"Unicode_SHA_boundary", "READY #12 " + trainHead + "é"},
		{"Unicode_withdraw_number_boundary", "WITHDRAW 12é #13"},
		{"Unicode_withdraw_word_boundary", "WITHDRAWé #13"},
		{"Python_strip_control", "\u001cREADY #12 " + trainHead},
		{"Unbounded_decimal", "READY #" + strings.Repeat("9", 30) + " missing-head"},
	} {
		raw, err := json.Marshal([]map[string]string{
			{"id": "baseline", "body": "READY #1 " + trainHead, "created_at": "2026-12-08T15:08:03Z"},
			{"id": "candidate", "body": c.body, "created_at": "2026-12-08T15:09:03Z"},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := v23TrainLines(t, raw)
		var counts struct {
			NoPR int `json:"no_pr"`
		}
		if err := json.Unmarshal([]byte(want), &counts); err != nil {
			t.Fatal(err)
		}
		content, err := reduceTrainComments(context.Background(), raw, "KEY-1")
		if counts.NoPR > 0 {
			if err == nil || content != nil || !strings.Contains(err.Error(), "dispatch://KEY-1/comment/candidate") {
				t.Errorf("%s: version 23 reads %s; file %q, %v, want no file and a refusal naming the candidate's link", c.name, want, content, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: version 23 reads %s; the reducer refuses: %v", c.name, want, err)
			continue
		}
		cache, err := trainCache(content)
		if err != nil {
			t.Fatal(err)
		}
		if got := v23TrainLines(t, cache); got != want {
			t.Errorf("%s: version 23 over the reduced file %q reads %s, over the comments %s", c.name, content, got, want)
		}
	}
}

// v23Read is the oracle's answer decoded: each line as v23 holds it, [time, kind, pull request,
// head] with the time in epoch seconds or null and the head null for a withdraw, or the exception
// v23 raised.
type v23Read struct {
	Lines  [][]json.RawMessage `json:"lines"`
	NoPR   int                 `json:"no_pr"`
	NoHead int                 `json:"no_head"`
	Raised string              `json:"raised"`
}

func readV23(t *testing.T, comments []byte) v23Read {
	t.Helper()
	var got v23Read
	if err := json.Unmarshal([]byte(v23TrainLines(t, comments)), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// approvedForm renders one of v23's own lines in the public form that would have to carry it,
// from v23's values alone; it is empty when v23 holds no time for the line, since every approved
// form ends with one.
func approvedForm(t *testing.T, line []json.RawMessage) string {
	t.Helper()
	if len(line) != 4 {
		t.Fatalf("version 23's line %s", line)
	}
	var at *float64
	var kind string
	var pr json.Number
	var head *string
	d := json.NewDecoder(bytes.NewReader(line[2]))
	d.UseNumber()
	if json.Unmarshal(line[0], &at) != nil || json.Unmarshal(line[1], &kind) != nil || d.Decode(&pr) != nil || json.Unmarshal(line[3], &head) != nil {
		t.Fatalf("version 23's line %s", line)
	}
	if at == nil {
		return ""
	}
	form := kind + " #" + pr.String()
	if head != nil {
		form += " " + *head
	}
	return form + " " + time.Unix(int64(*at), 0).UTC().Format("2006-01-02T15:04:05Z")
}

// noPublicLineCases are train comments for which v23's own read has no approved public line: a
// line v23 reads whose pull request or time no approved form writes, or a comment v23 raises on.
var noPublicLineCases = []struct {
	name      string
	body      any
	createdAt string
	raises    bool
}{
	{"pull request 0", "READY #0 " + trainHead, "2026-12-08T15:09:03Z", false},
	{"no creation time", "READY #12 " + trainHead, "", false},
	{"a time v23 cannot parse", "READY #12 " + trainHead, "Monday", true},
	{"a body that is no text", 7, "2026-12-08T15:09:03Z", true},
}

func noPublicLineComments(t *testing.T, body any, createdAt string) []byte {
	t.Helper()
	raw, err := json.Marshal([]any{
		map[string]any{"id": "baseline", "body": "READY #1 " + trainHead, "created_at": "2026-12-08T15:08:03Z"},
		map[string]any{"id": "candidate", "body": body, "created_at": createdAt},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestReduceTrainCommentsRefusesWhatNoPublicLineCarries(t *testing.T) {
	t.Parallel()
	needPython(t)
	for _, c := range noPublicLineCases {
		raw := noPublicLineComments(t, c.body, c.createdAt)
		// What v23 itself reads: it raises, or the candidate's line has no approved public form.
		got := readV23(t, raw)
		if c.raises {
			if got.Raised == "" {
				t.Errorf("%s: version 23 reads %+v, want it to raise", c.name, got)
				continue
			}
		} else {
			if got.Raised != "" || len(got.Lines) != 2 {
				t.Errorf("%s: version 23 reads %+v, want the baseline's line and the candidate's", c.name, got)
				continue
			}
			for _, line := range got.Lines {
				if form := approvedForm(t, line); form != "READY #1 "+trainHead+" 2026-12-08T15:08:03Z" && trainLine.MatchString(form) {
					t.Errorf("%s: version 23 reads the candidate as %q, which an approved public form carries", c.name, form)
				}
			}
		}
		// The adapter refuses the whole file and names the candidate.
		content, err := reduceTrainComments(context.Background(), raw, "KEY-1")
		if err == nil || content != nil || !strings.Contains(err.Error(), "dispatch://KEY-1/comment/candidate (") {
			t.Errorf("%s: version 23 reads %+v; file %q, %v, want no file and a refusal naming the candidate's link", c.name, got, content, err)
		}
	}
}

func TestCitationMarkersReplaceEachCitationAndNothingElse(t *testing.T) {
	t.Parallel()
	original := `TRAIN_ISSUE = "KEYA-8297"
out += ["fault (dispatch://KEYA-7852/comment/"
        "bb854fa9-f684-4e17-980e-ec81e9f727f1):", ""]
note = "a run (dispatch://KEYA-7797 R2), again dispatch://KEYA-7797, census dispatch://KEYA-8063/artifact/api-record-contract-md@v9, done"
line = f"read from dispatch://{TRAIN_ISSUE}'s comments"
ok = artifact.startswith("dispatch://")
m = re.fullmatch(r"(dispatch://[^\s@]+/artifact/[^\s@/]+)@v?([1-9][0-9]*)", text)
usage = "<dispatch://…/artifact/<slug>>@<version> or <dispatch:// artifact>"
`
	want := `TRAIN_ISSUE = "ACME-8297"
out += ["fault ([citation 1]"
        "):", ""]
note = "a run ([citation 2] R2), again [citation 2], census [citation 3], done"
line = f"read from [citation 4]'s comments"
ok = artifact.startswith("dispatch://")
m = re.fullmatch(r"(dispatch://[^\s@]+/artifact/[^\s@/]+)@v?([1-9][0-9]*)", text)
usage = "<dispatch://…/artifact/<slug>>@<version> or <dispatch:// artifact>"
`
	got, back, err := readingCopy([]byte(original), []string{"KEYA"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("copy:\n%s\nwant:\n%s", got, want)
	}
	printed := "fault ([citation 1]): a run ([citation 2] R2); census [citation 3]; read from [citation 4]'s comments; ACME-8297's train; [citation 5]"
	if got, want := mapKeysBack(printed, back), "fault (dispatch://KEYA-7852/comment/bb854fa9-f684-4e17-980e-ec81e9f727f1): a run (dispatch://KEYA-7797 R2); census dispatch://KEYA-8063/artifact/api-record-contract-md@v9; read from dispatch://KEYA-8297's comments; KEYA-8297's train; [citation 5]"; got != want {
		t.Errorf("mapped back %q, want %q", got, want)
	}
	if projects := projectsOf(back); !slices.Equal(projects, []string{"KEYA"}) {
		t.Errorf("projects %v, want only the ACME keys' KEYA", projects)
	}
	if _, _, err := readingCopy([]byte("a [citation 1] dispatch://KEYA-1"), []string{"KEYA"}); err == nil {
		t.Error("a reader that already holds a citation marker is accepted")
	}
	if _, _, err := readingCopy([]byte(`f"dispatch://{TRAIN_ISSUE}"`), []string{"KEYA"}); err == nil {
		t.Error("a TRAIN_ISSUE citation in a reader that sets no TRAIN_ISSUE is accepted")
	}
	for profile, source := range readingSources {
		for _, l := range strings.Split(string(source), "\n") {
			if m := citation.FindString(l); m != "" {
				t.Errorf("%s still cites %s", profile, m)
			}
		}
	}
}

func TestAcmeKeysChangesOnlyTheProjectsStandaloneKeys(t *testing.T) {
	t.Parallel()
	got, back, err := acmeKeys([]byte("KEYA-12 xKEYA-3 KEYA-4x _KEYA-5 LEGION-6 KEYB-7 OTHER-8\n"), []string{"KEYA", "KEYB", "LEGION"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "ACME-12 xKEYA-3 KEYA-4x _ACME-5 LEGION-6 ACME-7 OTHER-8\n"; string(got) != want {
		t.Errorf("transformed %q, want %q", got, want)
	}
	if mapKeysBack(string(got), back) != "KEYA-12 xKEYA-3 KEYA-4x _KEYA-5 LEGION-6 KEYB-7 OTHER-8\n" {
		t.Errorf("mapped back %q", mapKeysBack(string(got), back))
	}
	if _, _, err := acmeKeys([]byte("KEYA-12 KEYB-12"), []string{"KEYA", "KEYB"}); err == nil {
		t.Error("two keys with one number are accepted")
	}
	if _, _, err := acmeKeys([]byte("ACME-1 KEYA-2"), []string{"KEYA"}); err == nil {
		t.Error("a reader that already holds an ACME key is accepted")
	}
	for profile, source := range readingSources {
		if _, err := originalKeys(profile, source, nil); err == nil {
			t.Errorf("%s: the copy is accepted as its own original", profile)
		}
	}
	if path, err := trainCommentsPath(readingSources["ci-reading-v23"]); err != nil || path != "/api/v1/issues/ACME-8297/comments" {
		t.Errorf("version 23's train path is %q (%v)", path, err)
	}
	if _, err := trainCommentsPath(readingSources["ci-reading-v18"]); err == nil {
		t.Error("version 18 names a train issue")
	}
}

// windowGitHubStandIn answers a reading's GitHub calls: the rate limits, then three pages of the
// window's merges into main. WINDOW_REMAINING sets the GraphQL points left at page 2, `block`
// holds that page on WINDOW_FIFO and `split` fails it; WINDOW_PAGES counts the pages asked.
const windowGitHubStandIn = `#!/bin/sh
if [ "$1" != api ]; then exit 2; fi
if [ "$2" = rate_limit ]; then
  if [ "$4" = '.resources.core.limit, .resources.graphql.limit' ]; then
    printf '15000\n1000\n'
  elif [ "$4" = .resources.graphql.remaining ]; then
    printf '400\n'
  else
    exit 2
  fi
elif [ "$2" = graphql ]; then
  page=0
  if [ -f "$WINDOW_PAGES" ]; then page=$(cat "$WINDOW_PAGES"); fi
  page=$((page + 1))
  printf %s "$page" > "$WINDOW_PAGES"
  if [ "$WINDOW_REMAINING" = block ]; then
    # A child of the call, as legion gh's helpers are, blocked on a FIFO nothing writes.
    cat "$WINDOW_FIFO" >/dev/null 2>&1 &
    printf %s "$!" > "$WINDOW_CALL_CHILD"
    wait
    exit 1
  fi
  if [ "$WINDOW_REMAINING" = split ] && [ "$page" -eq 2 ]; then exit 1; fi
  remaining=390
  if [ "$page" -eq 2 ]; then remaining=$WINDOW_REMAINING; fi
  rate=''
  case "$4" in
    *rateLimit*) rate=$(printf '"rateLimit":{"remaining":%s,"cost":1},' "$remaining") ;;
  esac
  count=3
  if [ "$WINDOW_REMAINING" = split ] && [ "$page" -eq 1 ]; then count=1001; fi
  more=true
  if [ "$page" -eq 3 ]; then more=false; fi
  printf '{"data":{%s"search":{"issueCount":%s,"pageInfo":{"hasNextPage":%s,"endCursor":"page%s"},"nodes":[{"number":%s,"mergedAt":"2026-12-01T00:00:01Z","baseRefName":"main"}]}}}\n' "$rate" "$count" "$more" "$page" "$page"
else
  exit 2
fi
`

// checkPrivateNamesEnv names the repository's check-private-names.sh by the runfiles path its
// target's env gives it ($(rlocationpath //.github/scripts:check-private-names.sh)), so under
// Bazel a test reads the script from its runfiles rather than from a checkout it has none of.
const checkPrivateNamesEnv = "CHECK_PRIVATE_NAMES_SCRIPT"

// realPrivateNamesScript is the repository's check-private-names.sh: under Bazel (TEST_SRCDIR
// set) the runfile checkPrivateNamesEnv names, and a target that names none fails the test by
// name; outside Bazel the checkout's, as the reading itself finds it.
func realPrivateNamesScript(t *testing.T) string {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		runfile := os.Getenv(checkPrivateNamesEnv)
		if runfile == "" {
			t.Fatalf("%s is unset under Bazel: the target holds //.github/scripts:check-private-names.sh in its data and names its rlocationpath in %s", checkPrivateNamesEnv, checkPrivateNamesEnv)
		}
		return filepath.Join(srcdir, runfile)
	}
	script, err := privateNamesScript(context.Background())
	if err != nil {
		t.Fatalf("outside Bazel the test runs in a checkout of this repository: %v", err)
	}
	return script
}

// TestAReadingPublishesItsCompanysNamesAndRefusesAPrivateHost: a reading whose report prints an
// issue key, a Dispatch link and a session id is published with them, and one whose report prints
// a private internal host is refused by the repository's own check-private-names.sh, the control
// that the summary is scanned at all.
func TestAReadingPublishesItsCompanysNamesAndRefusesAPrivateHost(t *testing.T) {
	// Not parallel: t.Setenv puts the reader and GitHub stand-ins first on PATH.
	real := realPrivateNamesScript(t)
	check, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	// The planted host is built from parts, so the repository's own text names no such host.
	planted := "a job on runner." + strings.Join([]string{"internal", "quartz"}, ".")
	for _, c := range []struct {
		name, line, refusal string
	}{
		{"the company's own names", "see dispatch://ACME-8297/spec for KEY-7, session 00000000-0000-4000-8000-000000000000", ""},
		{"a private internal host", planted, "check-private-names.sh refuses the reading's summary"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			scratch, output := filepath.Join(root, "scratch"), filepath.Join(root, "output")
			scanner := filepath.Join(root, ".github", "scripts")
			for _, dir := range []string{bin, scratch, output, scanner} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(scanner, "check-private-names.sh"), check, 0o600); err != nil {
				t.Fatal(err)
			}
			python := "#!/bin/sh\nif [ \"$2\" = -c ]; then\n  printf '3.14.0\\n'\nelse\n" +
				"  printf '# CI and merge-path reading of cybermonklabs/legion, 2026-12-01T00:00:00Z to 2026-12-02T00:00:00Z\\n'\n" +
				"  printf '%s\\n' '" + c.line + "'\nfi\n"
			for name, source := range map[string]string{"python3": python, "gh": windowGitHubStandIn} {
				if err := testexec.WriteFile(filepath.Join(bin, name), []byte(source), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("GITHUB_WORKSPACE", root)
			t.Setenv("WINDOW_PAGES", filepath.Join(root, "pages"))
			t.Setenv("WINDOW_REMAINING", "390")
			m := &proofManifest{Profile: "ci-reading-v18", Reading: &readingInput{End: "2026-12-02T00:00:00Z", Days: 1}}
			status, err := runReading(context.Background(), "proof", m, "", "", scratch, readingOptions{}, &invocation{output: output})
			report, readErr := os.ReadFile(filepath.Join(output, "report.txt"))
			if c.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), c.refusal) {
					t.Fatalf("status %d, error %v; want a refusal naming %q", status, err, c.refusal)
				}
				if !os.IsNotExist(readErr) {
					t.Errorf("report.txt exists after a refused summary: %v", readErr)
				}
				return
			}
			if err != nil || status != 0 {
				t.Fatalf("status %d, %v; want the reading published", status, err)
			}
			if readErr != nil || !strings.Contains(string(report), c.line) {
				t.Errorf("report.txt = %q, %v; want it to hold %q", report, readErr, c.line)
			}
		})
	}
}
