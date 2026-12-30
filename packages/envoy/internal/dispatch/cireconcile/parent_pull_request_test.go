package cireconcile

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{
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

// A whole-read request of an installed parent's pull request whose head is the fork's commit, a
// row Dispatch keeps under the parent with the fork as its head's repository (head_repo), no
// read_via, and a CI repair that names the fork alone at this head and pull request
// (ci_fork_repair only_fork: a row known only from the fork's commit read-through, as main kept it
// under the fork), is answered from the fork, as main's worker answered it when it kept that row
// under the fork: the pass lists the fork's check runs and check suites at the head with the
// fork's token, writes the fork's record under the parent's pull request number, marks the issue
// that holds the parent's pull request owed once, clears the request under the row's key, and asks
// the parent's repository nothing at the head. The control is the parent's own whole read, a row
// whose head_repo is the parent: the pass lists the parent's check runs at its head and never the
// fork's, writes the parent's record and clears its request. A row without that repair is read
// under the parent, as main read it (TestACIReconcileCompletesAnInstalledParentsPartialRecordUnderItsKey).
//
// Mutant: the pass takes the repository of a whole read from read_via alone, so it lists the
// parent at the fork's head and the fork holds no record of it (M-WholeReadViaReadViaAlone).
func TestACIReconcileAnswersAnInstalledParentsWholeReadFromItsFork(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	const parent, parentID = "acme-upstream/widgets", 4343
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.github.setRepository(parent, parent, parentID)
	forked, own := fakePull{number: 22418, sha: fmt.Sprintf("%040x", 22418)}, fakePull{number: 22419, sha: fmt.Sprintf("%040x", 22419)}
	for _, row := range []struct {
		pull     fakePull
		headRepo string
		headID   int64
		onlyFork bool
	}{{forked, gitHubRepository, repositoryID, true}, {own, parent, parentID, false}} {
		h.seedHead(parent, row.pull.number, row.pull.sha, "open", h.databaseTime(time.Hour))
		h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4 where repo = $1 and number = $2`, parent, row.pull.number, row.headRepo, row.headID)
		if row.onlyFork {
			// storedCIForkRepair keys the fork lowercased; the pass reads GitHub and the record
			// under the row's head_repo, GitHub's spelling.
			h.exec(`update pull_request_heads set pull_request_id = $3,
					ci_fork_repair = jsonb_build_object('repo', lower($4), 'sha', head_sha, 'pull_id', $3::bigint, 'only_fork', true)
				where repo = $1 and number = $2`, parent, row.pull.number, row.pull.number, row.headRepo)
		}
	}
	h.github.setCheckRuns(gitHubRepository, forked.sha, atHead(gitHubRepository, forked.sha, checkRun(1, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
	h.github.setCheckRuns(parent, own.sha, atHead(parent, own.sha, checkRun(2, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
	issue := h.issueInRepository(parent, forked.number)
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{
		{Repo: parent, Number: int(forked.number), SHA: forked.sha}, {Repo: parent, Number: int(own.number), SHA: own.sha},
	}); err != nil {
		t.Fatalf("ask whole reads of %s#%d and #%d: %v", parent, forked.number, own.number, err)
	}
	after := h.lastMark()
	from := h.github.count()

	h.pass()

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
	if listed := h.github.sincePath(from, "/repos/"+parent+"/commits/"+own.sha+"/check-runs"); len(listed) != 1 {
		t.Fatalf("control: the pass listed the parent's check runs at its own head %d times, want once", len(listed))
	}
	if listed := h.github.sincePath(from, "/repos/"+gitHubRepository+"/commits/"+own.sha+"/check-runs"); len(listed) != 0 {
		t.Fatalf("control: the pass listed the fork's check runs at the parent's own head %d times, want none", len(listed))
	}
	if record := h.stateAt(parent, own.number, own.sha); record == nil || record.Checks["ci"].CheckRunID != 2 {
		t.Fatalf("control: the parent's record of #%d at %.7s is %+v, want the parent's run 2 of ci", own.number, own.sha, record)
	}
	if got := asked(own); got != "" {
		t.Fatalf("control: after the parent's own whole read %s#%d's request names %.7s, want it cleared", parent, own.number, got)
	}

	for _, listing := range []string{"check-runs", "check-suites"} {
		path := "/repos/" + gitHubRepository + "/commits/" + forked.sha + "/" + listing
		if listed := h.github.sincePath(from, path); len(listed) != 1 {
			t.Fatalf("the pass listed the fork's %s at %s#%d's head %d times, want once", listing, parent, forked.number, len(listed))
		}
	}
	for _, request := range h.github.received()[from:] {
		if strings.HasPrefix(strings.ToLower(request.url), "/repos/"+parent+"/commits/"+forked.sha) {
			t.Errorf("the pass asked the parent %s %s at the fork's head, want nothing of the parent there", request.method, request.url)
		}
	}
	if record := h.stateAt(gitHubRepository, forked.number, forked.sha); record == nil || record.Checks["ci"].CheckRunID != 1 {
		t.Fatalf("the fork's record of #%d at %.7s is %+v, want the fork's run 1 of ci", forked.number, forked.sha, record)
	}
	h.requireMarks(after, map[string]int{issue: 1}, "the fork's whole read of the installed parent's pull request")
	if got := asked(forked); got != "" {
		t.Fatalf("after the fork's whole read %s#%d's request names %.7s, want it cleared under the row's key", parent, forked.number, got)
	}
}

// A fork GitHub spells Acme/Widgets is keyed acme/widgets in an installed parent's row: in its CI
// repair (ci_fork_repair) and in a scoped whole read of it (ci_read_whole_scoped). The pass answers
// the fork's whole read while the row is known only from the fork's commit read-through, and then a
// scoped whole read of the fork after a parent webhook restored the parent as the row's ordinary CI
// repository. Both reads name the fork as the row's head_repo spells it, so the App looks up the
// fork's installation once, asks GitHub nothing under the lowercased key, and writes the fork's
// record under one spelling, as main read its fork-keyed row under its one key. GitHub answers
// either spelling, as it compares names without case.
//
// Mutant: a scoped read names the fork by its lowercased key (ci_read_whole_scoped->>'repo'), so the
// App looks up acme/widgets beside Acme/Widgets and the fork's record has two keys.
func TestACIReconcileReadsAMixedCaseForkUnderOneSpelling(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	const parent, parentID = "acme-upstream/widgets", 4343
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.github.setRepository(rowRepository, gitHubRepository, repositoryID)
	h.github.setRepository(parent, parent, parentID)
	forked := fakePull{number: 22420, sha: fmt.Sprintf("%040x", 22420)}
	h.seedHead(parent, forked.number, forked.sha, "open", h.databaseTime(time.Hour))
	h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4, pull_request_id = $2,
			ci_fork_repair = jsonb_build_object('repo', lower($3), 'sha', head_sha, 'pull_id', $2::bigint, 'only_fork', true)
		where repo = $1 and number = $2`, parent, forked.number, gitHubRepository, repositoryID)
	h.github.setCheckRuns(gitHubRepository, forked.sha, atHead(gitHubRepository, forked.sha, checkRun(1, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
	lookups := func() int {
		sent := 0
		for _, request := range h.github.received() {
			if request.route == installationRoute && strings.EqualFold(request.url, "/repos/"+gitHubRepository+"/installation") {
				sent++
			}
		}
		return sent
	}
	forkRuns := func(from int) int {
		sent := 0
		for _, request := range h.github.received()[from:] {
			if before, _, _ := strings.Cut(request.url, "?"); strings.EqualFold(before, "/repos/"+gitHubRepository+"/commits/"+forked.sha+"/check-runs") {
				sent++
			}
		}
		return sent
	}
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: parent, Number: int(forked.number), SHA: forked.sha}}); err != nil {
		t.Fatalf("ask a whole read of %s#%d: %v", parent, forked.number, err)
	}
	h.pass()
	if got := forkRuns(0); got != 1 {
		t.Fatalf("control: the fork's whole read listed the fork's check runs %d times, want once", got)
	}
	if got := lookups(); got != 1 {
		t.Fatalf("control: the fork's whole read looked up the fork's installation %d times, want once", got)
	}
	h.exec(`update pull_request_heads set ci_fork_repair = ci_fork_repair || '{"only_fork":false}' where repo = $1 and number = $2`, parent, forked.number)
	if err := delivery.RequestScopedCIWholeReads(h.ctx, h.pool, []delivery.ScopedCIWholeRead{{
		CIWholeRead: delivery.CIWholeRead{Repo: parent, Number: int(forked.number), SHA: forked.sha}, RecordRepo: gitHubRepository, WebhookAt: 1,
	}}); err != nil {
		t.Fatalf("ask a scoped whole read of %s#%d in %s: %v", parent, forked.number, gitHubRepository, err)
	}
	var key string
	if err := h.pool.QueryRow(h.ctx, `select coalesce(ci_read_whole_scoped->>'repo', '') from pull_request_heads where repo = $1 and number = $2`,
		parent, forked.number).Scan(&key); err != nil || key != rowRepository {
		t.Fatalf("control: the scoped read is keyed %q (%v), want %q, the fork's lowercased name", key, err, rowRepository)
	}
	from := h.github.count()

	h.pass()

	if got := forkRuns(from); got != 1 {
		t.Fatalf("control: the scoped read listed the fork's check runs %d times, want once", got)
	}
	if got := lookups(); got != 1 {
		t.Errorf("the two reads of the fork looked up its installation %d times, want once, as main looked up its fork-keyed row's", got)
	}
	for _, request := range h.github.received() {
		if strings.HasPrefix(request.url, "/repos/"+rowRepository+"/") {
			t.Errorf("the pass asked GitHub %s %s under the fork's lowercased key, want GitHub's spelling", request.method, request.url)
		}
	}
	if record := h.stateAt(gitHubRepository, forked.number, forked.sha); record == nil || record.Checks["ci"].CheckRunID != 1 {
		t.Errorf("the fork's record of #%d at %.7s is %+v, want the fork's run 1 of ci", forked.number, forked.sha, record)
	}
	if record := h.stateAt(rowRepository, forked.number, forked.sha); record != nil {
		t.Errorf("the fork holds a second record of #%d under %s: %+v", forked.number, rowRepository, record)
	}
}
