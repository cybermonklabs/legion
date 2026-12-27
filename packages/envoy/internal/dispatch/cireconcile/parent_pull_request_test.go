package cireconcile

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
)

// A parent's pull request Dispatch keeps under the parent's own repository, read through the fork
// whose commit named it (read_via), is a head of a repository the App is installed on nowhere: the
// pass's mint for it finds no installation, which no later read mends, so the pass gives the head up
// for good (ci_gave_up_sha, beside the ci_read_sha the give-up stamps) and names it at WARN, with no
// request to GitHub at the head in either repository. No webhook of the parent reaches the listener,
// so no stamp that says the webhooks carry the head could be true.
//
// Mutant: the pass reads the head from the repository the row was read through, with that
// repository's token: it then lists the fork's check runs at the head, and the head is no longer
// given up.
func TestACIReconcileGivesUpAParentsHeadWithoutReadingIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	const parent = "acme-upstream/widgets"
	sha := fmt.Sprintf("%040x", 22415)
	h.seedHead(parent, 22415, sha, "open", h.databaseTime(time.Hour))
	if _, err := h.pool.Exec(h.ctx, `update pull_request_heads set read_via = $2 where repo = $1 and number = 22415`, parent, gitHubRepository); err != nil {
		t.Fatalf("read %s#22415 through %s: %v", parent, gitHubRepository, err)
	}
	// The fork's suites at the head name the parent's pull request, whose base is the parent, as
	// GitHub lists a suite of a fork's commit that heads a pull request of its parent.
	suite := checkSuite(900, "completed", "success", otherApp, "2026-11-05T03:01:00Z")
	suite["head_sha"] = sha
	suite["pull_requests"] = []object{{
		"number": 22415,
		"head":   object{"ref": "topic-22415", "sha": sha, "repo": object{"name": rowName, "url": "https://api.github.com/repos/" + gitHubRepository}},
		"base":   object{"ref": "main", "sha": strings.Repeat("b", 40), "repo": object{"name": "widgets", "url": "https://api.github.com/repos/" + parent}},
	}}
	h.github.setCheckSuites(gitHubRepository, sha, suite)
	from := h.github.count()

	h.pass()

	var gaveUp *string
	if err := h.pool.QueryRow(h.ctx, `select ci_gave_up_sha from pull_request_heads where repo = $1 and number = 22415`, parent).Scan(&gaveUp); err != nil {
		t.Fatalf("read the give-up of %s#22415: %v", parent, err)
	}
	if gaveUp == nil || *gaveUp != sha {
		t.Fatalf("%s#22415's ci_gave_up_sha = %v, want its head %s: no later read mends a repository the App is not installed on", parent, gaveUp, sha)
	}
	if read := h.ciReadSHA(parent, 22415); read != sha {
		t.Fatalf("%s#22415's ci_read_sha = %q, want the head the give-up stamps beside ci_gave_up_sha", parent, read)
	}
	for _, request := range h.github.received()[from:] {
		if strings.Contains(request.url, sha) {
			t.Errorf("the pass asked GitHub %s %s, at the parent's head, want no request there in either repository", request.method, request.url)
		}
	}
	var named bool
	for _, line := range h.lines("ci reconcile gave up a head: no later read of it mends its failure") {
		named = named || (line["repository"] == parent && line["pr"] == float64(22415))
	}
	if !named {
		t.Fatalf("no WARN names %s#22415 as given up:\n%s", parent, h.logs.String())
	}
}

