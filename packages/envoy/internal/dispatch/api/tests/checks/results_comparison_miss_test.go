//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	coldShareSends        = 60
	coldShareReads        = 80
	coldSecondCompareWait = 2 * time.Second
	coldRequestTimeout    = 2 * time.Second
)

// TestColdResultsShareFixedCommitMiss: issue B's only merge is #51 at M1, and #52, credited to issue
// C, merged after it at M2. k6's pass at M1 is written with the App key, so Dispatch holds the
// default branch; k5's pass at M2 is written with none, so whether M2 holds M1 is the one fact no
// write stored. Two fresh servers with the App key share one store and one stand-in GitHub, which
// holds its compare of M2 with M1 until both reads are in. v1 on the first and v2 on the second, each
// with a read-only token, answer M2 at_basis, and GitHub takes exactly one compare, GET
// /repos/acme/widgets/compare/M2...M1?per_page=1&page=2. The two servers' rate counters count every
// request GitHub took under the results caller, for the installation or the App. Two more fresh
// servers then read both routes with no request. The same holds with writer tokens on a second such
// pair.
func TestColdResultsShareFixedCommitMiss(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	installation := strconv.FormatInt(coldInstallations["acme"], 10)
	for pair, token := range []coldToken{coldTokens[1], coldTokens[0]} {
		t.Run(token.name, func(t *testing.T) {
			c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, pair: pair, afterMerge: true})
			rig.recordKeyed(t, c.b, "k6", c.m1)
			atM2 := rig.recordKeyless(t, c.b, "k5", c.m2)
			path := coldComparePath(coldRepo, c.m2, c.m1)
			hold := rig.github.hold(t, path)
			servers := []*coldServer{rig.server(t, nil), rig.server(t, nil)}
			requests := make([]*http.Request, len(servers))
			logged := make([]int, len(servers))
			for index, server := range servers {
				requests[index] = rig.request(t, coldRoutes[index].path(c.b), token.token)
				logged[index] = server.logged.Len()
			}
			mark := rig.github.mark()
			answers := make([]chan *httptest.ResponseRecorder, len(servers))
			for index, server := range servers {
				answered := make(chan *httptest.ResponseRecorder, 1)
				answers[index] = answered
				go func() { answered <- server.rig.Serve(requests[index]) }()
			}
			testwait.Receive(t, "a compare of M2 with M1 to reach GitHub", hold.entered)
			_, _ = testwait.Within(hold.entered, coldSecondCompareWait)
			hold.release()
			reads := make([]coldRead, len(servers))
			for index, server := range servers {
				what := fmt.Sprintf("the %s read of %s with %s on server %d", coldRoutes[index].name, c.b, token.name, index+1)
				reads[index] = coldAnswered(t, server, what, coldRoutes[index].path(c.b), testwait.Receive(t, what, answers[index]), logged[index])
			}
			sent := rig.github.since(mark)
			for _, read := range reads {
				coldStands(t, read, "k5", atM2, c.m2, "at_basis", "")
			}
			if compares := coldCompares(sent); len(compares) != 1 || compares[0].Path != path || compares[0].Query != "per_page=1&page=2" {
				t.Errorf("the two reads at once sent the compares %s, want the one GET %s?per_page=1&page=2; they sent %s",
					coldRequestsText(compares), path, coldRequestsText(sent))
			}
			if counted := servers[0].calls.resultsOf(installation) + servers[1].calls.resultsOf(installation); counted != len(sent) {
				t.Errorf("the two servers counted %d calls under the results caller for installation %s or the App, want the %d GitHub took (%s); they counted %s and %s",
					counted, installation, len(sent), coldRequestsText(sent), servers[0].calls.text(), servers[1].calls.text())
			}
			for _, route := range coldRoutes {
				read := rig.read(t, rig.server(t, nil), route.path(c.b), token.token,
					fmt.Sprintf("the %s read of %s with %s on a fresh server once the pair is stored", route.name, c.b, token.name))
				coldNoSends(t, read)
				coldStands(t, read, "k5", atM2, c.m2, "at_basis", "")
			}
		})
	}
}

