package cireconcile

import (
	"fmt"
	"net/http"
	"reflect"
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
			// What storedCIForkRepair writes for a read-through asked under GitHub's spelling: the
			// fork keyed lowercased, and the read-through's spelling, which the pass reads GitHub
			// and writes the record under.
			h.exec(`update pull_request_heads set pull_request_id = $3,
					ci_fork_repair = jsonb_build_object('repo', lower($4), 'spelling', $4::text, 'sha', head_sha, 'pull_id', $3::bigint, 'only_fork', true)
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

// A fork GitHub spells Acme/Widgets costs the CI reconcile the installation lookups, the listener's
// spelling and the record keys main's cost it, in either spelling the fork's commit read-through
// asked under. Main kept an installed parent's pull request that the read-through found under the
// fork, spelled as the read-through asked (readThroughRowKey's repoFull), and read GitHub and wrote
// the record under that row's repo. This branch keeps the row under the parent with a CI repair
// that names the fork (ci_fork_repair), and later a scoped whole read of the fork
// (ci_read_whole_scoped), both keyed lowercased. For each spelling, the test builds main's row on
// one harness and this branch's on another, each beside the fork's own open pull request under that
// spelling, runs the same two passes on both (a whole read; then the answer to the fork's CI webhook,
// which GitHub spells the other way), and compares per pass the installation lookups by spelling,
// the token mints and the repository spellings the requests name, then the spelling a results read
// asks the listener under and the spellings the fork's record is kept under. GitHub registers no
// check suites, so neither reconcile learns a spelling from one (learnGitHubName), and a lookup under
// a second spelling is one main did not send. Before the second pass the branch's CI repair stops
// naming the fork alone (only_fork false: an independent parent webhook restores the parent), so its
// row then stands for both of main's rows; main's harness adds the parent's own row before that pass,
// and each reads the parent once, as neither listener holds the parent's record.
//
// Mutant: the pass reads the fork as the row's head_repo spells it, GitHub's Acme/Widgets, so where
// the read-through asked acme/widgets it looks up the fork's installation under both spellings,
// where main looked it up once.
// Mutant: a scoped read names the fork by its lowercased key, so where the read-through asked
// Acme/Widgets the second pass asks GitHub under acme/widgets.
func TestACIReconcileReadsAMixedCaseForkAsMainDid(t *testing.T) {
	t.Parallel()
	const parent, parentID = "acme-upstream/widgets", 4343
	forked, own := fakePull{number: 22420, sha: fmt.Sprintf("%040x", 22420)}, fakePull{number: 22421, sha: fmt.Sprintf("%040x", 22421)}
	type pass struct {
		lookups   map[string]int
		tokens    int
		spellings map[string]bool
	}
	type run struct {
		passes   [2]pass
		listener string
		records  map[string]bool
	}
	passSince := func(h *harness, from int) pass {
		p := pass{lookups: map[string]int{}, spellings: map[string]bool{}}
		for _, request := range h.github.received()[from:] {
			path, _, _ := strings.Cut(request.url, "?")
			if request.route == installationRoute {
				p.lookups[strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"), "/installation")]++
			}
			if strings.HasSuffix(path, "/access_tokens") {
				p.tokens++
			}
			if rest, ok := strings.CutPrefix(path, "/repos/"); ok {
				if parts := strings.SplitN(rest, "/", 3); len(parts) >= 2 {
					p.spellings[parts[0]+"/"+parts[1]] = true
				}
			}
		}
		return p
	}
	harnessOf := func(t *testing.T, asked string) *harness {
		h := newHarness(t, verdictAppID)
		h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
		h.github.setRepository(rowRepository, gitHubRepository, repositoryID)
		h.github.setRepository(parent, parent, parentID)
		for _, spelling := range []string{gitHubRepository, rowRepository} {
			for _, pull := range []fakePull{forked, own} {
				h.github.setCheckRuns(spelling, pull.sha, atHead(spelling, pull.sha, checkRun(1, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
			}
		}
		h.seedHead(asked, own.number, own.sha, "open", h.databaseTime(time.Hour))
		return h
	}
	listener := func(t *testing.T, h *harness, repository, expression string) string {
		var spelling string
		if err := h.pool.QueryRow(h.ctx, `select `+expression+` from pull_request_heads h where h.repo = $1 and h.number = $2`,
			repository, forked.number).Scan(&spelling); err != nil {
			t.Fatalf("read the listener's spelling of %s#%d: %v", repository, forked.number, err)
		}
		return spelling
	}
	recordsOf := func(h *harness) map[string]bool {
		return map[string]bool{
			gitHubRepository: h.stateAt(gitHubRepository, forked.number, forked.sha) != nil,
			rowRepository:    h.stateAt(rowRepository, forked.number, forked.sha) != nil,
		}
	}
	wholeRead := func(t *testing.T, h *harness, repository string) {
		if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: repository, Number: int(forked.number), SHA: forked.sha}}); err != nil {
			t.Fatalf("ask a whole read of %s#%d: %v", repository, forked.number, err)
		}
	}
	mainRun := func(t *testing.T, asked, webhook string) run {
		h := harnessOf(t, asked)
		h.seedHead(asked, forked.number, forked.sha, "open", h.databaseTime(time.Hour))
		var r run
		r.listener = listener(t, h, asked, `coalesce(nullif(h.read_via, ''), h.repo)`)
		wholeRead(t, h, asked)
		h.pass()
		r.passes[0] = passSince(h, 0)
		// The parent's own row, which main kept once the parent's webhook came (the branch's
		// only_fork false before its second pass).
		h.seedHead(parent, forked.number, forked.sha, "open", h.databaseTime(time.Hour))
		wholeRead(t, h, webhook)
		from := h.github.count()
		h.pass()
		r.passes[1] = passSince(h, from)
		r.records = recordsOf(h)
		return r
	}
	branchRun := func(t *testing.T, asked, webhook string) run {
		h := harnessOf(t, asked)
		h.seedHead(parent, forked.number, forked.sha, "open", h.databaseTime(time.Hour))
		h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4, pull_request_id = $2,
				ci_fork_repair = jsonb_build_object('repo', lower($5), 'spelling', $5::text, 'sha', head_sha, 'pull_id', $2::bigint, 'only_fork', true)
			where repo = $1 and number = $2`, parent, forked.number, gitHubRepository, repositoryID, asked)
		var r run
		r.listener = listener(t, h, parent, `coalesce(nullif(h.read_via, ''), `+delivery.CIOrdinaryRecordRepo+`)`)
		wholeRead(t, h, parent)
		h.pass()
		r.passes[0] = passSince(h, 0)
		h.exec(`update pull_request_heads set ci_fork_repair = ci_fork_repair || '{"only_fork":false}' where repo = $1 and number = $2`, parent, forked.number)
		if err := delivery.RequestScopedCIWholeReads(h.ctx, h.pool, []delivery.ScopedCIWholeRead{{
			CIWholeRead: delivery.CIWholeRead{Repo: parent, Number: int(forked.number), SHA: forked.sha}, RecordRepo: webhook, WebhookAt: 1,
		}}); err != nil {
			t.Fatalf("ask a scoped whole read of %s#%d in %s: %v", parent, forked.number, webhook, err)
		}
		var key string
		if err := h.pool.QueryRow(h.ctx, `select coalesce((select string_agg(k, ',' order by k) from jsonb_object_keys(ci_read_whole_scoped) k), '') from pull_request_heads where repo = $1 and number = $2`,
			parent, forked.number).Scan(&key); err != nil || key != strings.ToLower(webhook) {
			t.Fatalf("control: the scoped read is keyed %q (%v), want %q", key, err, strings.ToLower(webhook))
		}
		from := h.github.count()
		h.pass()
		r.passes[1] = passSince(h, from)
		r.records = recordsOf(h)
		return r
	}
	for _, spellings := range []struct{ asked, webhook string }{{rowRepository, gitHubRepository}, {gitHubRepository, rowRepository}} {
		t.Run("asked "+spellings.asked, func(t *testing.T) {
			t.Parallel()
			want, got := mainRun(t, spellings.asked, spellings.webhook), branchRun(t, spellings.asked, spellings.webhook)
			for i := range want.passes {
				// The App client keeps an installation it looked up, so only main's first pass looks
				// one up; each pass reads GitHub under the asked spelling.
				if (i == 0 && len(want.passes[i].lookups) == 0) || !want.passes[i].spellings[spellings.asked] {
					t.Fatalf("control: main's pass %d looked up %v and named %v, want a read of %s", i+1, want.passes[i].lookups, want.passes[i].spellings, spellings.asked)
				}
				if !reflect.DeepEqual(got.passes[i], want.passes[i]) {
					t.Errorf("pass %d: the branch looked up installations %v, minted %d tokens and named %v; main looked up %v, minted %d and named %v",
						i+1, got.passes[i].lookups, got.passes[i].tokens, got.passes[i].spellings, want.passes[i].lookups, want.passes[i].tokens, want.passes[i].spellings)
				}
			}
			if got.listener != want.listener {
				t.Errorf("a results read asks the listener for the fork under %q, main under %q", got.listener, want.listener)
			}
			if !want.records[spellings.asked] {
				t.Fatalf("control: main kept no record of #%d under %s: %v", forked.number, spellings.asked, want.records)
			}
			if !reflect.DeepEqual(got.records, want.records) {
				t.Errorf("the branch keeps the fork's record of #%d under %v, main under %v", forked.number, got.records, want.records)
			}
		})
	}
}

