package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestCshapedScriptReadsSendThePagesQueries runs the Job script's live_read and read_issue with the
// real curl against an HTTP server that keeps each request's URI. Today's page's read (stored_or_live)
// carries artifacts=documents&versions=latest at both builds and names the count's form at the head
// alone, wherever the base is read: on the base's side, in the head's place in the calibration, and in
// the head's place in a BB pair; the new page's read and the read with no form narrow nothing. Each
// client line names its read's form, by which the judge pairs and names the sets.
func TestCshapedScriptReadsSendThePagesQueries(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.RequestURI)
		mu.Unlock()
		fmt.Fprint(w, `{"referenced_by_count":7}`)
	}))
	defer server.Close()
	port := server.URL[strings.LastIndexByte(server.URL, ':')+1:]
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := asked
		asked = nil
		return out
	}
	const script = "cshaped/cshaped-v26.sh"
	forms := []string{"stored", "stored_or_live", "noform"}
	head := []string{
		"/api/v1/issues/PRJA-1?referenced_by_count=stored",
		"/api/v1/issues/PRJA-1?artifacts=documents&versions=latest&referenced_by_count=stored_or_live",
		"/api/v1/issues/PRJA-1",
	}
	base := []string{
		"/api/v1/issues/PRJA-1",
		"/api/v1/issues/PRJA-1?artifacts=documents&versions=latest",
		"/api/v1/issues/PRJA-1",
	}
	for _, c := range []struct {
		role, name, headSideBase string
		want                     []string
	}{
		{"record", "h-first-0", "0", head},
		{"record", "b-first-0", "0", base},
		{"record", "h-warmup", "0", head},
		{"record", "b-warmup", "0", base},
		{"rerun", "h-minute", "0", head},
		{"rerun", "b-minute", "0", base},
		{"rerun", "h-minute-4", "1", base},
		{"rerun", "b-minute-4", "1", base},
		{"control", "h-comment-0", "0", head},
		{"control", "b-comment-0", "0", base},
		{"calibration", "h-first-0", "0", base},
		{"calibration", "b-first-0", "0", base},
		{"calibration", "h-warmup", "0", base},
		{"diagnostic", "h-first-0", "0", head},
		{"diagnostic", "b-first-0", "0", base},
	} {
		dir := t.TempDir()
		if err := os.Mkdir(dir+"/tmp", 0o755); err != nil {
			t.Fatal(err)
		}
		body := strings.ReplaceAll(cshapedScriptFunc(t, script, "issue_query")+cshapedScriptFunc(t, script, "live_read"), "/work/", dir+"/")
		for i, form := range forms {
			body += fmt.Sprintf("live_read %s %s first 0 PRJA-1 %s 0 %d\n", c.name, port, form, i)
		}
		out := cshapedScriptRun(t, body, "ROLE="+c.role, "HEAD_SIDE_BASE="+c.headSideBase)
		if got := take(); !slices.Equal(got, c.want) {
			t.Errorf("role %s, server %s, HEAD_SIDE_BASE=%s: forms %v asked for %q, want %q (output %q)", c.role, c.name, c.headSideBase, forms, got, c.want, out)
		}
		f, err := os.Open(dir + "/client-" + c.name + ".tsv")
		if err != nil {
			t.Fatal(err)
		}
		reads, err := cshapedReadClient(f)
		f.Close()
		if err != nil || len(reads) != len(forms) {
			t.Fatalf("role %s, server %s: %d client lines (%v), want %d", c.role, c.name, len(reads), err, len(forms))
		}
		for i, r := range reads {
			if r.Form != forms[i] || r.Issue != "PRJA-1" || r.Status != http.StatusOK || r.Answer != "7" {
				t.Errorf("role %s, server %s: client line %+v, want form %s of PRJA-1 answered 200 with 7", c.role, c.name, r, forms[i])
			}
		}
	}
	dir := t.TempDir()
	if err := os.Mkdir(dir+"/tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(cshapedScriptFunc(t, script, "issue_query")+cshapedScriptFunc(t, script, "read_issue"), "/work/", dir+"/")
	for _, form := range forms {
		body += "read_issue " + port + " " + form + " cs-test PRJA-1\n"
	}
	out := cshapedScriptRun(t, body)
	if got := take(); !slices.Equal(got, head) || !slices.Equal(out, []string{"200 7", "200 7", "200 7"}) {
		t.Errorf("read_issue: forms %v asked for %q and said %q, want %q, each answered 200 7", forms, got, out, head)
	}
}

