package joblogrefusals

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// recordsOf answers Scan's records for lines, one a line, each as "class credential request
// identity".
func recordsOf(t *testing.T, lines ...string) ([]string, error) {
	t.Helper()
	records, err := Scan(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	shown := make([]string, 0, len(records))
	for _, r := range records {
		shown = append(shown, fmt.Sprintf("%s %s %s %s", r.Class, r.Credential, r.Request, r.Identity))
	}
	return shown, err
}

// stamped puts the time GitHub writes before each line of a log, one tenth of a second apart from
// at, before each line.
func stamped(at string, lines ...string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = fmt.Sprintf("2026-12-28T%s.%07dZ %s", at, i, line)
	}
	return out
}

// One refused answer is one record whatever prints of it the log holds, and its class is decided
// once from all of them: a script's copy of its mark, GitHub's words for it and the mark the mark
// step prints name the same request and are one record, under the mark's class (the mark read the
// answer's headers; the log holds none). A mark of a class this reader does not know yields to the
// class GitHub's words give. A copy that names no request is joined with GitHub's words by the
// words it carries (words=) and with its file mark by its answer number (answer=), so two answers
// with the same words are two records. An error an action prints and the annotation that repeats
// it are one record. Mutant m-R1 (copies joined with GitHub's words by class, the scanner before
// this change): the first case counts primary and secondary, or loses one; fails.
func TestOneRefusedAnswerIsOneRecordWhateverItsPrints(t *testing.T) {
	const id = "1D2C:3B4A:5E6F:7A8B:9C0D"
	const forbidden = "gh: Forbidden (HTTP 403)"
	primaryWords := "gh: API rate limit exceeded for installation ID 7. If you reach out to GitHub Support for help, please include the request ID " +
		id + " and timestamp 2026-12-28 03:00:01 UTC. (HTTP 403)"
	read := runStep("bash .github/scripts/read-runs.sh")
	for _, c := range []struct {
		name        string
		step, marks []string
		want        []string
	}{{
		name:  "a copy of a secondary mark, GitHub's primary words of the same request, and its file mark",
		step:  stamped("03:00:01", "github-rate-refusal class=secondary credential=installation:7 request="+id, primaryWords),
		marks: stamped("03:00:09", "github-rate-refusal class=secondary credential=installation:7 request="+id),
		want:  []string{"secondary installation:7 " + id + " request"},
	}, {
		name:  "a legacy graphql mark naming the request, and GitHub's words",
		step:  stamped("03:00:01", "github-rate-refusal class=graphql credential=installation:7 request="+id, primaryWords),
		marks: stamped("03:00:09", "github-rate-refusal class=graphql credential=installation:7 request="+id),
		want:  []string{"primary installation:7 " + id + " request"},
	}, {
		name:  "a copy that names no request, joined by its words and its answer",
		step:  stamped("03:00:01", "github-rate-refusal class=secondary credential=installation:7 answer=1 words="+forbidden, forbidden),
		marks: stamped("03:00:09", "github-rate-refusal class=secondary credential=installation:7 answer=1 words="+forbidden),
		want:  []string{"secondary installation:7  mark"},
	}, {
		name: "two answers with the same words",
		step: stamped("03:00:01",
			"github-rate-refusal class=secondary credential=installation:7 answer=1 words="+forbidden, forbidden,
			"github-rate-refusal class=secondary credential=installation:7 answer=2 words="+forbidden, forbidden),
		marks: stamped("03:00:09",
			"github-rate-refusal class=secondary credential=installation:7 answer=1 words="+forbidden,
			"github-rate-refusal class=secondary credential=installation:7 answer=2 words="+forbidden),
		want: []string{"secondary installation:7  mark", "secondary installation:7  mark"},
	}, {
		name: "an action's error and the annotation that repeats it",
		step: stamped("03:00:01", "HttpError: API rate limit exceeded for installation ID 7.", "    at /home/runner/work/_actions/x/dist/index.js:1:1",
			"##[error]API rate limit exceeded for installation ID 7."),
		want: []string{"primary installation:7  echo"},
	}} {
		t.Run(c.name, func(t *testing.T) {
			lines := slices.Concat(read, c.step)
			if c.marks != nil {
				lines = slices.Concat(lines, markStep, c.marks)
			}
			got, err := recordsOf(t, lines...)
			if err != nil {
				t.Fatalf("Scan answered %v", err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("records %q, want %q", got, c.want)
			}
		})
	}
}

// Rule (A) decides a mark too, before its class: a mark whose words= quote a 403 whose own message
// is one of GitHub's six documented messages that are no rate limit's is no refusal, as GitHub's own
// print of that answer is, whatever class the mark names (POLL 958a1420: a gh-read.sh before
// #13698's producer marked such an answer secondary by its Retry-After). A mark of a 429 is a
// refusal whatever message it quotes, and a message among gh's prints of a GraphQL answer's errors
// is never the answer's own. Mutants: m-MARKWORDS (rule (A) reads GitHub's prints only, not the
// mark's words=): the file mark alone reads secondary; fails. m-MARKOWN (a mark's words= read whole
// for the message): the GraphQL mark reads no record; fails. m-MARK429 (a mark's message decides no
// refusal on a 429 too): the 429 mark reads no record; fails.
func TestAMarkIsDecidedByRuleAOfTheMessageItQuotes(t *testing.T) {
	const permission = "gh: Resource not accessible by integration (HTTP 403)"
	read := runStep("bash .github/scripts/read-runs.sh")
	for _, c := range []struct {
		name        string
		step, marks []string
		want        []string
	}{{
		name:  "a copy and its file mark quoting a 403 whose own message is a documented message",
		step:  stamped("03:00:01", "github-rate-refusal class=secondary credential=installation:7 answer=1 words="+permission, permission),
		marks: stamped("03:00:09", "github-rate-refusal class=secondary credential=installation:7 answer=1 words="+permission),
	}, {
		name:  "a file mark alone quoting such a 403",
		marks: stamped("03:00:09", "github-rate-refusal class=secondary credential=installation:7 answer=1 words="+permission),
	}, {
		name:  "a file mark quoting a documented message on a 429",
		marks: stamped("03:00:09", "github-rate-refusal class=unclassified credential=installation:7 answer=1 words=gh: Resource not accessible by integration (HTTP 429)"),
		want:  []string{"unclassified installation:7  mark"},
	}, {
		name: "a file mark quoting gh's print of a GraphQL answer's errors",
		marks: stamped("03:00:09", "github-rate-refusal class=primary credential=installation:7 answer=1 "+
			"words=GraphQL: API rate limit already exceeded for user ID 12345., Resource not accessible by integration (repository)"),
		want: []string{"primary installation:7  mark"},
	}} {
		t.Run(c.name, func(t *testing.T) {
			lines := slices.Concat(read, c.step, markStep, c.marks)
			got, err := recordsOf(t, lines...)
			if err != nil {
				t.Fatalf("Scan answered %v", err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("records %q, want %q", got, c.want)
			}
		})
	}
}

// A refusal GitHub's words name is a record whatever happened to the marks: a copy whose mark the
// mark step does not print, a mark step that found no marks file, a copy in a job whose mark step
// never ran, and a script's loss token each leave the records the log holds and answer
// ErrMarksLost beside them, so the census reads the job as unknown, never as clean. Mutant m-R2
// (a copy's raw words dropped where the mark step ran and its mark is missing, the restore rule
// before this change): the first and second cases lose the primary record; fails.
func TestARecognizedRefusalSurvivesLostMarks(t *testing.T) {
	const words = "gh: API rate limit exceeded for installation ID 7. (HTTP 403)"
	read := runStep("bash .github/scripts/read-runs.sh")
	for _, c := range []struct {
		name        string
		step, marks []string
		markStep    bool
		want        []string
	}{{
		name:     "the mark step prints another mark, not this copy's",
		step:     stamped("03:00:01", "github-rate-refusal class=primary credential=installation:7 answer=1 words="+words, words),
		markStep: true,
		marks:    stamped("03:00:09", "github-rate-refusal class=secondary credential=app-key:deploy-app answer=2"),
		want:     []string{"primary installation:7  mark", "secondary app-key:deploy-app  mark"},
	}, {
		name:     "a legacy copy whose mark the mark step does not print",
		step:     stamped("03:00:01", "github-rate-refusal class=primary credential=installation:7", words),
		markStep: true,
		marks:    stamped("03:00:09", "github-rate-refusal class=secondary credential=app-key:deploy-app"),
		want:     []string{"primary installation:7  none", "primary installation:7  line", "secondary app-key:deploy-app  none"},
	}, {
		name:     "the mark step found no marks file",
		step:     stamped("03:00:01", "github-rate-refusal class=primary credential=installation:7 answer=1 words="+words, words),
		markStep: true,
		marks: stamped("03:00:09", "cat: /home/runner/work/_temp/github-rate-refusals: No such file or directory",
			"##[error]Process completed with exit code 1."),
		want: []string{"primary installation:7  mark"},
	}, {
		name: "no mark step ran",
		step: stamped("03:00:01", "github-rate-refusal class=primary credential=installation:7 answer=1 words="+words, words),
		want: []string{"primary installation:7  mark"},
	}, {
		name: "a script's loss token",
		step: stamped("03:00:01", "gh: Forbidden (HTTP 403)", "github-rate-refusal lost=env answer=1"),
		want: []string{"unclassified unknown  line"},
	}} {
		t.Run(c.name, func(t *testing.T) {
			lines := slices.Concat(read, c.step)
			if c.markStep {
				lines = slices.Concat(lines, markStep, c.marks)
			}
			got, err := recordsOf(t, lines...)
			if !errors.Is(err, ErrMarksLost) {
				t.Errorf("Scan answered %v, want ErrMarksLost", err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("records %q, want %q", got, c.want)
			}
		})
	}
}

// refusalCase is one row of testdata/refusal-cases.tsv, the one table of what is a refusal and of
// which class: the line a log shows of an answer and its class there (log_class), and the class
// .github/scripts/gh-read.sh marks for that status, those headers and that message
// (producer_class). "none" is no refusal; "skip" a line no gh-read.sh answer prints; "-" a field
// the answer does not have. A line's "\n" separates the lines of one print (curl -i).
type refusalCase struct {
	name, status, remaining, retryAfter, message, line, logClass, producerClass string
}

func refusalCases(t *testing.T) []refusalCase {
	t.Helper()
	file, err := os.Open("testdata/refusal-cases.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var cases []refusalCase
	lines := bufio.NewScanner(file)
	for n := 1; lines.Scan(); n++ {
		fields := strings.Split(lines.Text(), "\t")
		if len(fields) != 8 {
			t.Fatalf("testdata/refusal-cases.tsv:%d has %d fields, want 8", n, len(fields))
		}
		if n == 1 {
			continue
		}
		cases = append(cases, refusalCase{fields[0], fields[1], fields[2], fields[3], fields[4], fields[5], fields[6], fields[7]})
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("testdata/refusal-cases.tsv holds no case")
	}
	return cases
}

// Each row of the case file scans, as the only refusal-like line of a failed job's step, to the
// record its log_class names, or to none. The order of the one rule: one of GitHub's six documented
// messages that are no rate limit's, as the answer's own message, decides no refusal of a 403
// whatever else the line holds (a 429 stays a refusal); a status other than 403 or 429 decides none;
// remaining 0 decides primary and Retry-After secondary where the log shows them; then the words; a
// 403, a 429, "Too Many Requests" or RATE_LIMITED that names no limit is unclassified, never clean.
// The answer's own message is a REST body's top-level "message", gh's words for a 403 or a 429, or
// the line; never an entry of a GraphQL answer's errors (a JSON errors array, gh api's lines of
// them, gh's "GraphQL: " line), nor GraphQL data, nor a member below a JSON body's top level, of
// one line or of several. Mutants: m-R3a (no unclassified default: "gh: Forbidden (HTTP 403)" scans
// to no record; fails); m-R3b (the permission sentence read after the words: the row that quotes
// rate words scans primary; fails); m-PARITY (limit evidence read before the documented message:
// the 403 whose message is a permission sentence and whose errors name a limit scans primary;
// fails); m-TOPJSON (a one-line JSON body's documented message read anywhere in it: the GraphQL
// answers whose errors or data hold a permission message scan to no record; fails); m-EMBED (a JSON
// object after a script's prefix read whole: graphql_data_quoting_a_permission_message_after_a_prefix
// scans to no record; fails); m-TOPGRAPHQL
// (gh's "GraphQL: " line read as the answer's own message: that form scans to no record; fails);
// m-GHENTRIES (gh api's "gh: " line with no HTTP status read as the answer's own message: the
// permission-first gh api print scans to no record; fails); m-FOLD (gh api's later error lines not
// joined to its first: the permission-first gh api print with the limit's words scans to two
// records; fails); m-FOLDPENDING (gh api's folded print not given its step's status line and
// headers: graphql_403_rate_limited_after_a_forbidden_entry_gh_api_after_its_status scans to two
// records; fails); m-DEPTH (a pretty-printed body's members read whatever their depth: the pretty
// rows scan to no record or to primary; fails); m-DOCUMENT (the prints of one pretty-printed body
// not joined: its nested limit's words scan primary; fails); m-SIX (the SAML message dropped from
// the six: saml_enforcement scans unclassified; fails); m-429 (the documented message read on a 429
// too: the 429 rows scan to no record; fails); m-REPRINT (a refusal a script prints twice in its
// step read as two: one_refusal_printed_twice_in_its_step scans to two records; fails); m-RETRYDATE
// (a Retry-After read only as seconds: retry_after_date_in_the_log, an HTTP date, scans
// unclassified; fails).
func TestEachCaseFileRowScansToItsClass(t *testing.T) {
	for _, c := range refusalCases(t) {
		t.Run(c.name, func(t *testing.T) {
			lines := runStep("bash .github/scripts/publish.sh")
			lines = append(lines, stamped("03:00:01", strings.Split(c.line, `\n`)...)...)
			lines = append(lines, "2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1.")
			got, err := recordsOf(t, lines...)
			if err != nil {
				t.Fatalf("Scan answered %v", err)
			}
			var classes []string
			for _, record := range got {
				classes = append(classes, strings.Fields(record)[0])
			}
			want := []string{c.logClass}
			if c.logClass == "none" {
				want = nil
			}
			if !slices.Equal(classes, want) {
				t.Errorf("%q scans to the classes %q (records %q), want %q", c.line, classes, got, want)
			}
		})
	}
}

// A refusal a script prints twice in its step, on two lines one after the other that differ and
// name the same GitHub URL and status, is one record (one_refusal_printed_twice_in_its_step). Two
// lines alike, or two lines apart, may be two refusals of the same URL (a loop that asks again), so
// they stay two records: one record too many can be seen, one too few cannot. Mutant m-REPRINT (no
// join of a reprint): the first case scans to two records; fails.
func TestARefusalPrintedTwiceInItsStepIsOneRecord(t *testing.T) {
	const url = "https://api.github.com/repos/acme/widgets/deployments?environment=production&per_page=100&page=1"
	refused := "this run refused the move: GET " + url + ": HTTP 403 Forbidden"
	for _, c := range []struct {
		name  string
		lines []string
		want  int
	}{
		{"the refusal and a sentence that repeats it, one after the other", stamped("03:00:01",
			"pin-metadata: refused release.env's release: "+refused,
			"pin-metadata: wrote release.env: "+refused+". The move waits."), 1},
		{"two lines alike, one after the other", stamped("03:00:01", "pin-metadata: "+refused, "pin-metadata: "+refused), 2},
		{"the refusal and its repeat with a line between", stamped("03:00:01",
			"pin-metadata: refused release.env's release: "+refused,
			"pin-metadata: asking again",
			"pin-metadata: wrote release.env: "+refused+". The move waits."), 2},
		{"two URLs, one after the other", stamped("03:00:01",
			"pin-metadata: "+refused,
			"pin-metadata: this run refused the move: GET https://api.github.com/repos/acme/widgets/deployments?environment=staging: HTTP 403 Forbidden"), 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines := slices.Concat(runStep("python3 legion/pin-metadata.py"), c.lines,
				[]string{"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."})
			got, err := recordsOf(t, lines...)
			if err != nil {
				t.Fatalf("Scan answered %v", err)
			}
			if len(got) != c.want {
				t.Errorf("records %q, want %d unclassified", got, c.want)
			}
			for _, r := range got {
				if !strings.HasPrefix(r, Unclassified+" ") {
					t.Errorf("record %q, want unclassified", r)
				}
			}
		})
	}
}

// The plain lines right after gh's line in its step are more of that answer's print, one record,
// whether gh's line names its status (a #20942 review: a raw `gh: Forbidden (HTTP 403)` and then
// `You have exceeded a secondary rate limit`) or not (gh api's print of a GraphQL answer's errors,
// the control: two errors alike after it are folded, not two records). A gh line whose own
// message is one of the six documented messages folds nothing, so rule (A) never takes away a
// refusal printed after it; a second gh line is another answer's. A folded line's URL is no URL of
// the request (round 11's red team: gh's limit line and a support URL after it were one group the
// URL took away), while another host's refusal that names its URL on its own line stays none.
// Mutants: m-FOLDSTATUS (only a gh line with no status folds, as before): the first case scans to
// two records; fails. m-FOLDOWN (a gh line whose own message is documented folds too): the third
// case scans to none; fails. m-HOSTALONE and m-HOSTFOLD: TestOnlyTheLinesOfAnAnswerNameItsHost.
func TestTheLinesAfterGhsLineAreOneRecordWithIt(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"gh's 403 line and the message after it", stamped("03:00:01",
			"gh: Forbidden (HTTP 403)",
			"You have exceeded a secondary rate limit"), []string{Secondary}},
		{"gh api's line with no status and two errors alike after it", stamped("03:00:01",
			"gh: Resource not accessible by integration",
			"API rate limit already exceeded for user ID 12345.",
			"API rate limit already exceeded for user ID 12345."), []string{Primary}},
		{"gh's 403 line whose own message is documented, and a refusal after it", stamped("03:00:01",
			"gh: Resource not accessible by integration (HTTP 403)",
			"You have exceeded a secondary rate limit"), []string{Secondary}},
		{"two gh lines, one after the other", stamped("03:00:01",
			"gh: Forbidden (HTTP 403)",
			"gh: You have exceeded a secondary rate limit (HTTP 403)"), []string{Unclassified, Secondary}},
		{"gh's 403 line and a support URL after it", stamped("03:00:01",
			"gh: API rate limit exceeded for installation ID 4242. (HTTP 403)",
			"See https://docs.example.org/ci/recovery"), []string{Primary}},
		{"another host's refusal, its URL on its line, and a GitHub link after it", stamped("03:00:01",
			"HTTP 403: API rate limit exceeded for installation ID 8. (https://ghe.example.com/api/v3/repos/acme/widgets)",
			"See https://docs.github.com/rest"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines := slices.Concat(runStep("bash .github/scripts/read-runs.sh"), c.lines,
				[]string{"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."})
			got, err := recordsOf(t, lines...)
			if err != nil {
				t.Fatalf("Scan answered %v", err)
			}
			classes := make([]string, len(got))
			for i, r := range got {
				classes[i], _, _ = strings.Cut(r, " ")
			}
			if !slices.Equal(classes, c.want) {
				t.Errorf("records %q, want the classes %q", got, c.want)
			}
		})
	}
}

// A URL names the host of the request whose answer its own line shows. A line that shows nothing
// else of an answer (a script's pointer to its own help) names no host, and a line folded into gh's
// print of an answer, which is more of GitHub's message, names none either, so neither takes a
// refusal away; the request's own URL beside its status or words still does (the control).
// Mutants: m-HOSTALONE (a URL alone on its line names its host): curl's status and headers, then a
// support URL, read as no refusal; fails. m-HOSTFOLD (a folded line names its host): gh's 403 line,
// then a limit's words beside a support URL, read as no refusal; fails.
func TestOnlyTheLinesOfAnAnswerNameItsHost(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"curl's status and headers, then a support URL", stamped("03:00:01",
			"HTTP/2 403",
			"x-ratelimit-remaining: 0",
			"See https://docs.example.org/ci/recovery"), []string{Primary}},
		{"gh's 403 line, then a limit's words beside a support URL", stamped("03:00:01",
			"gh: Forbidden (HTTP 403)",
			"You have exceeded a secondary rate limit; see https://docs.example.org/ci/recovery"), []string{Secondary}},
		{"another host's 429, its URL on its line", stamped("03:00:01",
			"curl: (22) The requested URL returned error: 429 (https://registry.example.com/v2/)"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines := slices.Concat(runStep("bash .github/scripts/read-runs.sh"), c.lines,
				[]string{"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."})
			got, err := recordsOf(t, lines...)
			if err != nil {
				t.Fatalf("Scan answered %v", err)
			}
			classes := make([]string, len(got))
			for i, r := range got {
				classes[i], _, _ = strings.Cut(r, " ")
			}
			if !slices.Equal(classes, c.want) {
				t.Errorf("records %q, want the classes %q", got, c.want)
			}
		})
	}
}

