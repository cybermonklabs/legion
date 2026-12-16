package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
)

const trainHead = "0123456789abcdef0123456789abcdef01234567"

func TestScanTrainLinesRefusesEachPlantedKind(t *testing.T) {
	t.Parallel()
	valid := "READY #12 " + trainHead + " 2026-12-08T15:08:03Z\nSTACKED #13 " + trainHead + " 2026-12-08T15:09:00Z\nWITHDRAW #12 2026-12-08T16:00:00Z\n"
	if err := scanTrainLines([]byte(valid)); err != nil {
		t.Fatalf("the allowed forms are refused: %v", err)
	}
	for _, c := range []struct{ line, want string }{
		{"READY #14 " + trainHead + " 2026-12-08T15:10:00Z KEY-7", "an issue key"},
		{"WITHDRAW #14 2026-12-08T15:10:00Z dispatch://", "a Dispatch link"},
		{"STACKED #14 " + trainHead + " 2026-12-08T15:10:00Z reader.example.com", "a hostname"},
		{"READY #14 00000000-0000-4000-8000-000000000000 2026-12-08T15:10:00Z", "a session id"},
		{"READY 14 2026-12-08T15:10:00Z", "is not READY"},
		{"WITHDRAW #14 " + trainHead + " 2026-12-08T15:10:00Z", "is not READY"},
		{"READY #14 " + trainHead + " 2026-12-08 15:10:00", "is not READY"},
	} {
		err := scanTrainLines([]byte(valid + c.line + "\n"))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want a refusal naming %q", c.line, err, c.want)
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

func TestReduceTrainCommentsRefusalSaysWhy(t *testing.T) {
	t.Parallel()
	needPython(t)
	for _, c := range noPublicLineCases {
		raw := noPublicLineComments(t, c.body, c.createdAt)
		want := map[string]string{
			"pull request 0":   `version 23 reads it as line "READY #0 `,
			"no creation time": `version 23 reads it as line "READY #12 ` + trainHead + `"`,
		}[c.name]
		if c.raises {
			// The refusal carries the failure v23 itself raised.
			want = "version 23 cannot read it: " + readV23(t, raw).Raised
		}
		_, err := reduceTrainComments(context.Background(), raw, "KEY-1")
		if err == nil || !strings.Contains(err.Error(), "dispatch://KEY-1/comment/candidate ("+want) {
			t.Errorf("%s: %v, want the reason %q", c.name, err, want)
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

func TestSummaryScanRefusesWhatWouldBeNewInPublic(t *testing.T) {
	t.Parallel()
	source := readingSources["ci-reading-v23"]
	for _, c := range []struct{ line, want string }{
		{"lines read from [citation 14]'s comments", ""},
		{"see https://docs.github.com/ for the budget; ci.yaml and go_legs.py ran", ""},
		{"job `test (${{ matrix.model.id }})` and code-pass.json on runner.private.uk", ""},
		{"a workflow_dispatch: event", ""},
		{"a title naming KEY-7", "an issue key"},
		{"lines read from dispatch://ACME-8297's comments", "a Dispatch link"},
		{"--background-terms-ref <dispatch://…/artifact/<slug>>@<version>", "a Dispatch link"},
		{"see dispatch://projects/legion", "a Dispatch link"},
		{"session 00000000-0000-4000-8000-000000000000", "a session id"},
	} {
		if got := summaryLeak(c.line, source); got != c.want {
			t.Errorf("%q: %q, want %q", c.line, got, c.want)
		}
	}
	// The repository's own check runs over the summary too; outside a checkout, as in Bazel's
	// sandbox, there is no script to run.
	script, err := privateNamesScript(context.Background())
	if err != nil {
		t.Skipf("no check-private-names.sh here: %v", err)
	}
	dir := t.TempDir()
	if err := privateNames(context.Background(), script, dir, []string{"a job on main, 12 runs, docs.github.com"}); err != nil {
		t.Errorf("a plain summary is refused: %v", err)
	}
	// The planted host is built from parts, so the repository's own text names no such host.
	planted := "a job on runner.tail0a1b2c." + strings.Join([]string{"ts", "net"}, ".")
	if err := privateNames(context.Background(), script, dir, []string{planted}); err == nil {
		t.Error("a Tailscale MagicDNS host check-private-names.sh refuses is published")
	}
}

func TestReadingReportChecksEachConcurrentChange(t *testing.T) {
	t.Parallel()
	pin := readingPins["ci-reading-v18"]
	summary := readingSummary{Profile: pin.Profile, Reader: pin, State: "complete", WindowStart: "2026-12-01T00:00:00Z", WindowEnd: "2026-12-08T00:00:00Z",
		Report: []string{"# CI and merge-path reading of cybermonklabs/legion, 2026-12-01T00:00:00Z to 2026-12-08T00:00:00Z"},
		Merges: []windowMerge{{Number: 12, MergedAt: "2026-12-02T00:00:00Z"}}}
	lines, err := readingReport(summary, []byte("#12 KEY-7\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lines, "- #12 dispatch://KEY-7, merged 2026-12-02T00:00:00Z") {
		t.Errorf("report %q names no concurrent change", lines)
	}
	if _, err := readingReport(summary, []byte("#13 KEY-8\n"), nil); err == nil {
		t.Error("a change that did not merge in the window is accepted")
	}
	if _, err := readingReport(summary, []byte("12 KEY-7\n"), nil); err == nil {
		t.Error("a line without #<pull request> <issue key> is accepted")
	}
}

func TestValidateReadingTakesOneMergeRelativeWindow(t *testing.T) {
	t.Parallel()
	manifest := func(profile string, w readingInput) *proofManifest {
		return &proofManifest{Schema: 1, Repository: proofRepository, Profile: profile, Reading: &w,
			Binding: consumerBinding{Consumer: "c", Population: "p"}}
	}
	lines := &boundFile{Path: "train.txt", SHA256: strings.Repeat("a", 64), Bytes: 1}
	for _, c := range []struct {
		name    string
		m       *proofManifest
		refused bool
	}{
		{"end and days", manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00Z", Days: 7}), false},
		{"start and merges", manifest("ci-reading-v18", readingInput{Start: "2026-12-04T05:00:00Z", Merges: 100}), false},
		{"version 23 with train lines", manifest("ci-reading-v23", readingInput{Start: "2026-12-08T15:08:03Z", Merges: 100, TrainLines: lines}), false},
		{"both forms", manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00Z", Days: 7, Merges: 100}), true},
		{"no window", manifest("ci-reading-v18", readingInput{}), true},
		{"a time with fractions", manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00.5Z", Days: 7}), true},
		{"version 18 with train lines", manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00Z", Days: 7, TrainLines: lines}), true},
	} {
		if err := c.m.validate(); (err != nil) != c.refused {
			t.Errorf("%s: %v, refused %v", c.name, err, c.refused)
		}
	}
	m := manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00Z", Days: 7})
	m.Binding.Seeds = []int{1}
	if err := m.validate(); err == nil {
		t.Error("a reading with another binding declaration is accepted")
	}
	for _, c := range []struct {
		name  string
		field string
	}{
		{"moves", `[{"test":"TestMoved","from":"internal/base","to":"internal/head"}]`},
		{"pull_request", `{"number":12,"base_ref":"main"}`},
		{"suites", `[{"suite":"envoy-go","slow":false}]`},
		{"input_exceptions", `[{"reports":["head"],"keys":["migration-base"]}]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := manifest("ci-reading-v23", readingInput{Start: "2026-12-08T15:08:03Z", Merges: 100})
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			raw = append(raw[:len(raw)-1], []byte(`,"`+c.name+`":`+c.field+`}`)...)
			if err := decodeStrict(raw, m); err != nil {
				t.Fatal(err)
			}
			if err := m.validate(); err == nil {
				t.Errorf("a reading with %s is accepted", c.name)
			}
		})
	}
}

func TestReadingFloorsKeepAThird(t *testing.T) {
	t.Parallel()
	for _, f := range []struct {
		budget string
		floor  func(int) int
		charge int
	}{
		// A reader that last saw exactly the floor may still have its 4 calls in flight charged and
		// make one more, each a call, or for GraphQL at most readerQueryPoints points; what is left
		// must stay at or above a third of the limit.
		{"core", readingFloor, readerInFlight + 1},
		{"GraphQL", graphqlFloor, (readerInFlight + 1) * readerQueryPoints},
	} {
		for _, limit := range []int{1000, 1001, 5000, 5001, 10000, 15000} {
			floor := f.floor(limit)
			left := floor - f.charge
			if 3*left < limit || 3*(left-1) >= limit {
				t.Errorf("%s limit %d: floor %d leaves %d at worst, want the least count at or above a third", f.budget, limit, floor, left)
			}
			if floor >= limit {
				t.Errorf("%s limit %d: floor %d leaves the reading nothing", f.budget, limit, floor)
			}
		}
	}
	// A job token whose GraphQL limit is the copy's default floor of 1,000 points still reads.
	if got := graphqlFloor(1000); got != 374 {
		t.Errorf("GraphQL floor for 1,000 points is %d, want 374", got)
	}
}

func TestReadingRefusesMergeInventoryBelowItsGraphQLFloor(t *testing.T) {
	// Not parallel: t.Setenv puts the reader and GitHub stand-ins first on PATH.
	for _, c := range []struct {
		name      string
		remaining string
		limit     time.Duration
		want      string
		pages     string
	}{
		{"reserve reached", "374", 0, "floor of 374", "2"},
		{"reserve crossed", "373", 0, "floor of 374", "2"},
		{"budget available", "390", 0, "", "3"},
		// The limit runs on the test's clock, which fires once the first page has started; an hour of
		// wall clock would never end the reading, so a limit that ignored that clock fails the case.
		{"reading limit during inventory", "block", time.Hour, "time limit", "1"},
		// The limit's stop is still waiting for the call when the caller's context ends: the reading
		// still names its own limit, which ended the page first.
		{"caller context ends during the limit stop", "late", time.Hour, "time limit", "1"},
		{"failed first half of a split slice", "split", 0, "gh api graphql", "2"},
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
			if err := os.WriteFile(filepath.Join(scanner, "check-private-names.sh"), []byte("exit 0\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			python := `#!/bin/sh
if [ "$2" = -c ]; then
  printf '3.14.0\n'
else
  printf '# CI and merge-path reading of cybermonklabs/legion, 2026-12-01T00:00:00Z to 2026-12-02T00:00:00Z\n'
fi
`
			gh := `#!/bin/sh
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
  if [ "$WINDOW_REMAINING" = block ] || [ "$WINDOW_REMAINING" = late ]; then
    # A child of the call, as legion gh's helpers are, blocked on a FIFO nothing writes.
    cat "$WINDOW_FIFO" >/dev/null 2>&1 &
    printf %s "$!" > "$WINDOW_CALL_CHILD"
    if [ "$WINDOW_REMAINING" = late ]; then
      # The stop's SIGTERM says so on one FIFO, and the call exits only once the test has ended the
      # caller's context and closed its end of the other, which the trap opens before it says so.
      # The trap is set after the fork: a child forked under it could take the SIGTERM into a copy
      # of the trap, which would answer the test in the call's place.
      trap 'exec 3<"$WINDOW_RELEASE"; printf x > "$WINDOW_TERMED"; cat <&3 >/dev/null; exit 1' TERM
    fi
    # The page has started, its child runs and its trap is set: the test fires the limit now.
    printf x > "$WINDOW_STARTED"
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
			for name, source := range map[string]string{"python3": python, "gh": gh} {
				if err := testexec.WriteFile(filepath.Join(bin, name), []byte(source), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			pages, fifo, child := filepath.Join(root, "pages"), filepath.Join(root, "inventory.fifo"), filepath.Join(root, "call-child.pid")
			started, termed, release := filepath.Join(root, "started.fifo"), filepath.Join(root, "termed.fifo"), filepath.Join(root, "release.fifo")
			// Nothing ever writes the first FIFO, so a blocked page ends only when its context is cancelled.
			for _, name := range []string{fifo, started, termed, release} {
				if err := syscall.Mkfifo(name, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("GITHUB_WORKSPACE", root)
			t.Setenv("WINDOW_PAGES", pages)
			t.Setenv("WINDOW_REMAINING", c.remaining)
			t.Setenv("WINDOW_FIFO", fifo)
			t.Setenv("WINDOW_CALL_CHILD", child)
			t.Setenv("WINDOW_TERMED", termed)
			t.Setenv("WINDOW_RELEASE", release)
			t.Setenv("WINDOW_STARTED", started)
			m := &proofManifest{Profile: "ci-reading-v18", Reading: &readingInput{End: "2026-12-02T00:00:00Z", Days: 1}}
			r := &invocation{output: output}
			// The backstop ends a page the reading limit never cancels, shortly before the test
			// binary's own deadline. Which context ended the reading is the cause its error names,
			// not the time it took: a loaded machine slows every step.
			ctx, cancel := context.WithDeadline(context.Background(), testDeadline(t).Add(-30*time.Second))
			defer cancel()
			// The limit runs on this clock, which fires once the inventory's first page has started:
			// the reader, the private-names check and the budget read before it take what they take.
			fire := make(chan time.Time)
			o := readingOptions{limit: c.limit}
			if c.limit > 0 {
				o.after = func(time.Duration) <-chan time.Time { return fire }
			}
			// Each FIFO the test waits on, or lets the call wait on, is open read-write before the
			// reading starts, so no open waits: the fake gh's byte ends a read, and a close ends a
			// read that byte never reaches, when the reading ends without starting the page or without
			// sending the trap its SIGTERM.
			ends := map[string]*os.File{}
			for _, name := range []string{started, termed, release} {
				f, err := os.OpenFile(name, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				ends[name] = f
			}
			released := make(chan struct{})
			go func() {
				defer close(released)
				if c.limit == 0 {
					return
				}
				byte1 := make([]byte, 1)
				// The page has started, its child runs and its trap is set: the limit fires.
				if _, err := ends[started].Read(byte1); err != nil {
					return
				}
				close(fire)
				if c.remaining != "late" {
					return
				}
				// The call's trap has its SIGTERM: the caller's context ends while the stop waits,
				// and then this end's close is the end of the input the trap reads, so the call exits.
				if _, err := ends[termed].Read(byte1); err != nil {
					return
				}
				cancel()
				ends[release].Close()
			}()
			status, err := runReading(ctx, "proof", m, "", "", scratch, o, r)
			for _, f := range ends {
				f.Close()
			}
			<-released
			summary := filepath.Join(output, "reading.json")
			report := filepath.Join(output, "report.txt")
			if c.want != "" {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("status %d, error %v; want a merge-inventory failure naming %q", status, err, c.want)
				}
				for _, name := range []string{summary, report} {
					if _, err := os.Stat(name); !os.IsNotExist(err) {
						t.Errorf("%s exists after an incomplete merge inventory: %v", filepath.Base(name), err)
					}
				}
			} else {
				if err != nil || status != 0 {
					t.Fatalf("available budget: status %d, %v", status, err)
				}
				for _, name := range []string{summary, report} {
					if content, err := os.ReadFile(name); err != nil || len(content) == 0 {
						t.Errorf("%s: %v, %d bytes", filepath.Base(name), err, len(content))
					}
				}
			}
			if content, err := os.ReadFile(pages); err != nil || string(content) != c.pages {
				t.Errorf("merge inventory requested %q pages, %v; want %s", content, err, c.pages)
			}
			if c.remaining == "block" || c.remaining == "late" {
				raw, err := os.ReadFile(child)
				if err != nil {
					t.Fatal(err)
				}
				pid, err := strconv.Atoi(string(raw))
				if err != nil {
					t.Fatal(err)
				}
				if processLive(t, pid) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Errorf("the inventory call's child %d still runs after the reading's limit ended the reading", pid)
				}
			}
		})
	}
}

// lazyReaperEnv runs this test as the helper of TestStopGroupLeavesAGroupOfZombiesToTheirReaper:
// it names the directory the helper writes its group's leader and child pids in.
const lazyReaperEnv = "CI_TEST_RESULTS_LAZY_REAPER"

// prSetChildSubreaper is prctl's PR_SET_CHILD_SUBREAPER (linux/prctl.h).
const prSetChildSubreaper = 36

// A stopped group whose every member has exited is stopped, even while the members wait for a
// reaper outside the reading: an orphaned member's parent is then the nearest subreaper, such as
// systemd --user, and a loaded one reaps it seconds later. The helper here is that reaper, and it
// never reaps.
func TestStopGroupLeavesAGroupOfZombiesToTheirReaper(t *testing.T) {
	if dir := os.Getenv(lazyReaperEnv); dir != "" {
		if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); errno != 0 {
			t.Fatalf("prctl(PR_SET_CHILD_SUBREAPER): %v", errno)
		}
		// A call and its child, as a merge-inventory page and a legion gh helper: the child
		// blocks on a FIFO nothing writes, and the stop's SIGTERM ends both.
		cmd := exec.Command("/bin/sh", "-c", `cat "$1" >/dev/null 2>&1 & printf %s "$!" > "$2"; wait`, "sh",
			filepath.Join(dir, "child.fifo"), filepath.Join(dir, "child.pid.part"))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "leader.pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
			t.Fatal(err)
		}
		// This process reaps nothing: neither the call it started nor the child the call's exit
		// hands it. The test kills it.
		time.Sleep(10 * time.Minute)
		return
	}
	// Not parallel: the helper is a process of this test's own binary.
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "child.fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(os.Args[0], "-test.run=^TestStopGroupLeavesAGroupOfZombiesToTheirReaper$")
	// Under Bazel, TESTBRIDGE_TEST_ONLY (--test_filter) would replace the helper's -test.run, and
	// rules_go would run the helper as a child of a wrapper that writes XML_OUTPUT_FILE, the
	// outer test's report; GO_TEST_WRAP=0 runs the helper itself.
	helper.Env = []string{lazyReaperEnv + "=" + dir, "GO_TEST_WRAP=0"}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TESTBRIDGE_TEST_ONLY=") && !strings.HasPrefix(kv, "XML_OUTPUT_FILE=") && !strings.HasPrefix(kv, "GO_TEST_WRAP=") {
			helper.Env = append(helper.Env, kv)
		}
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Its exit hands the zombies to a reaper that reaps.
		_ = helper.Process.Kill()
		_ = helper.Wait()
	})
	// A loaded machine slows every step here, so each wait runs until shortly before the test
	// binary's own deadline and the row reads what happened, not how long it took.
	end := testDeadline(t).Add(-30 * time.Second)
	var leader, child int
	for ; leader == 0 || child == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the helper wrote no leader and child pid by %s", end.Format(time.RFC3339))
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "leader.pid")); err == nil {
			leader, _ = strconv.Atoi(string(raw))
		}
		// The shell writes the child's pid after it starts the child, so a file there names it whole
		// once the write has ended: the read takes it only when the shell has gone on to wait.
		if raw, err := os.ReadFile(filepath.Join(dir, "child.pid.part")); err == nil && len(raw) > 0 {
			child, _ = strconv.Atoi(string(raw))
		}
	}
	// The stop's SIGTERM, then its wait. A wait for no member at all never ends here, since this
	// helper never reaps; a wait for no member still running ends once the members have exited,
	// however long the machine's load makes that.
	if err := syscall.Kill(-leader, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if wait := time.Until(end); !groupGone(-leader, wait) {
		t.Fatalf("the stop still waits %v after its SIGTERM, for a group whose members have exited: it waits for their reaper, not for them", wait.Round(time.Second))
	}
	// The control: the group is still there, held as zombies, so the stop did not wait for a reap.
	if errors.Is(syscall.Kill(-leader, 0), syscall.ESRCH) {
		t.Fatalf("group %d is gone, so this row's reaper reaped it and the row proves nothing", leader)
	}
	for _, pid := range []int{leader, child} {
		if processLive(t, pid) {
			t.Errorf("process %d of the stopped group still runs", pid)
		}
	}
}

// testStart is when this test binary started.
var testStart = time.Now()

// testDeadline is when the test binary ends: its -test.timeout, else Bazel's TEST_TIMEOUT counted
// from the binary's start, else ten minutes from now.
func testDeadline(t *testing.T) time.Time {
	if deadline, ok := t.Deadline(); ok {
		return deadline
	}
	if seconds, err := strconv.Atoi(os.Getenv("TEST_TIMEOUT")); err == nil && seconds > 0 {
		return testStart.Add(time.Duration(seconds) * time.Second)
	}
	return time.Now().Add(10 * time.Minute)
}

func TestReadingOptionsRefuseWhatTheProfileDoesNotTake(t *testing.T) {
	t.Parallel()
	reading := readingOptions{limit: 340 * time.Minute}
	for _, c := range []struct {
		mode, profile string
		o             readingOptions
		want          string
	}{
		{"proof", "kept-go-v9", reading, "no other profile takes it"},
		{"proof", "race-api-976", reading, "no other profile takes it"},
		{"proof", "same-suite-v1", reading, "no other profile takes it"},
		{"proof", "runs-recorded-v1", reading, "no other profile takes it"},
		{"proof", "ci-reading-v23", readingOptions{}, "needs --reading-limit"},
		{"proof", "ci-reading-v18", reading, ""},
		{"proof", "kept-go-v9", readingOptions{}, ""},
		{"proof", "race-api-976", readingOptions{}, ""},
		{"proof", "same-suite-v1", readingOptions{}, ""},
		{"proof", "runs-recorded-v1", readingOptions{}, ""},
		{"diagnose", "ci-reading-v23", readingOptions{cacheDir: "cache"}, "only record takes --cache-dir"},
		{"record", "kept-go-v9", readingOptions{}, "record runs only a reading profile"},
		{"record", "ci-reading-v23", readingOptions{cacheDir: "cache"}, ""},
	} {
		err := c.o.refuse(c.mode, c.profile)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s %s %+v: %v, want %q", c.mode, c.profile, c.o, err, c.want)
		}
	}
}

// processLive says whether pid names a process that has not exited; a zombie has.
func processLive(t *testing.T, pid int) bool {
	t.Helper()
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z" && fields[0] != "X"
}

func TestStoppedReadingLeavesNoCallRunning(t *testing.T) {
	// Not parallel: t.Setenv puts the reader stand-in first on PATH.
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	const clock = "2026-12-13T07:00:00Z"
	session := filepath.Join(root, "session.jsonl")
	recorded := `{"tool":"clock","now":"` + clock + `","occurrence":0,"exit":0}` + "\n" + `{"tool":"gh","argv":["api","rate_limit"],"occurrence":0,"exit":0}` + "\n"
	if err := os.WriteFile(session, []byte(recorded), 0o600); err != nil {
		t.Fatal(err)
	}
	ready, release, hold, done := filepath.Join(root, "ready"), filepath.Join(root, "release"), filepath.Join(root, "hold"), filepath.Join(root, "done")
	for _, fifo := range []string{ready, release, hold, done} {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pidFile := filepath.Join(root, "call.pid")
	// The stand-in reader starts one gh call, then waits on a FIFO nothing writes until it is
	// stopped. The call holds its release FIFO open, says it is ready, and once released appends a
	// line to the session, what a call of a stopped recording writes after the reading returned,
	// and says it did.
	call := `#!/bin/sh
printf %s "$$" > "$CALL_PID"
exec 3<>"$CALL_RELEASE"
printf ready > "$CALL_READY"
read line <&3
printf 'late\n' >> "$CALL_SESSION"
printf done > "$CALL_DONE"
`
	python := `#!/bin/sh
"$CALL" </dev/null >/dev/null 2>&1 &
exec cat "$READER_HOLD"
`
	callPath := filepath.Join(root, "call")
	for name, source := range map[string]string{callPath: call, filepath.Join(bin, "python3"): python} {
		if err := testexec.WriteFile(name, []byte(source), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	env := append(os.Environ(), "CALL="+callPath, "CALL_PID="+pidFile, "CALL_RELEASE="+release, "CALL_READY="+ready,
		"CALL_SESSION="+session, "CALL_DONE="+done, "READER_HOLD="+hold)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, _, err := runScript(ctx, filepath.Join(root, "reading"), filepath.Join(root, "cache"), "", []byte("# stand-in\n"), nil, nil, env, nil)
		returned <- err
	}()
	isReady := make(chan error, 1)
	go func() {
		_, err := os.ReadFile(ready)
		isReady <- err
	}()
	select {
	case err := <-isReady:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-returned:
		t.Fatalf("the reading returned before its call was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the stand-in call never said it was ready")
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if processLive(t, pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	cancel() // the reading's stop, as its time limit or the command's signal ends it
	select {
	case <-returned:
	// The stop's own bound: the grace before its SIGKILL and the wait after it.
	case <-time.After(2*readingStopGrace + 10*time.Second):
		t.Fatal("the stopped reading did not return")
	}
	if processLive(t, pid) {
		t.Errorf("gh call %d still runs after the stopped reading returned", pid)
	}
	switch f, err := os.OpenFile(release, os.O_WRONLY|syscall.O_NONBLOCK, 0); {
	case errors.Is(err, syscall.ENXIO):
		// No process holds the call's release open: nothing of the reading is left to write.
	case err != nil:
		t.Fatal(err)
	default:
		_, err := f.WriteString("go\n")
		f.Close()
		if err == nil {
			appended := make(chan error, 1)
			go func() {
				_, err := os.ReadFile(done)
				appended <- err
			}()
			select {
			case err = <-appended:
			case <-time.After(10 * time.Second):
				err = errors.New("the released call never said it appended")
			}
		}
		t.Errorf("a call of the stopped reading was still waiting after it returned, and was released to write to its session (%v)", err)
	}
	if got, err := sessionClock(session); err != nil || got != clock {
		t.Errorf("the stopped recording's clock is %q, %v; want %s", got, err, clock)
	}
	if _, _, err := indexSession(session, filepath.Join(root, "index")); err != nil {
		t.Errorf("the stopped recording no longer resumes: %v", err)
	}
}

func TestRecordLeavesOutACallTheStopInterrupted(t *testing.T) {
	// Not parallel: t.Setenv names the recording the call writes to.
	root := t.TempDir()
	session, state := filepath.Join(root, "session.jsonl"), filepath.Join(root, "state")
	const recorded = `{"tool":"clock","now":"2026-12-13T07:00:00Z","occurrence":0,"exit":0}` + "\n"
	if err := os.WriteFile(session, []byte(recorded), 0o600); err != nil {
		t.Fatal(err)
	}
	ready, hold := filepath.Join(root, "ready"), filepath.Join(root, "hold")
	for _, fifo := range []string{ready, hold} {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pidFile, gh := filepath.Join(root, "gh.pid"), filepath.Join(root, "gh")
	// The real gh stand-in waits on a FIFO nothing writes until a SIGTERM, then ends with 143, as
	// legion gh does once it has stopped what it started.
	stand := `#!/bin/sh
trap 'kill $!; exit 143' TERM
printf %s "$$" > "$GH_PID"
cat "$GH_HOLD" >/dev/null 2>&1 &
printf ready > "$GH_READY"
wait $!
`
	if err := testexec.WriteFile(gh, []byte(stand), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CI_READING_RECORDING", session)
	t.Setenv("CI_READING_RECORD_STATE", state)
	t.Setenv("CI_READING_REAL_GH", gh)
	t.Setenv("CI_READING_REAL_PATH", os.Getenv("PATH"))
	t.Setenv("GH_PID", pidFile)
	t.Setenv("GH_HOLD", hold)
	t.Setenv("GH_READY", ready)
	argv := []string{"api", "rate_limit"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type answer struct {
		status int
		err    error
	}
	returned := make(chan answer, 1)
	go func() {
		status, err := command(ctx, append([]string{"record-call", "gh"}, argv...))
		returned <- answer{status, err}
	}()
	isReady := make(chan error, 1)
	go func() {
		_, err := os.ReadFile(ready)
		isReady <- err
	}()
	select {
	case err := <-isReady:
		if err != nil {
			t.Fatal(err)
		}
	case a := <-returned:
		t.Fatalf("record-call returned %d, %v before its gh call was ready", a.status, a.err)
	case <-time.After(10 * time.Second):
		t.Fatal("the gh stand-in never said it was ready")
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if processLive(t, pid) {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	})

	// The reading's stop: its group's SIGTERM ends record-call's context (main's signal handler)
	// and reaches the gh call too.
	cancel()
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Fatal(err)
	}
	select {
	case a := <-returned:
		if a.status == 0 || a.err != nil {
			t.Errorf("record-call answered %d, %v; want a nonzero status", a.status, a.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("record-call did not end after the stop")
	}
	if content, err := os.ReadFile(session); err != nil || string(content) != recorded {
		t.Errorf("the session after the interrupted call is %q, %v; want it unchanged", content, err)
	}
	if _, err := os.Stat(filepath.Join(state, callKey("gh", argv)+".next")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the interrupted call took an occurrence: %v", err)
	}
}

func TestRecordLeavesOutACallThatFailsOnceTheStopIsMarked(t *testing.T) {
	// Not parallel: t.Setenv names the recording the call writes to.
	root := t.TempDir()
	session, state, gh := filepath.Join(root, "session.jsonl"), filepath.Join(root, "state"), filepath.Join(root, "gh")
	const recorded = `{"tool":"clock","now":"2026-12-13T07:00:00Z","occurrence":0,"exit":0}` + "\n"
	if err := os.WriteFile(session, []byte(recorded), 0o600); err != nil {
		t.Fatal(err)
	}
	// The real gh stand-in ends at once with 143, as legion gh does when the group's SIGTERM
	// reaches it before record-call's own signal handler has ended record-call's context.
	if err := testexec.WriteFile(gh, []byte("#!/bin/sh\nexit 143\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CI_READING_RECORDING", session)
	t.Setenv("CI_READING_RECORD_STATE", state)
	t.Setenv("CI_READING_REAL_GH", gh)
	t.Setenv("CI_READING_REAL_PATH", os.Getenv("PATH"))
	// The reading's stop marks the recording stopped before it signals the group.
	if err := setStopped(state, true); err != nil {
		t.Fatal(err)
	}
	argv := []string{"api", "rate_limit"}
	status, err := command(context.Background(), append([]string{"record-call", "gh"}, argv...))
	if status == 0 || err != nil {
		t.Errorf("record-call answered %d, %v; want a nonzero status", status, err)
	}
	if content, err := os.ReadFile(session); err != nil || string(content) != recorded {
		t.Errorf("the session after a call that failed once the stop was marked is %q, %v; want it unchanged", content, err)
	}
	if _, err := os.Stat(filepath.Join(state, callKey("gh", argv)+".next")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the call that failed once the stop was marked took an occurrence: %v", err)
	}
}

func TestProofReadingLeavesAnInheritedRecordingStateUntouched(t *testing.T) {
	// Not parallel: t.Setenv puts the reader and GitHub stand-ins first on PATH and hands the
	// reading the state directory of a recording it does not own.
	root := t.TempDir()
	bin, state := filepath.Join(root, "bin"), filepath.Join(root, "record-state")
	scratch, output := filepath.Join(root, "scratch"), filepath.Join(root, "output")
	scanner := filepath.Join(root, ".github", "scripts")
	for _, dir := range []string{bin, state, scratch, output, scanner} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(scanner, "check-private-names.sh"), []byte("exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	python := `#!/bin/sh
if [ "$2" = -c ]; then
  printf '3.14.0\n'
else
  printf '# CI and merge-path reading of cybermonklabs/legion, 2026-12-01T00:00:00Z to 2026-12-02T00:00:00Z\n'
fi
`
	// The job token's limits, then one merge-inventory page with the budget well above the floor.
	gh := `#!/bin/sh
case "$1 $2 $4" in
  'api rate_limit .resources.core.limit, .resources.graphql.limit') printf '15000\n1000\n' ;;
  'api rate_limit .resources.graphql.remaining') printf '1000\n' ;;
  'api graphql '*) printf '{"data":{"rateLimit":{"remaining":999,"cost":1},"search":{"issueCount":1,"pageInfo":{"hasNextPage":false,"endCursor":"page1"},"nodes":[{"number":7,"mergedAt":"2026-12-01T00:00:01Z","baseRefName":"main"}]}}}\n' ;;
  *) exit 2 ;;
esac
`
	for name, source := range map[string]string{"python3": python, "gh": gh} {
		if err := testexec.WriteFile(filepath.Join(bin, name), []byte(source), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GITHUB_WORKSPACE", root)
	t.Setenv("CI_READING_RECORD_STATE", state)
	m := &proofManifest{Profile: "ci-reading-v18", Reading: &readingInput{End: "2026-12-02T00:00:00Z", Days: 1}}
	status, err := runReading(context.Background(), "proof", m, "", "", scratch, readingOptions{}, &invocation{output: output})
	entries, readErr := os.ReadDir(state)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 0 {
		t.Errorf("the proof reading wrote %q into the recording state it inherited; want no lock and no mark", names)
	}
	if err != nil || status != 0 {
		t.Fatalf("the proof reading under an inherited recording state: status %d, %v", status, err)
	}
	raw, err := os.ReadFile(filepath.Join(output, "reading.json"))
	if err != nil {
		t.Fatal(err)
	}
	var summary readingSummary
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatal(err)
	}
	if want := []windowMerge{{Number: 7, MergedAt: "2026-12-01T00:00:01Z"}}; !slices.Equal(summary.Merges, want) {
		t.Errorf("the reading's merges into main are %+v; want %+v", summary.Merges, want)
	}
}