func TestColdResultsNeverCompareAStoredRefAsACommit(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	rig.recordKeyed(t, c.b, "k6", c.m1)
	atM2 := rig.recordKeyless(t, c.b, "k5", c.m2)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update pull_request_heads set merge_commit_sha = 'main'
		where repo = $1 and number = 51
	`, coldRepo); err != nil {
		t.Fatalf("leave a mutable ref in the stored merge row: %v", err)
	}
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atM2, c.m2, "unknown", "not_recorded")
	})
}

// TestColdResultsComparisonBudgetExhausted: Dispatch sends at most 60 REST requests an hour for
// the comparisons a results read misses, across the App's installations and its processes.
//   - share: issue B of acme/widgets and issue B of bolt/gadgets each merged once (M1) and each has
//     the default branch stored. Each read adds one pass of k5 at a fresh commit of main X, written
//     with no App key, so the one fact the read lacks is whether X holds M1. The reads alternate
//     between two servers and the two repositories, each with a read-only token, until GitHub has
//     taken 60 requests from them, token requests included, and never more. The read of a further
//     fresh pair then answers it unknown for comparison_budget_spent and sends nothing, and the pairs
//     earlier reads stored answer at_basis with no request.
//   - deadline: on a store of its own, so its share is fresh, a server whose GitHub requests end after
//     2 s reads a pair whose compare GitHub holds past that bound. M2 reads unknown for read_failed,
//     the cause line names the compare's deadline, GitHub took that one compare and nothing after the
//     read answered, and commit_holds holds no answer for the pair.
func TestColdResultsComparisonBudgetExhausted(t *testing.T) {
	t.Parallel()
	t.Run("share", func(t *testing.T) {
		t.Parallel()
		coldShareSpent(t)
	})
	t.Run("deadline", func(t *testing.T) {
		t.Parallel()
		coldPairPastTheDeadline(t)
	})
}

type coldAsked struct {
	commit, result string
	stored         bool
}

func coldShareSpent(t *testing.T) {
	t.Helper()
	rig := newColdRig(t)
	cases := []coldCase{
		seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true}),
		seedColdCase(t, coldFixture{rig: rig, repo: coldOtherRepo, afterMerge: true}),
	}
	for _, c := range cases {
		rig.recordKeyed(t, c.b, "k6", c.m1)
	}
	servers := []*coldServer{rig.server(t, nil), rig.server(t, nil)}
	asked := make([][]coldAsked, len(cases))
	fresh := func(index int) coldAsked {
		c := cases[index]
		commit := c.m2
		if len(asked[index]) > 0 {
			commit = rig.land(t, c)
		}
		return coldAsked{commit: commit, result: rig.recordKeyless(t, c.b, "k5", commit)}
	}
	sent, compares, reads := 0, map[string]int{}, 0
	for ; sent < coldShareSends; reads++ {
		if reads == coldShareReads {
			t.Fatalf("%d reads of a fresh pair each sent GitHub %d requests in all, short of %d", reads, sent, coldShareSends)
		}
		index, server := (reads/2)%len(cases), reads%len(servers)
		c := cases[index]
		pair := fresh(index)
		read := rig.read(t, servers[server], coldRoutes[0].path(c.b), coldReader,
			fmt.Sprintf("read %d, of %s's fresh pair %s...%s on server %d", reads+1, c.repo, pair.commit, c.m1, server+1))
		if len(read.sent) == 0 {
			t.Errorf("%s sent GitHub nothing with %d requests sent before it, want its pair's compare", read.what, sent)
		}
		sent += len(read.sent)
		if sent > coldShareSends {
			t.Errorf("%s brought the reads' GitHub requests to %d, past the hour's %d: %s", read.what, sent, coldShareSends, coldRequestsText(read.sent))
		}
		for _, compare := range coldCompares(read.sent) {
			compares[strings.Split(compare.Path, "/")[2]]++
		}
		pair.stored = coldStandsAnswer(read, "k5", pair.result) == "at_basis"
		asked[index] = append(asked[index], pair)
	}
	for owner := range coldInstallations {
		if compares[owner] == 0 {
			t.Errorf("the reads sent no compare of %s's repository, want each installation's share counted: %v", owner, compares)
		}
	}

	index := (reads / 2) % len(cases)
	c := cases[index]
	further := fresh(index)
	read := rig.read(t, servers[reads%len(servers)], coldRoutes[0].path(c.b), coldReader,
		fmt.Sprintf("the read of %s's further fresh pair %s...%s once the hour's share is spent", c.repo, further.commit, c.m1))
	coldNoSends(t, read)
	coldStands(t, read, "k5", further.result, further.commit, "unknown", "comparison_budget_spent")
	coldStoredPairs(t, read, asked[index])

	other := (index + 1) % len(cases)
	stored := rig.read(t, servers[(reads+1)%len(servers)], coldRoutes[0].path(cases[other].b), coldReader,
		fmt.Sprintf("the read of %s's stored pairs once the hour's share is spent", cases[other].repo))
	coldNoSends(t, stored)
	coldStoredPairs(t, stored, asked[other])
}

func coldStoredPairs(t *testing.T, read coldRead, asked []coldAsked) {
	t.Helper()
	stored := 0
	for _, pair := range asked {
		if pair.stored {
			stored++
			coldStands(t, read, "k5", pair.result, pair.commit, "at_basis", "")
		}
	}
	if stored == 0 {
		t.Errorf("%s: no earlier read of the issue answered its pair at_basis, so no stored pair is read", read.what)
	}
}

func coldStandsAnswer(read coldRead, block, resultID string) string {
	for _, result := range read.checks[block].Results {
		if result.ID == resultID && result.CommitStands != nil {
			return result.CommitStands.Answer
		}
	}
	return ""
}

func coldPairPastTheDeadline(t *testing.T) {
	t.Helper()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	rig.recordKeyed(t, c.b, "k6", c.m1)
	atM2 := rig.recordKeyless(t, c.b, "k5", c.m2)
	path := coldComparePath(coldRepo, c.m2, c.m1)
	rig.github.hold(t, path)
	server := rig.server(t, func(options *testserver.TestServerOptions) { options.GitHubRequestTimeout = coldRequestTimeout })
	read := rig.read(t, server, coldRoutes[0].path(c.b), coldWriter,
		fmt.Sprintf("the read of %s whose compare of M2 with M1 GitHub holds past %s", c.b, coldRequestTimeout))
	answered := rig.github.mark()
	coldStands(t, read, "k5", atM2, c.m2, "unknown", "read_failed")
	coldCause(t, read, causeWant{dependency: "a merge a commit holds",
		fields: map[string]any{"repo": coldRepo, "commit": c.m2, "merge": c.m1}, errorPart: "deadline exceeded"})
	if compares := coldCompares(read.sent); len(compares) != 1 || compares[0].Path != path {
		t.Errorf("%s sent the compares %s, want the one compare %s; it sent %s", read.what, coldRequestsText(compares), path, coldRequestsText(read.sent))
	}
	var answers int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3
	`, coldRepo, c.m2, c.m1).Scan(&answers); err != nil {
		t.Fatalf("count commit_holds' answers for %s holding %s: %v", c.m2, c.m1, err)
	}
	if answers != 0 {
		t.Errorf("%s stored %d answers of whether %s holds %s, want none", read.what, answers, c.m2, c.m1)
	}
	if after := rig.github.since(answered); len(after) != 0 {
		t.Errorf("GitHub took %d requests after %s answered, want none: %s", len(after), read.what, coldRequestsText(after))
	}
}