// A mark that names no request, no answer and no words cannot be joined with GitHub's words for the
// same answer, so the two count apart; the mark's record is marked identity none, which the census
// counts apart as the possible over-count. Its copy and its file mark are one record (the same
// line, the i-th copy with the i-th mark), and no mark is lost. Mutant: identity not set (the
// census cannot tell the over-count; fails).
func TestAMarkWithNoIdentityIsARecordTheCensusCountsApart(t *testing.T) {
	const words = "gh: API rate limit exceeded for installation ID 7. (HTTP 403)"
	got, err := recordsOf(t, slices.Concat(runStep("bash .github/scripts/read-runs.sh"),
		stamped("03:00:01", "github-rate-refusal class=primary credential=installation:7", words),
		markStep, stamped("03:00:09", "github-rate-refusal class=primary credential=installation:7"))...)
	if err != nil {
		t.Fatalf("Scan answered %v, want no loss", err)
	}
	if want := []string{"primary installation:7  none", "primary installation:7  line"}; !slices.Equal(got, want) {
		t.Errorf("records %q, want %q", got, want)
	}
}

// Prints are joined into one answer only within one request ID: two blocks of one step, each a 403
// whose x-github-request-id header names its own ID before gh's words, the second's annotation
// repeating the first's words, are two answers and two records, each with its block's ID. A join
// by words or by an echo never crosses two different IDs. Mutant m-RULE4 (the echo join with no
// guard on the IDs): the annotation joins the first block, one record of AB:1:2:3; fails.
func TestPrintsOfTwoRequestIDsAreNeverOneRecord(t *testing.T) {
	records, err := Scan(strings.NewReader(strings.Join(slices.Concat(runStep("bash .github/scripts/read-runs.sh"), stamped("03:00:01",
		"HTTP/2 403", "x-github-request-id: AB:1:2:3", "gh: Forbidden (HTTP 403)",
		"HTTP/2 403", "x-github-request-id: CD:1:2:3", "##[error]gh: Forbidden (HTTP 403)")), "\n") + "\n"))
	if err != nil {
		t.Fatalf("Scan answered %v", err)
	}
	var got []string
	for _, r := range records {
		got = append(got, r.Class+" "+r.Request)
	}
	if want := []string{"unclassified AB:1:2:3", "unclassified CD:1:2:3"}; !slices.Equal(got, want) {
		t.Errorf("records %q, want %q", got, want)
	}
}