// An installed parent's pull request whose head is the fork's commit, which this branch keeps as
// one row under the parent (head_repo the fork, a CI repair that names the fork beside the parent),
// is repaired in both repositories in one pass, as main repaired the two rows it kept for that pull
// request: the parent-keyed row and the fork-keyed row, each with its own whole read. The row holds
// its own whole read (the parent) and a scoped whole read of the fork at once, and the pass lists
// each repository's check runs once, writes each repository's record, and answers both requests.
// The control is main's two rows, each asked a whole read, read in the same one pass: each
// repository's check runs listed once and both requests cleared. The branch sends GitHub no more
// requests in the pass than main does.
//
// Mutant: a scoped read waits while the row's own whole read stands (one scoped read per row,
// 28dc6f5e): the pass lists the parent alone, and the fork's check runs wait for a later pass.
func TestACIReconcileRepairsBothRepositoriesOfAParentsForkHeadInOnePass(t *testing.T) {
	t.Parallel()
	const parent, parentID = "acme-upstream/widgets", 4343
	pull := fakePull{number: 22422, sha: fmt.Sprintf("%040x", 22422)}
	type outcome struct {
		listed   map[string]int
		requests int
		records  map[string]bool
	}
	harnessOf := func(t *testing.T) *harness {
		h := newHarness(t, verdictAppID)
		h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
		h.github.setRepository(parent, parent, parentID)
		h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(1, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
		h.github.setCheckRuns(parent, pull.sha, atHead(parent, pull.sha, checkRun(2, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
		return h
	}
	outcomeOf := func(h *harness, from int) outcome {
		o := outcome{listed: map[string]int{}, requests: h.github.count() - from, records: map[string]bool{}}
		for _, repository := range []string{parent, gitHubRepository} {
			o.listed[repository] = len(h.github.sincePath(from, "/repos/"+repository+"/commits/"+pull.sha+"/check-runs"))
			o.records[repository] = h.stateAt(repository, pull.number, pull.sha) != nil
		}
		return o
	}
	wholeAsked := func(t *testing.T, h *harness, repository string) string {
		t.Helper()
		var sha *string
		if err := h.pool.QueryRow(h.ctx, `select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`, repository, pull.number).Scan(&sha); err != nil {
			t.Fatalf("read the whole-read request of %s#%d: %v", repository, pull.number, err)
		}
		if sha == nil {
			return ""
		}
		return *sha
	}

	mainH := harnessOf(t)
	for _, repository := range []string{parent, gitHubRepository} {
		mainH.seedHead(repository, pull.number, pull.sha, "open", mainH.databaseTime(time.Hour))
	}
	if err := delivery.RequestCIWholeReads(mainH.ctx, mainH.pool, []delivery.CIWholeRead{
		{Repo: parent, Number: int(pull.number), SHA: pull.sha}, {Repo: gitHubRepository, Number: int(pull.number), SHA: pull.sha},
	}); err != nil {
		t.Fatalf("control: ask whole reads of both of main's rows: %v", err)
	}
	from := mainH.github.count()
	mainH.pass()
	want := outcomeOf(mainH, from)
	if want.listed[parent] != 1 || want.listed[gitHubRepository] != 1 || !want.records[parent] || !want.records[gitHubRepository] {
		t.Fatalf("control: main's one pass listed check runs %v and kept records %v, want each repository listed once and recorded", want.listed, want.records)
	}
	for _, repository := range []string{parent, gitHubRepository} {
		if got := wholeAsked(t, mainH, repository); got != "" {
			t.Fatalf("control: after main's pass %s#%d still asks a whole read at %.7s", repository, pull.number, got)
		}
	}

	h := harnessOf(t)
	h.seedHead(parent, pull.number, pull.sha, "open", h.databaseTime(time.Hour))
	h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4, pull_request_id = $2,
			ci_fork_repair = jsonb_build_object('repo', lower($3), 'spelling', $3::text, 'sha', head_sha, 'pull_id', $2::bigint, 'only_fork', false)
		where repo = $1 and number = $2`, parent, pull.number, gitHubRepository, repositoryID)
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: parent, Number: int(pull.number), SHA: pull.sha}}); err != nil {
		t.Fatalf("ask the parent's whole read of %s#%d: %v", parent, pull.number, err)
	}
	if err := delivery.RequestScopedCIWholeReads(h.ctx, h.pool, []delivery.ScopedCIWholeRead{{
		CIWholeRead: delivery.CIWholeRead{Repo: parent, Number: int(pull.number), SHA: pull.sha}, RecordRepo: gitHubRepository, WebhookAt: 1,
	}}); err != nil {
		t.Fatalf("ask a scoped whole read of %s#%d in %s: %v", parent, pull.number, gitHubRepository, err)
	}
	from = h.github.count()
	h.pass()
	got := outcomeOf(h, from)
	if !reflect.DeepEqual(got.listed, want.listed) || !reflect.DeepEqual(got.records, want.records) {
		t.Errorf("the branch's one pass listed check runs %v and kept records %v; main's listed %v and kept %v", got.listed, got.records, want.listed, want.records)
	}
	if got.requests > want.requests {
		t.Errorf("the branch's pass sent GitHub %d requests, main's %d", got.requests, want.requests)
	}
	if asked := wholeAsked(t, h, parent); asked != "" {
		t.Errorf("after the pass %s#%d still asks its own whole read at %.7s, want it cleared", parent, pull.number, asked)
	}
	var done string
	if err := h.pool.QueryRow(h.ctx, `select coalesce(ci_read_whole_scoped->lower($3::text)->>'done', '') from pull_request_heads where repo = $1 and number = $2`,
		parent, pull.number, gitHubRepository).Scan(&done); err != nil || done != "true" {
		t.Errorf("after the pass the scoped read of %s on %s#%d is done=%q (%v), want answered", gitHubRepository, parent, pull.number, done, err)
	}
}

// A failed read of one repository of an installed parent's pull request whose head is the fork's
// commit holds that repository's read alone, as main held apart the waits of the two rows it kept
// for that pull request: the parent-keyed row and the fork-keyed row. Where GitHub fails the
// listing of both repositories in one pass, each read waits its own first retry
// (verifyRetryAfter(1)), and the pass after that retry, short of the longer retry a second failure
// of one read would set, reads both repositories, writes both records and answers both requests.
// The control is main's two rows, each asked a whole read, failed in the same pass and read in the
// same later pass. In each pass the branch lists each repository as often as main and sends GitHub
// no more requests than main does.
//
// Mutant: the row's reads share one wait (one wait per row, 5c5e85dd): the second failure in the
// pass doubles the row's wait, and the later pass does not read the parent.
func TestACIReconcileWaitsEachRepositoryOfAParentsForkHeadApart(t *testing.T) {
	t.Parallel()
	const parent, parentID = "acme-upstream/widgets", 4343
	pull := fakePull{number: 22423, sha: fmt.Sprintf("%040x", 22423)}
	repositories := []string{parent, gitHubRepository}
	runsPath := func(repository string) string { return "/repos/" + repository + "/commits/" + pull.sha + "/check-runs" }
	harnessOf := func(t *testing.T) *harness {
		h := newHarness(t, verdictAppID)
		h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
		h.github.setRepository(parent, parent, parentID)
		h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(1, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
		h.github.setCheckRuns(parent, pull.sha, atHead(parent, pull.sha, checkRun(2, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
		return h
	}
	type passes struct {
		failed, read                 map[string]int
		failedRequests, readRequests int
		records                      map[string]bool
	}
	listedSince := func(h *harness, from int) map[string]int {
		listed := map[string]int{}
		for _, repository := range repositories {
			listed[repository] = len(h.github.sincePath(from, runsPath(repository)))
		}
		return listed
	}
	// failThenRead runs the pass in which GitHub fails the listing of both repositories, then the
	// pass past the first retry and short of the second.
	failThenRead := func(h *harness) passes {
		for _, repository := range repositories {
			h.github.answerStatus(runsPath(repository), http.StatusInternalServerError)
		}
		var p passes
		from := h.github.count()
		h.pass()
		p.failed, p.failedRequests = listedSince(h, from), h.github.count()-from
		for _, repository := range repositories {
			h.github.answerStatus(runsPath(repository), 0)
		}
		h.ciClock.Advance(verifyRetryAfter(1) + time.Second)
		from = h.github.count()
		h.pass()
		p.read, p.readRequests = listedSince(h, from), h.github.count()-from
		p.records = map[string]bool{}
		for _, repository := range repositories {
			p.records[repository] = h.stateAt(repository, pull.number, pull.sha) != nil
		}
		return p
	}
	if verifyRetryAfter(1)+time.Second >= verifyRetryAfter(2) {
		t.Fatalf("the first retry %v and the second %v leave no pass between them", verifyRetryAfter(1), verifyRetryAfter(2))
	}
	wholeAsked := func(t *testing.T, h *harness, repository string) string {
		t.Helper()
		var sha *string
		if err := h.pool.QueryRow(h.ctx, `select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`, repository, pull.number).Scan(&sha); err != nil {
			t.Fatalf("read the whole-read request of %s#%d: %v", repository, pull.number, err)
		}
		if sha == nil {
			return ""
		}
		return *sha
	}

	mainH := harnessOf(t)
	for _, repository := range repositories {
		mainH.seedHead(repository, pull.number, pull.sha, "open", mainH.databaseTime(time.Hour))
	}
	if err := delivery.RequestCIWholeReads(mainH.ctx, mainH.pool, []delivery.CIWholeRead{
		{Repo: parent, Number: int(pull.number), SHA: pull.sha}, {Repo: gitHubRepository, Number: int(pull.number), SHA: pull.sha},
	}); err != nil {
		t.Fatalf("control: ask whole reads of both of main's rows: %v", err)
	}
	want := failThenRead(mainH)
	once := map[string]int{parent: 1, gitHubRepository: 1}
	if !reflect.DeepEqual(want.failed, once) || !reflect.DeepEqual(want.read, once) || !want.records[parent] || !want.records[gitHubRepository] {
		t.Fatalf("control: main listed check runs %v in the failed pass and %v in the later one, and kept records %v; want each repository listed once in each and recorded",
			want.failed, want.read, want.records)
	}
	for _, repository := range repositories {
		if got := wholeAsked(t, mainH, repository); got != "" {
			t.Fatalf("control: after main's later pass %s#%d still asks a whole read at %.7s", repository, pull.number, got)
		}
	}

	h := harnessOf(t)
	h.seedHead(parent, pull.number, pull.sha, "open", h.databaseTime(time.Hour))
	h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4, pull_request_id = $2,
			ci_fork_repair = jsonb_build_object('repo', lower($3), 'spelling', $3::text, 'sha', head_sha, 'pull_id', $2::bigint, 'only_fork', false)
		where repo = $1 and number = $2`, parent, pull.number, gitHubRepository, repositoryID)
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: parent, Number: int(pull.number), SHA: pull.sha}}); err != nil {
		t.Fatalf("ask the parent's whole read of %s#%d: %v", parent, pull.number, err)
	}
	if err := delivery.RequestScopedCIWholeReads(h.ctx, h.pool, []delivery.ScopedCIWholeRead{{
		CIWholeRead: delivery.CIWholeRead{Repo: parent, Number: int(pull.number), SHA: pull.sha}, RecordRepo: gitHubRepository, WebhookAt: 1,
	}}); err != nil {
		t.Fatalf("ask a scoped whole read of %s#%d in %s: %v", parent, pull.number, gitHubRepository, err)
	}
	got := failThenRead(h)
	if !reflect.DeepEqual(got.failed, want.failed) || !reflect.DeepEqual(got.read, want.read) || !reflect.DeepEqual(got.records, want.records) {
		t.Errorf("the branch listed check runs %v in the failed pass and %v in the later one, and kept records %v; main listed %v and %v, and kept %v",
			got.failed, got.read, got.records, want.failed, want.read, want.records)
	}
	if got.failedRequests > want.failedRequests || got.readRequests > want.readRequests {
		t.Errorf("the branch sent GitHub %d and %d requests in the two passes, main %d and %d",
			got.failedRequests, got.readRequests, want.failedRequests, want.readRequests)
	}
	if asked := wholeAsked(t, h, parent); asked != "" {
		t.Errorf("after the later pass %s#%d still asks its own whole read at %.7s, want it cleared", parent, pull.number, asked)
	}
	var done string
	if err := h.pool.QueryRow(h.ctx, `select coalesce(ci_read_whole_scoped->lower($3::text)->>'done', '') from pull_request_heads where repo = $1 and number = $2`,
		parent, pull.number, gitHubRepository).Scan(&done); err != nil || done != "true" {
		t.Errorf("after the later pass the scoped read of %s on %s#%d is done=%q (%v), want answered", gitHubRepository, parent, pull.number, done, err)
	}
}