// A settle's request for a whole read of a parent's pull request read through a fork (read_via)
// is answered from the fork, whose record the check states settler and the results read take that
// row's CI from: the pass, which gave the parent's head up for good since no installation of the
// parent exists, reads the head whole in the fork with the fork's token, writes the fork's record
// under the parent's pull request number, marks the issue that holds the parent's pull request
// owed once and clears the request, and asks the parent's repository nothing; the give-up stands.
// A request for a head read through a repository the App is not installed on either is dropped,
// named at WARN, and writes no record. The controls are the pass that takes up no given-up head
// and reads each from its row's own repository, under which the request stands and the fork holds
// no record of the head, and the fork's read that marks nothing, under which the issue holds no
// mark after the pass.
func TestACIReconcileAnswersAParentsWholeReadFromItsFork(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	const parent, elsewhere = "acme-upstream/widgets", "acme-elsewhere/widgets"
	read, dropped := fakePull{number: 22416, sha: fmt.Sprintf("%040x", 22416)}, fakePull{number: 22417, sha: fmt.Sprintf("%040x", 22417)}
	for _, row := range []struct {
		pull fakePull
		via  string
	}{{read, gitHubRepository}, {dropped, elsewhere}} {
		h.seedHead(parent, row.pull.number, row.pull.sha, "open", h.databaseTime(time.Hour))
		h.exec(`update pull_request_heads set read_via = $3 where repo = $1 and number = $2`, parent, row.pull.number, row.via)
	}
	h.github.setCheckRuns(gitHubRepository, read.sha, atHead(gitHubRepository, read.sha, checkRun(1, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
	h.pass()
	gaveUp := func(pull fakePull) string {
		t.Helper()
		var sha *string
		if err := h.pool.QueryRow(h.ctx, `select ci_gave_up_sha from pull_request_heads where repo = $1 and number = $2`, parent, pull.number).Scan(&sha); err != nil {
			t.Fatalf("read the give-up of %s#%d: %v", parent, pull.number, err)
		}
		if sha == nil {
			return ""
		}
		return *sha
	}
	if got := gaveUp(read); got != read.sha {
		t.Fatalf("precondition: %s#%d's ci_gave_up_sha = %q, want its head given up before any request", parent, read.number, got)
	}
	issue := h.issueInRepository(parent, read.number)
	if err := deliverystore.RequestCIWholeReads(h.ctx, h.pool, []deliverydata.CIWholeRead{
		{Repo: parent, Number: int(read.number), SHA: read.sha}, {Repo: parent, Number: int(dropped.number), SHA: dropped.sha},
	}); err != nil {
		t.Fatalf("ask whole reads of %s#%d and #%d: %v", parent, read.number, dropped.number, err)
	}
	after := h.lastMark()
	from := h.github.count()

	h.pass()

	forkRuns := "/repos/" + gitHubRepository + "/commits/" + read.sha + "/check-runs"
	if asked := h.github.sincePath(from, forkRuns); len(asked) != 1 {
		t.Fatalf("the pass listed the fork's check runs at %s#%d's head %d times, want once", parent, read.number, len(asked))
	}
	for _, request := range h.github.received()[from:] {
		if strings.Contains(strings.ToLower(request.url), "/repos/"+parent+"/") {
			t.Errorf("the pass asked the parent's repository %s %s, want nothing of it", request.method, request.url)
		}
	}
	record := h.stateAt(gitHubRepository, read.number, read.sha)
	if record == nil || record.Checks["ci"].CheckRunID != 1 {
		t.Fatalf("the fork's record of #%d at %.7s is %+v, want the fork's run 1 of ci", read.number, read.sha, record)
	}
	h.requireMarks(after, map[string]int{issue: 1}, "the fork's whole read of the parent's pull request")
	asked := func(pull fakePull) string {
		t.Helper()
		var sha *string
		if err := h.pool.QueryRow(h.ctx, `select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`, parent, pull.number).Scan(&sha); err != nil {
			t.Fatalf("read the whole-read request of %s#%d: %v", parent, pull.number, err)
		}
		if sha == nil {
			return ""
		}
		return *sha
	}
	if got := asked(read); got != "" {
		t.Fatalf("after the fork's whole read %s#%d's request names %.7s, want it cleared", parent, read.number, got)
	}
	if got := gaveUp(read); got != read.sha {
		t.Fatalf("after the fork's whole read %s#%d's ci_gave_up_sha = %q, want the give-up to stand", parent, read.number, got)
	}
	if got := asked(dropped); got != "" {
		t.Fatalf("%s#%d, read through %s, which the App is not installed on, still asks a whole read at %.7s, want it dropped", parent, dropped.number, elsewhere, got)
	}
	if record := h.stateAt(elsewhere, dropped.number, dropped.sha); record != nil {
		t.Fatalf("%s holds a record of #%d after its refused read: %+v", elsewhere, dropped.number, record)
	}
	var named bool
	for _, line := range h.lines("ci reconcile dropped a whole read through the repository its row was read through: no later read of it mends its failure") {
		named = named || (line["read_via"] == elsewhere && line["pr"] == float64(dropped.number))
	}
	if !named {
		t.Fatalf("no WARN names %s#%d's dropped whole read through %s:\n%s", parent, dropped.number, elsewhere, h.logs.String())
	}
}