// A record whose print names GitHub's request ID is told by that ID (identity request) though no
// other print shares it, as the live control's failed-refusal job expects of its one printed line.
// Mutant m-M4a (identity request only where two prints share an ID): the record is identity line;
// fails.
func TestARecordWhosePrintNamesItsRequestIsToldByIt(t *testing.T) {
	const id = "1440:6B63A:1C5BBB2:51AE5D4:6B284D83"
	got, err := recordsOf(t, slices.Concat(runStep("bash .github/scripts/read-runs.sh"), stamped("03:00:01",
		"gh: API rate limit exceeded for installation ID 4242424242. If you reach out to GitHub Support for help, please include the request ID "+
			id+" and timestamp 2026-12-28 03:00:01 UTC. (HTTP 403)"))...)
	if err != nil {
		t.Fatalf("Scan answered %v", err)
	}
	if want := []string{"primary installation:4242424242 " + id + " request"}; !slices.Equal(got, want) {
		t.Errorf("records %q, want %q", got, want)
	}
}

// Two prints of one step, on lines one after the other and naming no request ID, are one answer
// only where each one's own evidence decides the same class (decide, the rule a group is decided
// by). A read GitHub refused for a permission and the fallback read of another credential GitHub
// refused for a limit print one URL and one status, and are two answers: joined, the pair was
// decided by the permission rule of the first and gave no record at all, so a job that was refused
// read clean (POLL's red team on 7c40dc78, section 4 item 1). A reprint of one answer, whose two
// lines decide one class, is still one record (the second case; the whole reprint rule is
// TestARefusalPrintedTwiceInItsStepIsOneRecord). Mutant m-JOINCLASS (two prints joined whatever
// their own classes are, as before): the first case reads no record; fails.
func TestTwoAnswersOfDifferentClassesAreNeverOneRecord(t *testing.T) {
	const url = "https://api.github.com/repos/acme/widgets"
	for _, c := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"a permission answer and a limit's refusal of one URL", stamped("03:00:01",
			"initial read for "+url+" failed: HTTP 403: Resource not accessible by integration",
			"fallback read for "+url+" failed: HTTP 403: Forbidden. retry-after: 60"),
			[]string{Secondary + " " + UnknownCredential + "  " + IdentityLine}},
		{"one answer printed twice, both lines of one class", stamped("03:00:01",
			"read of "+url+" failed: HTTP 403 Forbidden",
			"wrote the note: read of "+url+" failed: HTTP 403 Forbidden. The step waits."),
			[]string{Unclassified + " " + UnknownCredential + "  " + IdentityEcho}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := recordsOf(t, slices.Concat(runStep("bash .github/scripts/read-runs.sh"), c.lines,
				[]string{"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."})...)
			if err != nil {
				t.Fatalf("Scan answered %v", err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("records %q, want %q", got, c.want)
			}
		})
	}
}