// A failed read of the fork keeps the fork's wait when the row's own read moves to another
// repository: an installed parent's pull request whose head is the fork's commit, while the CI
// repair names the fork alone (only_fork), lists the fork in its own read; GitHub fails it. An
// independent parent webhook then ends only_fork, so the row's own read lists the parent, and the
// settler asks a scoped read of the fork. Main held the fork-keyed row's wait, and read the
// parent-keyed row the webhook made at once. So the pass one second later lists the parent and not
// the fork, and the pass past the fork's first retry (verifyRetryAfter(1)) lists the fork. The
// control is main's two rows: the fork-keyed row asked a whole read and failed, then the
// parent-keyed row asked one. In each pass the branch lists each repository as often as main and
// sends GitHub no more requests than main does.
//
// Mutant: a row's own read keeps one wait whichever repository it lists (waits keyed by the row's
// repo, 2ed2ee7c): the fork's wait holds the parent's read in the second pass, and the scoped read
// of the fork misses that wait and lists the fork during its retry.
func TestACIReconcileKeepsAForkReadsWaitWhenTheOwnReadMovesToTheParent(t *testing.T) {
	t.Parallel()
	const parent, parentID = "acme-upstream/widgets", 4343
	pull := fakePull{number: 22424, sha: fmt.Sprintf("%040x", 22424)}
	repositories := []string{parent, gitHubRepository}
	runsPath := func(repository string) string { return "/repos/" + repository + "/commits/" + pull.sha + "/check-runs" }
	harnessOf := func(t *testing.T) *harness {
		h := newHarness(t, verdictAppID)
		h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
		h.github.setRepository(parent, parent, parentID)
		h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(1, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
		h.github.setCheckRuns(parent, pull.sha, atHead(parent, pull.sha, checkRun(2, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
		return h
	}
	type pass struct {
		listed   map[string]int
		requests int
	}
	passOf := func(h *harness) pass {
		from := h.github.count()
		h.pass()
		p := pass{listed: map[string]int{}, requests: h.github.count() - from}
		for _, repository := range repositories {
			p.listed[repository] = len(h.github.sincePath(from, runsPath(repository)))
		}
		return p
	}
	if time.Second >= verifyRetryAfter(1) {
		t.Fatalf("the first retry %v leaves no pass inside it", verifyRetryAfter(1))
	}
	// run fails GitHub's listing of the fork in the first pass, ends only_fork (webhook), and runs a
	// pass one second later and one past the fork's first retry.
	run := func(h *harness, webhook func()) [3]pass {
		var passes [3]pass
		h.github.answerStatus(runsPath(gitHubRepository), http.StatusInternalServerError)
		passes[0] = passOf(h)
		h.github.answerStatus(runsPath(gitHubRepository), 0)
		webhook()
		h.ciClock.Advance(time.Second)
		passes[1] = passOf(h)
		h.ciClock.Advance(verifyRetryAfter(1))
		passes[2] = passOf(h)
		return passes
	}
	recorded := func(h *harness) map[string]bool {
		records := map[string]bool{}
		for _, repository := range repositories {
			records[repository] = h.stateAt(repository, pull.number, pull.sha) != nil
		}
		return records
	}

	mainH := harnessOf(t)
	mainH.seedHead(gitHubRepository, pull.number, pull.sha, "open", mainH.databaseTime(time.Hour))
	if err := delivery.RequestCIWholeReads(mainH.ctx, mainH.pool, []delivery.CIWholeRead{{Repo: gitHubRepository, Number: int(pull.number), SHA: pull.sha}}); err != nil {
		t.Fatalf("control: ask a whole read of main's fork-keyed row: %v", err)
	}
	want := run(mainH, func() {
		mainH.seedHead(parent, pull.number, pull.sha, "open", mainH.databaseTime(time.Hour))
		if err := delivery.RequestCIWholeReads(mainH.ctx, mainH.pool, []delivery.CIWholeRead{{Repo: parent, Number: int(pull.number), SHA: pull.sha}}); err != nil {
			t.Fatalf("control: ask a whole read of main's parent-keyed row: %v", err)
		}
	})
	// The third pass reads the fork past its retry; whether it reads the parent again is the pass's
	// own choice (an open pass reads every open head), the same on both sides.
	wantListed := [2]map[string]int{{parent: 0, gitHubRepository: 1}, {parent: 1, gitHubRepository: 0}}
	for index := range wantListed {
		if !reflect.DeepEqual(want[index].listed, wantListed[index]) {
			t.Fatalf("control: main listed check runs %v in pass %d, want %v", want[index].listed, index+1, wantListed[index])
		}
	}
	if want[2].listed[gitHubRepository] != 1 {
		t.Fatalf("control: main listed check runs %v in pass 3, want the fork once", want[2].listed)
	}
	if records := recorded(mainH); !records[parent] || !records[gitHubRepository] {
		t.Fatalf("control: main kept records %v, want both", records)
	}

	h := harnessOf(t)
	h.seedHead(parent, pull.number, pull.sha, "open", h.databaseTime(time.Hour))
	h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4, pull_request_id = $2,
			ci_fork_repair = jsonb_build_object('repo', lower($3), 'spelling', $3::text, 'sha', head_sha, 'pull_id', $2::bigint, 'only_fork', true)
		where repo = $1 and number = $2`, parent, pull.number, gitHubRepository, repositoryID)
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: parent, Number: int(pull.number), SHA: pull.sha}}); err != nil {
		t.Fatalf("ask the whole read of %s#%d: %v", parent, pull.number, err)
	}
	got := run(h, func() {
		h.exec(`update pull_request_heads set ci_fork_repair = jsonb_set(ci_fork_repair, '{only_fork}', 'false'::jsonb)
			where repo = $1 and number = $2`, parent, pull.number)
		if err := delivery.RequestScopedCIWholeReads(h.ctx, h.pool, []delivery.ScopedCIWholeRead{{
			CIWholeRead: delivery.CIWholeRead{Repo: parent, Number: int(pull.number), SHA: pull.sha}, RecordRepo: gitHubRepository, WebhookAt: 1,
		}}); err != nil {
			t.Fatalf("ask a scoped whole read of %s#%d in %s: %v", parent, pull.number, gitHubRepository, err)
		}
	})
	for index := range got {
		if !reflect.DeepEqual(got[index].listed, want[index].listed) {
			t.Errorf("pass %d: the branch listed check runs %v, main %v", index+1, got[index].listed, want[index].listed)
		}
		if got[index].requests > want[index].requests {
			t.Errorf("pass %d: the branch sent GitHub %d requests, main %d", index+1, got[index].requests, want[index].requests)
		}
	}
	if records := recorded(h); !records[parent] || !records[gitHubRepository] {
		t.Errorf("the branch kept records %v, want both", records)
	}
}

// When a row's CI record expires, the pass drops the wait of the row's own read that holds no
// failure, as main dropped the wait of the row whose record expired (leaveExpired): the wait the
// own read keys (waitKey as dueHeads reads the row: its ordinary CI record repository, which is the
// row's own repository for a row read through read_via). A wait of the repository of main's other
// row stays. Each case seeds a due row of an installed parent's pull request whose head is the
// fork's commit, plants the wait a read that left no record leaves (headUnrecorded), and leaves the
// row unread:
//   - the CI repair names the fork alone (only_fork): the own read lists the fork, main's fork-keyed
//     row, so the fork's wait goes;
//   - only_fork has ended: the own read lists the parent, main's parent-keyed row, so the parent's
//     wait goes and the fork's, the wait of main's fork-keyed row, stays;
//   - a whole read through read_via: main's one row held one wait, which this head keys by the
//     row's own repository (ownWaitRepo in the pass's queries), so the parent's wait goes.
//
// Mutant: every wait of the row's own reads goes (forgetOwnWaits, f63ed7f7), which drops the fork's
// wait after only_fork ended.
func TestAnExpiredCIRecordDropsTheWaitOfTheRepositoryTheOwnReadLists(t *testing.T) {
	t.Parallel()
	const parent, number = "acme-upstream/widgets", 22425
	sha := fmt.Sprintf("%040x", number)
	fork := strings.ToLower(gitHubRepository)
	forkRepair := func(onlyFork bool) string {
		return fmt.Sprintf(`update pull_request_heads set head_repo = $3, head_repo_id = $4, pull_request_id = $2,
			ci_fork_repair = jsonb_build_object('repo', lower($3), 'spelling', $3::text, 'sha', head_sha, 'pull_id', $2::bigint, 'only_fork', %t)
			where repo = $1 and number = $2`, onlyFork)
	}
	for _, row := range []struct {
		name          string
		setup         string
		dropped, kept string
	}{
		{name: "the CI repair names the fork alone", setup: forkRepair(true), dropped: fork},
		{name: "only_fork has ended", setup: forkRepair(false), dropped: "acme-upstream/widgets", kept: fork},
		{
			name: "a whole read through read_via",
			setup: `update pull_request_heads set head_repo = $3, head_repo_id = $4, read_via = $3, ci_read_whole_sha = head_sha
				where repo = $1 and number = $2`,
			dropped: "acme-upstream/widgets",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.seedHead(parent, number, sha, "open", h.databaseTime(time.Hour))
			h.exec(row.setup, parent, number, gitHubRepository, repositoryID)
			h.exec(`update pull_request_heads set ci_read_sha = head_sha, ci_record_expires_at = now() - interval '1 minute'
				where repo = $1 and number = $2`, parent, number)
			keyOf := func(read string) waitKey { return waitKey{repo: parent, number: number, sha: sha, read: read} }
			for _, read := range []string{row.dropped, row.kept} {
				if read != "" {
					remember(&h.reconciler.headWaits, keyOf(read), headWait{unrecorded: 1, readAt: h.ciClock.Now(), own: true})
				}
			}
			due, err := h.reconciler.dueHeads(h.ctx, 10)
			if err != nil || len(due) != 1 || due[0].repo != parent || due[0].number != number {
				t.Fatalf("control: the due heads are %+v (%v), want %s#%d alone", due, err, parent, number)
			}
			if _, ok := h.reconciler.leaveExpired(h.ctx, due[0]); !ok {
				t.Fatalf("control: the pass did not leave %s#%d unread", parent, number)
			}
			if _, held := h.reconciler.headWaits[keyOf(row.dropped)]; held {
				t.Errorf("the wait of %s's read stayed, which main dropped with the row whose record expired", row.dropped)
			}
			if _, held := h.reconciler.headWaits[keyOf(row.kept)]; row.kept != "" && !held {
				t.Errorf("the wait of %s's read went, which main kept on its fork-keyed row", row.kept)
			}
		})
	}
}

// A row read through the fork (read_via) was one row on main, with one wait, so its reads of the
// parent and of the fork wait as one, and the pass reads it once. Each case counts the check-run
// listings of each repository in each pass over one or two backoff windows (verifyRetryAfter) and
// wants no more than main's one wait allows:
//   - the parent's own read fails, and a whole read through the fork is asked before the parent's
//     retry: main held the row until that retry, then listed the fork; GitHub fails the fork too,
//     and main's one wait doubled before the fork's next listing;
//   - a whole read through the fork fails, then read_via clears before its retry: main held the
//     row, and then read the parent, until that retry;
//   - a whole read through the fork asked as the settle asks it (a scoped read of read_via) while
//     the parent fails: main read the fork first, as the row's own read, then the parent twice in
//     its one wait;
//   - that scoped read fails, then read_via clears before its retry: main held the row, read the
//     parent at the retry, and listed the fork no more;
//   - the same where the row's CI repair also names the fork (a fork row moved into the parent's,
//     as parent_pull_requests.go does): main kept one row there, and listed the fork no more.
//
// The control is the expected schedule of main's one wait; the row is stored as main stored it.
// Where the parent's later read depends on the listener's marks, a step counts the fork alone.
// Mutants: the fork's read keyed by its own repository (waitKey without read_via, 6f16f8c2),
// which lists the fork inside the parent's wait; the own read's SQL wait by the repository it
// lists (ownWaitRepo as ownReadRepo); a scoped read's SQL wait by its key (scopedWaitRepo as
// e.key); the scoped read of the fork in the pass the own read failed (no once-a-pass skip); a
// scoped read of read_via not taken as the own read (wholeReadVia without it), which lists the
// parent first and starves the fork; scoped reads read whatever the CI repair covers (no
// ScopedCIEntryInScope), or by the CI repair alone (no 'via'), which list the fork after read_via
// clears.
func TestACIReconcileHoldsAReadViaRowsForkReadInTheParentsWait(t *testing.T) {
	t.Parallel()
	const parent, parentID = "acme-upstream/widgets", 4343
	if verifyRetryAfter(1)+time.Second >= verifyRetryAfter(2) {
		t.Fatalf("control: the first retry %v and the second %v leave no pass between them", verifyRetryAfter(1), verifyRetryAfter(2))
	}
	type step struct {
		name    string
		advance time.Duration
		before  func()
		want    map[string]int
		only    string
	}
	type rig struct {
		h        *harness
		pull     fakePull
		runsPath func(repository string) string
	}
	askWhole := func(t *testing.T, r rig) {
		if err := delivery.RequestCIWholeReads(r.h.ctx, r.h.pool, []delivery.CIWholeRead{{Repo: parent, Number: int(r.pull.number), SHA: r.pull.sha}}); err != nil {
			t.Fatalf("ask the whole read of %s#%d through the fork: %v", parent, r.pull.number, err)
		}
	}
	askScoped := func(t *testing.T, r rig) {
		if err := delivery.RequestScopedCIWholeReads(r.h.ctx, r.h.pool, []delivery.ScopedCIWholeRead{{
			CIWholeRead: delivery.CIWholeRead{Repo: parent, Number: int(r.pull.number), SHA: r.pull.sha},
			RecordRepo:  gitHubRepository, WebhookAt: 1,
		}}); err != nil {
			t.Fatalf("ask the scoped read of %s#%d in the fork: %v", parent, r.pull.number, err)
		}
		var via bool
		if err := r.h.pool.QueryRow(r.h.ctx, `select coalesce((ci_read_whole_scoped->lower($3::text)->>'via')::boolean, false)
			from pull_request_heads where repo = $1 and number = $2`, parent, r.pull.number, gitHubRepository).Scan(&via); err != nil || !via {
			t.Fatalf("control: the row holds no scoped read of the fork asked through read_via (%v, %v)", via, err)
		}
	}
	clearReadVia := func(r rig) {
		r.h.exec(`update pull_request_heads set read_via = null where repo = $1 and number = $2`, parent, r.pull.number)
	}
	clearedSteps := func(t *testing.T, r rig) []step {
		return []step{
			{name: "the scoped read of the fork fails", before: func() {
				r.h.github.answerStatus(r.runsPath(gitHubRepository), http.StatusInternalServerError)
				askScoped(t, r)
			}, want: map[string]int{parent: 0, gitHubRepository: 1}},
			{name: "read_via clears inside the row's wait", advance: time.Second, before: func() { clearReadVia(r) },
				want: map[string]int{parent: 0, gitHubRepository: 0}},
			{name: "past the retry, the parent's read", advance: verifyRetryAfter(1), want: map[string]int{parent: 1, gitHubRepository: 0}},
			{name: "past the doubled wait, with the fork answering", advance: verifyRetryAfter(2), before: func() {
				r.h.github.answerStatus(r.runsPath(gitHubRepository), 0)
			}, want: map[string]int{gitHubRepository: 0}, only: gitHubRepository},
		}
	}
	for _, tc := range []struct {
		name  string
		steps func(t *testing.T, r rig) []step
	}{
		{name: "a whole read through the fork starts inside the parent's wait", steps: func(t *testing.T, r rig) []step {
			return []step{
				{name: "the parent's own read fails", before: func() {
					r.h.github.answerStatus(r.runsPath(parent), http.StatusInternalServerError)
				}, want: map[string]int{parent: 1, gitHubRepository: 0}},
				{name: "a whole read through the fork starts inside the parent's wait", advance: time.Second, before: func() {
					r.h.github.answerStatus(r.runsPath(parent), 0)
					r.h.github.answerStatus(r.runsPath(gitHubRepository), http.StatusInternalServerError)
					askWhole(t, r)
				}, want: map[string]int{parent: 0, gitHubRepository: 0}},
				{name: "past the parent's retry, the fork's read fails", advance: verifyRetryAfter(1), want: map[string]int{parent: 0, gitHubRepository: 1}},
				{name: "one minute later, inside the doubled wait", advance: verifyRetryAfter(1), want: map[string]int{parent: 0, gitHubRepository: 0}},
				{name: "past the doubled wait", advance: verifyRetryAfter(2) - verifyRetryAfter(1) + time.Second, before: func() {
					r.h.github.answerStatus(r.runsPath(gitHubRepository), 0)
				}, want: map[string]int{parent: 0, gitHubRepository: 1}},
			}
		}},
		{name: "read_via clears inside the fork's wait", steps: func(t *testing.T, r rig) []step {
			return []step{
				{name: "a whole read through the fork fails", before: func() {
					r.h.github.answerStatus(r.runsPath(gitHubRepository), http.StatusInternalServerError)
					askWhole(t, r)
				}, want: map[string]int{parent: 0, gitHubRepository: 1}},
				{name: "read_via clears inside the fork's wait", advance: time.Second, before: func() {
					r.h.exec(`update pull_request_heads set read_via = null where repo = $1 and number = $2`, parent, r.pull.number)
				}, want: map[string]int{parent: 0, gitHubRepository: 0}},
				{name: "past the fork's retry, the parent's read", advance: verifyRetryAfter(1), want: map[string]int{parent: 1, gitHubRepository: 0}},
			}
		}},
		{name: "a scoped read of the fork is the row's own read while the parent fails", steps: func(t *testing.T, r rig) []step {
			return []step{
				{name: "the scoped read of the fork, as main's whole read through it", before: func() {
					r.h.github.answerStatus(r.runsPath(parent), http.StatusInternalServerError)
					askScoped(t, r)
				}, want: map[string]int{parent: 0, gitHubRepository: 1}},
				{name: "the next pass, the parent's own read fails", advance: time.Second, want: map[string]int{parent: 1, gitHubRepository: 0}},
				{name: "inside the parent's wait", advance: time.Second, want: map[string]int{parent: 0, gitHubRepository: 0}},
				{name: "past the parent's retry, it fails again", advance: verifyRetryAfter(1), want: map[string]int{parent: 1, gitHubRepository: 0}},
				{name: "one minute later, inside the doubled wait", advance: verifyRetryAfter(1), want: map[string]int{parent: 0, gitHubRepository: 0}},
			}
		}},
		{name: "read_via clears beside a scoped read of the fork", steps: clearedSteps},
		{name: "read_via clears beside a scoped read of the fork the CI repair also names", steps: func(t *testing.T, r rig) []step {
			r.h.exec(`update pull_request_heads set pull_request_id = 4242, ci_fork_repair = jsonb_build_object('repo', lower($3::text),
				'spelling', $3::text, 'sha', head_sha, 'pull_id', 4242, 'only_fork', false) where repo = $1 and number = $2`,
				parent, r.pull.number, gitHubRepository)
			var matched bool
			if err := r.h.pool.QueryRow(r.h.ctx, `select ci_fork_repair->>'sha' = head_sha and ci_fork_repair->>'pull_id' = pull_request_id::text
				from pull_request_heads where repo = $1 and number = $2`, parent, r.pull.number).Scan(&matched); err != nil || !matched {
				t.Fatalf("control: the row's CI repair does not match its head (%v, %v)", matched, err)
			}
			return clearedSteps(t, r)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pull := fakePull{number: 22426, sha: fmt.Sprintf("%040x", 22426)}
			r := rig{h: newHarness(t, verdictAppID), pull: pull, runsPath: func(repository string) string {
				return "/repos/" + repository + "/commits/" + pull.sha + "/check-runs"
			}}
			h := r.h
			h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
			h.github.setRepository(parent, parent, parentID)
			h.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(1, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
			h.github.setCheckRuns(parent, pull.sha, atHead(parent, pull.sha, checkRun(2, "ci", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z")))
			h.seedHead(parent, pull.number, pull.sha, "open", h.databaseTime(time.Hour))
			h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4, read_via = $3 where repo = $1 and number = $2`,
				parent, pull.number, gitHubRepository, repositoryID)
			for index, s := range tc.steps(t, r) {
				if s.before != nil {
					s.before()
				}
				h.ciClock.Advance(s.advance)
				from := h.github.count()
				h.pass()
				got := map[string]int{
					parent:           len(h.github.sincePath(from, r.runsPath(parent))),
					gitHubRepository: len(h.github.sincePath(from, r.runsPath(gitHubRepository))),
				}
				if s.only != "" {
					got = map[string]int{s.only: got[s.only]}
				}
				if !reflect.DeepEqual(got, s.want) {
					t.Errorf("pass %d (%s): the branch listed check runs %v, main's one wait %v", index+1, s.name, got, s.want)
				}
			}
		})
	}
}