// cshapedScriptBetween is the text of the Job script from the line from up to the line to.
func cshapedScriptBetween(t *testing.T, from, to string) string {
	t.Helper()
	script, err := os.ReadFile("cshaped/cshaped-v26.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, text, ok := strings.Cut(string(script), "\n"+from+"\n")
	if !ok {
		t.Fatalf("the script has no line %q", from)
	}
	text, _, ok = strings.Cut(text, "\n"+to+"\n")
	if !ok {
		t.Fatalf("the script has no line %q after %q", to, from)
	}
	return from + "\n" + text + "\n"
}

const cshapedRecordVerdicts = "# ---- The verdicts of the sets above; the live sets' are the LIVE- lines that follow."

// cshapedRecordSchedule runs the record's sets beside the live sets as the Job script orders them,
// from its first clone to its verdicts, with every server, database and read stood in for, and
// returns each server start in order with what it was given and its reads counted by form and issue.
func cshapedRecordSchedule(t *testing.T) (starts []string, reads map[string]map[string]int) {
	t.Helper()
	const stubs = `
say() { :; }
fail() { echo "FAILED $*" >> /work/calls.log; exit 1; }
sleep() { :; }
q() { echo 0; }
p() { echo 5; }
curl() { echo 201; }
python3() { :; }
clone() { :; }
route_issues() { :; }
drains() { :; }
serve_day() { :; }
sweep_lease() { :; }
worker_still() { :; }
stored_lines() { echo 0; }
issue_calls() { echo 0; }
reset_trace() { :; }
trace() { :; }
instances() { :; }
set_result() { : > "/work/set-$3.txt"; }
stored_set() { "$1"; }
start_server() {
  until [ "$1" != roster ] || [ -e /work/stub.log ]; do command sleep 0.01; done
  STARTED=$1
  : > "/work/server-$1.log"
  echo "start $1 ${2##*/} ${*:3}" >> /work/calls.log
}
stored_start() { start_server "$@"; }
stored_end() { :; }
stop_server() { :; }
fill_run() { start_server "$@"; : > "/work/locks-$1.txt"; }
fill_times() { T_THREE=240; }
read_issue() {
  echo "read $STARTED $2 $4" >> /work/calls.log
  [[ $3 != *-roster-* ]] || echo 'answered /v1/sessions' >> /work/stub.log
  echo '200 null'
}
FORMS="stored stored_or_live noform" THREE="PRJA-1 PRJB-1 PRJC-1" LAST=PRJC-1 DRY_RUN=0 HEAD_BIN=/work/dispatch-head
DEFAULT_PASSES=2 SWEEP_STOP_AFTER=100
read -ra THREE_LIST <<< "$THREE"
`
	dir := t.TempDir()
	body := stubs + cshapedScriptBetween(t, "clone copy_head cs_stored", cshapedRecordVerdicts)
	out := cshapedScriptRun(t, strings.ReplaceAll(body, "/work/", dir+"/"))
	calls, err := os.ReadFile(dir + "/calls.log")
	if err != nil {
		t.Fatalf("%v (output %q)", err, out)
	}
	reads = map[string]map[string]int{}
	for line := range strings.Lines(string(calls)) {
		f := strings.Fields(line)
		switch f[0] {
		case "start":
			starts = append(starts, strings.Join(f[1:], " "))
			reads[f[1]] = map[string]int{}
		case "read":
			reads[f[1]][f[2]+" "+f[3]]++
		default:
			t.Fatalf("the script stopped: %s(output %q)", line, out)
		}
	}
	return starts, reads
}

// TestCshapedScriptRecordSets holds the record's sets beside the live sets to their servers, order
// and sizes: the new page's first reads with no stored count are one start an issue of the head with
// its count worker off, over the database whose earlier starts left it warm and uncounted, after its
// two other sets and before the fill, each start with the reads its twin over the counts stored has;
// every other start and its reads are what they are without them.
func TestCshapedScriptRecordSets(t *testing.T) {
	t.Parallel()
	starts, reads := cshapedRecordSchedule(t)
	const roster = " ENVOY_URL=http://127.0.0.1:8899 DISPATCH_TEST_ROSTER_UNCACHED=1"
	const uncounted = " DISPATCH_TEST_BACKLINK_WORKER=0"
	forms := []string{"stored", "stored_or_live", "noform"}
	of := func(n int, forms ...string) map[string]int {
		out := map[string]int{}
		for _, form := range forms {
			for _, issue := range cshapedTestIssues {
				out[form+" "+issue] = n
			}
		}
		return out
	}
	type start struct {
		line  string
		reads map[string]int
	}
	var want []start
	for _, form := range forms {
		for _, issue := range cshapedTestIssues {
			want = append(want, start{"first-" + form + "-" + issue + " dispatch-head cs_stored 8821", map[string]int{form + " " + issue: 1}})
		}
	}
	want = append(want,
		start{"warm dispatch-head cs_stored 8823", of(35, forms...)},
		start{"minute dispatch-head cs_stored 8822", of(10, forms...)},
		start{"afterwrite dispatch-head cs_stored 8823", of(5, forms...)},
		start{"roster dispatch-head cs_stored 8824" + roster, of(10, "stored")},
		start{"unfilled-roster dispatch-head cs_unfilled 8825" + roster + uncounted, of(10, "stored")},
		start{"unfilled dispatch-head cs_unfilled 8851" + uncounted, of(10, "stored")},
	)
	for _, issue := range cshapedTestIssues {
		want = append(want, start{"unfilled-first-" + issue + " dispatch-head cs_unfilled 8852" + uncounted, map[string]int{"stored " + issue: 1}})
	}
	want = append(want,
		start{"fill dispatch-head cs_fill 8827", nil},
		start{"control-stored-delay dispatch-stored-delay cs_stored 8831", of(35, "stored")},
		start{"control-fill dispatch-fill-wait cs_ctl_fill 8830", nil},
		start{"control-sweep dispatch-sweep-stop cs_ctl_sweep 8832", nil},
		start{"control-noform-delay dispatch-noform-delay cs_stored 8833", of(35, "noform")},
	)
	lines := make([]string, len(want))
	for i, w := range want {
		lines[i] = w.line
		name, _, _ := strings.Cut(w.line, " ")
		if !maps.Equal(reads[name], w.reads) {
			t.Errorf("start %s reads %v, want %v", name, reads[name], w.reads)
		}
	}
	if !slices.Equal(starts, lines) {
		t.Errorf("the record's starts:\n got %s\nwant %s", strings.Join(starts, "\n     "), strings.Join(lines, "\n     "))
	}
	for _, issue := range cshapedTestIssues {
		if first, twin := reads["unfilled-first-"+issue], reads["first-stored-"+issue]; len(twin) == 0 || !maps.Equal(first, twin) {
			t.Errorf("%s: the first reads with no stored count are %v, and with the counts stored %v", issue, first, twin)
		}
	}
}

// TestCshapedPlanLeavesOutTheRecordsSets holds the drawn plan to the live sets alone: at the check's
// seed each part of the record, the second control and the calibration has m = 30 and is, byte for
// byte, the plan that every run of the check draws, so a set beside the live sets, which the script
// runs in a fixed order, moves no draw.
func TestCshapedPlanLeavesOutTheRecordsSets(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	delays := filepath.Join(dir, "delays.json")
	cshapedWriteJSON(t, delays, cshapedTestDelays())
	for _, c := range []struct{ role, part, sum string }{
		{"record", "a", "2c75fb102d9da4161b3d15fa253897fcc5bbc1a8a99dd1466a4aac134c79aa49"},
		{"record", "b", "8033900aed7a0ccc7c31e3de8729bb14e8f33c432c0ee5a78c8b6616c432ef7f"},
		{"record", "c", "2fd4d128ec802600b0a76f5a446fd07461108da6e812bf6ff61f081c88737538"},
		{"control", "a", "af7a2aa2a212b148f8556085e62e4fe83a633d1ed3a70ca97d3db7a88a2c18d2"},
		{"control", "b", "6a7baaad6a29f7d54b8861d84759a51123b79480b150d6fbd2597118980994e5"},
		{"control", "c", "f99581883d034adbdc112f8dbce5ac8823009905078f7e3ad5f213ad840eaa78"},
		{"calibration", "a", "060784d0e10494d1f0ae25162de0324f02bdfbbe86d2b342d879a4404b126737"},
		{"calibration", "b", "e88fb1837af293a91a072b22c4e2b9319ee7133c42c1a65e0e20f803b936cb2a"},
		{"calibration", "c", "6375fa583c5bd4e0eb4e5c54a79feb0bb264c614db441cf2ec3c7a77c6ffcb46"},
	} {
		args := []string{"-seed", "7290", "-role", c.role, "-issues", strings.Join(cshapedTestIssues, " "), "-forms", strings.Join(cshapedTestForms, " "),
			"-comment-per-start", cshapedCommentOne, "-split", "cshaped/split.json", "-part", c.part, "-out", filepath.Join(dir, c.role+c.part)}
		if c.role == "control" {
			args = append(args, "-delays", delays)
		}
		if err := runCshapedPlan(args); err != nil {
			t.Fatalf("%s part %s: %v", c.role, c.part, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, c.role+c.part))
		if err != nil {
			t.Fatal(err)
		}
		var plan cshapedPlan
		if err := cshapedReadJSON(filepath.Join(dir, c.role+c.part), &plan); err != nil {
			t.Fatal(err)
		}
		if plan.M != 30 {
			t.Errorf("%s part %s: m = %d, want 30", c.role, c.part, plan.M)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != c.sum {
			t.Errorf("%s part %s: the plan's sha256 is %x, want %s", c.role, c.part, sum, c.sum)
		}
	}
}

// TestCshapedScriptUnfilledFirstVerdict runs the Job script's first reads of the new page with no
// stored count, their servers' access lines written by the test, then the script's verdicts of the
// record's sets: an instance passes at a p90 of 200 ms, from neither count source and with no call of
// the count statement; it fails at 201 ms, on another status, and on a live count; and every line of
// the set fails where the set did not run. No comparison with the base enters, and every other set's
// verdict stays.
func TestCshapedScriptUnfilledFirstVerdict(t *testing.T) {
	t.Parallel()
	const script, pieces = "cshaped/cshaped-v26.sh", "frozen/inputs/freeze/shaped/jobs/"
	corpus, err := os.ReadFile(pieces + "corpus.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, percentile, ok := strings.Cut(string(corpus), "\np() {")
	if !ok {
		t.Fatal("corpus.sh defines no p")
	}
	percentile, _, _ = strings.Cut(percentile, "\n")
	fns := "p() {" + percentile + "\n" + cshapedScriptFunc(t, pieces+"copy.sh", "elapsed_src")
	for _, name := range []string{"set_result", "within200", "source_verdict", "trace_verdict", "set_unfilled_first"} {
		fns += cshapedScriptFunc(t, script, name)
	}
	const stubs = `
say() { echo "$*"; }
reset_trace() { :; }
declare -A LINE=([PRJA-1]="200 200 none" [PRJB-1]="201 200 none" [PRJC-1]="20 500 none" [PRJD-1]="20 200 live") CALLS=([PRJD-1]=1)
start_server() {
  local k=${1#unfilled-first-} ms status source
  read -r ms status source <<< "${LINE[$k]}"
  echo "time=x level=INFO msg=\"dispatch: request\" status=$status user_agent=cs-unfilled-first-stored-$k#1 elapsed_ms=$ms count_source=$source roster_wait_ms=1" > "/work/server-$1.log"
}
read_issue() { echo "200 null"; }
stop_server() { :; }
trace() { echo "${CALLS[$k]:-0}" > "/work/trace-$2.calls"; }
FORMS=stored HEAD_BIN=/work/dispatch-head DEFAULT_PASSES=2 logged=2 peak=4 void=
for k in $THREE; do
  for set in first-stored warm-stored minute-stored afterwrite-stored roster-stored; do echo "20 200 stored ua" > "/work/set-$set-$k.all"; done
  for set in unfilled-roster-stored unfilled-stored; do echo "20 200 none ua" > "/work/set-$set-$k.all"; done
done
for f in /work/set-*.all; do echo 20 > "${f%.all}.txt"; done
for set in unfilled-roster-stored unfilled-stored; do echo 0 > "/work/trace-$set.calls"; done
`
	verdicts := cshapedScriptBetween(t, cshapedRecordVerdicts, "fi\nrun_live_sets")
	for _, c := range []struct {
		name, issues, run string
		others            int
		want              []string
	}{
		{"run", "PRJA-1 PRJB-1 PRJC-1 PRJD-1", "set_unfilled_first\n", 4*7*2 + 2, []string{
			"VERDICT unfilled-first-stored-PRJA-1 p90=200 bound=200 pass",
			"VERDICT source unfilled-first-stored-PRJA-1 want=none reads=1 other=0 pass",
			"VERDICT unfilled-first-stored-PRJB-1 p90=201 bound=200 FAIL",
			"VERDICT source unfilled-first-stored-PRJB-1 want=none reads=1 other=0 pass",
			"VERDICT unfilled-first-stored-PRJC-1 p90=- bound=200 FAIL",
			"VERDICT source unfilled-first-stored-PRJC-1 want=none reads=1 other=0 pass",
			"VERDICT unfilled-first-stored-PRJD-1 p90=20 bound=200 pass",
			"VERDICT source unfilled-first-stored-PRJD-1 want=none reads=1 other=1 FAIL",
			"VERDICT trace unfilled-first-stored-PRJA-1 issue-count-statement calls=0 want=0 pass",
			"VERDICT trace unfilled-first-stored-PRJB-1 issue-count-statement calls=0 want=0 pass",
			"VERDICT trace unfilled-first-stored-PRJC-1 issue-count-statement calls=0 want=0 pass",
			"VERDICT trace unfilled-first-stored-PRJD-1 issue-count-statement calls=1 want=0 FAIL",
		}},
		{"not run", "PRJA-1", "", 7*2 + 2, []string{
			"VERDICT unfilled-first-stored-PRJA-1 p90= bound=200 FAIL",
			"VERDICT source unfilled-first-stored-PRJA-1 want=none reads= other=0 FAIL",
			"VERDICT trace unfilled-first-stored-PRJA-1 issue-count-statement calls= want=0 FAIL",
		}},
	} {
		var got []string
		others := 0
		for _, line := range cshapedScriptRun(t, strings.ReplaceAll(fns+stubs+c.run+verdicts, "/work/", t.TempDir()+"/"), "THREE="+c.issues) {
			switch {
			case !strings.HasPrefix(line, "VERDICT ") || strings.HasPrefix(line, "VERDICT fill passes "):
			case strings.Contains(line, " unfilled-first-stored-"):
				got = append(got, line)
			default:
				others++
				if !strings.HasSuffix(line, " pass") {
					t.Errorf("%s: another set's verdict is %q", c.name, line)
				}
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: the set's verdicts\n got %s\nwant %s", c.name, strings.Join(got, "\n     "), strings.Join(c.want, "\n     "))
		}
		if others != c.others {
			t.Errorf("%s: %d verdicts of the other sets, want %d", c.name, others, c.others)
		}
	}
}