// A failed job whose log holds a permission answer and, on the next line, an independent refusal of
// the same URL is refused, and its refusal is written, although its receipt says "0 whole": a
// receipt counts the marks a step kept, never the refusals a log shows, and a job with a record is
// never clean. Before the class check, the two lines were one group, the group decided no refusal,
// and the job read clean with no line written (POLL's red team on 7c40dc78, section 4 item 1).
// Mutant m-JOINCLASS: the job reads clean and writes no refusal line; fails.
func TestAJobWhoseRefusalFollowsAPermissionDenialIsNeverClean(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const url = "https://api.github.com/repos/acme/widgets"
	jobLog := strings.Join(slices.Concat(runStep("bash .github/scripts/read-runs.sh"), stamped("03:00:01",
		"initial read for "+url+" failed: HTTP 403: Resource not accessible by integration",
		"fallback read for "+url+" failed: HTTP 403: Forbidden. retry-after: 60"),
		[]string{"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."}), "\n") + "\n"
	if _, err := pool.Exec(t.Context(), `insert into ci_job_logs_owed (job_id, repo, run_id, run_attempt, receipt) values
		(84, 'example/widgets', 94, 1, '0 whole')`); err != nil {
		t.Fatal(err)
	}
	var written bytes.Buffer
	registry := metrics.New()
	reader := &Reader{DB: pool, GitHub: &fakeLogs{logs: map[int64]string{84: jobLog}},
		Log: slog.New(slog.NewJSONHandler(&written, nil)), Reads: ReadsCounter(registry)}
	reader.Pass(t.Context())
	var lines []logLine
	for _, line := range logLines(t, &written) {
		if line.Msg == RefusalMsg || line.Msg == UnreadMsg {
			lines = append(lines, logLine{Msg: line.Msg, JobID: line.JobID, Class: line.Class, Credential: line.Credential, Result: line.Result})
		}
	}
	if want := []logLine{{Msg: RefusalMsg, JobID: 84, Class: Secondary, Credential: UnknownCredential}}; !slices.Equal(lines, want) {
		t.Errorf("the reader wrote %+v, want %+v", lines, want)
	}
	counted := string(registry.Text("envoy_dispatch_job_log_reads_total"))
	for _, want := range []string{`result="refused"} 1`, `result="clean"} 0`} {
		if !strings.Contains(counted, want) {
			t.Errorf("the reads counter lacks %s:\n%s", want, counted)
		}
	}
}