// scopedReadStands fails the test unless the row repository#number holds a scoped read of key that
// is unanswered at its head: the control that a test's scoped read was asked.
func (h *harness) scopedReadStands(repository string, number int64, key string) {
	h.t.Helper()
	var standing bool
	if err := h.pool.QueryRow(h.ctx, `select coalesce(ci_read_whole_scoped->$3::text->>'sha' = head_sha
			and ci_read_whole_scoped->$3::text->>'done' is distinct from 'true', false)
		from pull_request_heads where repo = $1 and number = $2`, repository, number, key).Scan(&standing); err != nil || !standing {
		h.t.Fatalf("control: the scoped read of %s on %s#%d stands: %t (%v), want true", key, repository, number, standing, err)
	}
}

// An expired list holds a row for its own read alone (headsQuery without others): the lists of
// unread and open heads take up each due scoped read of another repository, once in a pass and
// only while its pull request is open. An expired list that carried that read too would read the
// other repository again in the pass, or read it for a closed pull request, which main never did:
// main kept the fork's row apart, and read it only while it was open. The controls are the scoped
// read standing on the row, and, for the open row, the unread list that holds it.
// Mutant: the expired lists select listedScopedCIEntry (c7044591), which carries the fork's read.
func TestAnExpiredListCarriesNoScopedReadOfAnotherRepository(t *testing.T) {
	t.Parallel()
	const parent, number = "acme-upstream/widgets", 22471
	sha := fmt.Sprintf("%040x", number)
	fork := strings.ToLower(gitHubRepository)
	for _, row := range []struct {
		name   string
		closed bool
	}{
		{name: "open"},
		{name: "closed, its expired head left for a later pass", closed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.seedHead(parent, number, sha, "open", h.databaseTime(time.Hour))
			h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4, pull_request_id = $2,
				ci_fork_repair = jsonb_build_object('repo', lower($3), 'spelling', $3::text, 'sha', head_sha, 'pull_id', $2::bigint, 'only_fork', false)
				where repo = $1 and number = $2`, parent, number, gitHubRepository, repositoryID)
			if err := delivery.RequestScopedCIWholeReads(h.ctx, h.pool, []delivery.ScopedCIWholeRead{{
				CIWholeRead: delivery.CIWholeRead{Repo: parent, Number: number, SHA: sha},
				RecordRepo:  gitHubRepository, WebhookAt: 1,
			}}); err != nil {
				t.Fatalf("ask the scoped read of the fork on %s#%d: %v", parent, number, err)
			}
			h.exec(`update pull_request_heads set ci_read_sha = head_sha, ci_record_expires_at = now() - interval '1 minute'
				where repo = $1 and number = $2`, parent, number)
			if row.closed {
				h.exec(`update pull_request_heads set state = 'closed', ci_read_version = `+ciReadLeftForLater+`
					where repo = $1 and number = $2`, parent, number)
			}
			h.scopedReadStands(parent, number, fork)
			pending := h.reconciler.waitingHeads(h.ciClock.Now(), false)
			expired, err := h.reconciler.expiredHeads(h.ctx, UnreadGrace, 10, pending, false)
			if err != nil || len(expired) != 1 || expired[0].key() != (headKey{repo: parent, number: number, sha: sha}) || !expired[0].ownRead {
				t.Fatalf("control: the expired list is %+v (%v), want %s#%d for its own read", expired, err, parent, number)
			}
			if len(expired[0].scoped) != 0 {
				t.Errorf("the expired list carries the scoped reads %+v of %s#%d, which the unread list takes up, so the pass reads them twice or for a closed pull request",
					expired[0].scoped, parent, number)
			}
			unread, err := h.reconciler.unreadHeads(h.ctx, UnreadGrace, 10, pending, false)
			if err != nil {
				t.Fatalf("list the unread heads: %v", err)
			}
			if row.closed {
				if len(unread) != 0 {
					t.Errorf("control: the unread list is %+v, want none for a closed pull request", unread)
				}
				return
			}
			if len(unread) != 1 || unread[0].ownRead || len(unread[0].scoped) != 1 || unread[0].scoped[0].key != fork {
				t.Errorf("control: the unread list is %+v, want %s#%d for the scoped read of %s alone", unread, parent, number, fork)
			}
		})
	}
}

// The expiry line holds the expired own read of a row that the pass took up for scoped reads of
// another repository alone (ownRead false): main kept those reads on the fork's row, apart from
// the row whose record expired, so taking them up did not read or skip the parent's expired record.
// The control takes the row up for its own read, which the line then skips.
// Mutant: every taken row marked seen (c7044591).
func TestTheExpiryLineHoldsTheOwnReadOfARowTakenUpForAnotherRepositorysReadAlone(t *testing.T) {
	t.Parallel()
	const number = 22472
	own := unreadHead{repo: "acme-upstream/widgets", number: number, sha: fmt.Sprintf("%040x", number), ownRead: true, expired: true, capped: true}
	forkRead := own
	forkRead.ownRead = false
	forkRead.scoped = []scopedRead{{key: strings.ToLower(gitHubRepository), repo: gitHubRepository, asks: 1}}
	for _, row := range []struct {
		name  string
		taken unreadHead
		want  int
	}{
		{name: "taken up for the scoped read of the fork alone", taken: forkRead, want: 1},
		{name: "control: taken up for its own read", taken: own, want: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			line := expiryLine([]unreadHead{own}, map[headKey]unreadHead{}, []unreadHead{row.taken})
			if len(line) != row.want {
				t.Fatalf("the expiry line is %+v, want %d reads of %s#%d", line, row.want, own.repo, own.number)
			}
			if row.want == 1 && (!line[0].ownRead || len(line[0].scoped) != 0) {
				t.Errorf("the expiry line reads %+v, want the own read of %s#%d alone", line[0], own.repo, own.number)
			}
		})
	}
}

// A scoped read of the repository that a row's own read lists, as the settle asks it of a row keyed
// under another repository than its commit's, is a whole read the row asked. Main asked it as the
// row's own whole read (ci_read_whole_sha), which no expired record put under the hourly cap, so the
// pass lists it with the unread heads, uncapped, and not on the expired list. The controls are the
// same row with the whole read asked as main asked it, listed the same way, and the row with nothing
// asked, which the expired list holds under the cap.
// Mutant: expiryRead without ownScopedReadPending (c7044591).
func TestAnAskedScopedReadOfTheOwnRepositoryIsNotHeldUnderTheExpiryCap(t *testing.T) {
	t.Parallel()
	const parent, number = "acme-upstream/widgets", 22473
	sha := fmt.Sprintf("%040x", number)
	for _, row := range []struct {
		name  string
		ask   func(t *testing.T, h *harness)
		asked bool
	}{
		{
			name: "a scoped read of the fork that the CI repair names alone",
			ask: func(t *testing.T, h *harness) {
				if err := delivery.RequestScopedCIWholeReads(h.ctx, h.pool, []delivery.ScopedCIWholeRead{{
					CIWholeRead: delivery.CIWholeRead{Repo: parent, Number: number, SHA: sha},
					RecordRepo:  gitHubRepository, WebhookAt: 1,
				}}); err != nil {
					t.Fatalf("ask the scoped read of the fork on %s#%d: %v", parent, number, err)
				}
				h.scopedReadStands(parent, number, strings.ToLower(gitHubRepository))
			},
			asked: true,
		},
		{
			name: "control: the whole read asked as main asked it",
			ask: func(t *testing.T, h *harness) {
				if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: parent, Number: number, SHA: sha}}); err != nil {
					t.Fatalf("ask the whole read of %s#%d: %v", parent, number, err)
				}
			},
			asked: true,
		},
		{name: "control: nothing asked"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.seedHead(parent, number, sha, "open", h.databaseTime(time.Hour))
			h.exec(`update pull_request_heads set head_repo = $3, head_repo_id = $4, pull_request_id = $2,
				ci_fork_repair = jsonb_build_object('repo', lower($3), 'spelling', $3::text, 'sha', head_sha, 'pull_id', $2::bigint, 'only_fork', true)
				where repo = $1 and number = $2`, parent, number, gitHubRepository, repositoryID)
			h.exec(`update pull_request_heads set ci_read_sha = head_sha, ci_record_expires_at = now() - interval '1 minute'
				where repo = $1 and number = $2`, parent, number)
			if row.ask != nil {
				row.ask(t, h)
			}
			pending := h.reconciler.waitingHeads(h.ciClock.Now(), false)
			unread, err := h.reconciler.unreadHeads(h.ctx, UnreadGrace, 10, pending, false)
			if err != nil {
				t.Fatalf("list the unread heads: %v", err)
			}
			expired, err := h.reconciler.expiredHeads(h.ctx, UnreadGrace, 10, pending, false)
			if err != nil {
				t.Fatalf("list the expired heads: %v", err)
			}
			if !row.asked {
				if len(unread) != 0 || len(expired) != 1 || !expired[0].ownRead || !expired[0].capped {
					t.Fatalf("control: the unread list is %+v and the expired list %+v, want %s#%d on the expired list alone, under the cap",
						unread, expired, parent, number)
				}
				return
			}
			if len(unread) != 1 || !unread[0].ownRead || unread[0].capped {
				t.Errorf("the unread list is %+v, want %s#%d for its own read, without the cap", unread, parent, number)
			}
			if len(expired) != 0 {
				t.Errorf("the expired list is %+v, want none: the asked read of %s#%d went under the hourly cap", expired, parent, number)
			}
		})
	}
}