// A LIMIT this reader does not fix, written down here so that a reader of its records knows it: a
// client's own status line and another client's refusal of another host on the next line are folded
// into one print (continues), and that print's record counts GitHub's 429. "gh: HTTP 404" before
// the registry's own 429 reads one record, where that line of the registry alone reads none (the
// second case, the control; TestOnlyTheLinesOfAnAnswerNameItsHost holds the host rule). It is an
// over-count of GitHub's refusals, never a refusal dropped (POLL's red team on 7c40dc78, section 4
// item 3). This test pins the bound, and is no rule to keep: a reader that tells an independent
// client's status line from gh's own answer before it folds may change both rows.
func TestALineOfAnotherClientFoldsIntoTheGhLineBeforeIt(t *testing.T) {
	const registry429 = "curl: (22) The requested URL returned error: 429 (https://registry.example.com/v2/)"
	for _, c := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"gh's bare status and the other client's line after it", stamped("03:00:01", "gh: HTTP 404", registry429),
			[]string{Unclassified + " " + UnknownCredential + "  " + IdentityLine}},
		{"the other client's line alone", stamped("03:00:01", registry429), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := recordsOf(t, slices.Concat(runStep("bash .github/scripts/read-runs.sh"), c.lines,
				[]string{"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."})...)
			if err != nil {
				t.Fatalf("Scan answered %v", err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("records %q, want %q", got, c.want)
			}
		})
	}
}

// A LIMIT this reader does not fix, written down here so that a reader of its records knows it: the
// URLs of a line are read as the request's own, and no rule tells a step's own words from GitHub's
// within one line, so a step that appends its help URL to GitHub's diagnostic on that line names
// another host for the answer and its refusal is counted nowhere (POLL's red team on 7c40dc78,
// section 4 item 3). The operator action is the second case: print the step's help on its own line,
// where the reader folds it into GitHub's print and reads the refusal (the control). This test pins
// the bound, and is no rule to keep.
func TestAStepsOwnUrlOnGitHubsLineTakesTheAnswerAway(t *testing.T) {
	const words = "gh: API rate limit exceeded for installation ID 4242. (HTTP 403)"
	const help = "see https://docs.example.org/ci/recovery"
	for _, c := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"the step's help URL on GitHub's own line", stamped("03:00:01", words+" "+help), nil},
		{"the step's help on its own line", stamped("03:00:01", words, help),
			[]string{Primary + " installation:4242  " + IdentityLine}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := recordsOf(t, slices.Concat(runStep("bash .github/scripts/read-runs.sh"), c.lines,
				[]string{"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."})...)
			if err != nil {
				t.Fatalf("Scan answered %v", err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("records %q, want %q", got, c.want)
			}
		})
	}
}
