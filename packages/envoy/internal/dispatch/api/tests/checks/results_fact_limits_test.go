//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const factLimitsRepo = "acme/widgets"

// factLimitsCommit is the commit of a d1 result, one of a few the tests record. n is 0 to 5, so
// that the commit is one hex digit 40 times.
func factLimitsCommit(n int) string {
	return strings.Repeat(fmt.Sprintf("%x", 0xa+n), 40)
}

type factLimitsRig struct {
	handler  http.Handler
	database *store.Store
	github   *githubtest.Counter
	issue    string
}

// newFactLimitsRig is a server whose GitHub answers each compare with answer, an issue in
// acme/widgets whose d1 checks a result's commit is on the default branch, and d1 results at
// commits.
func newFactLimitsRig(t *testing.T, project string, answer func(base, head string) (int, string), commits ...string) *factLimitsRig {
	t.Helper()
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{factLimitsRepo: true}, nil, "main", answer)
	return startFactLimitsRig(t, options, github, project, commits...)
}

func startFactLimitsRig(t *testing.T, options testserver.TestServerOptions, github *githubtest.Counter, project string, commits ...string) *factLimitsRig {
	t.Helper()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
	issue := testserver.IssueInRepository(t, handler, project, factLimitsRepo, "Results whose facts a limit keeps").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.ParityDefaultBranchCheck)
	rig := &factLimitsRig{handler: handler, database: database, github: github, issue: issue}
	for _, commit := range commits {
		rig.record(t, commit)
	}
	return rig
}

func (r *factLimitsRig) record(t *testing.T, commit string) {
	t.Helper()
	if response := testserver.RecordResult(t, r.handler, r.issue, apitest.ResultBody("d1", "pass", commit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("record d1's pass at %s: status=%d body=%s", commit, response.Code, response.Body.String())
	}
}

// read reads the results on route and answers how d1's result at each commit stands, and the
// GitHub requests the read made.
func (r *factLimitsRig) read(t *testing.T, route testserver.CiReadsRoute) (map[string]string, []githubtest.Request) {
	t.Helper()
	before := len(r.github.Requests())
	stands := map[string]string{}
	for _, result := range route.Checks(t, r.handler, r.issue)["d1"].Results {
		if result.CommitStands == nil {
			t.Fatalf("%s: d1's result at %s carries no commit_stands", route.Name, result.CommitSHA)
		}
		stands[result.CommitSHA] = result.CommitStands.Answer
	}
	return stands, r.github.Requests()[before:]
}

func comparesOf(requests []githubtest.Request) map[string]int {
	return comparesIn(requests, factLimitsRepo)
}

func comparesIn(requests []githubtest.Request, repo string) map[string]int {
	compares := map[string]int{}
	for _, request := range requests {
		if basehead, compared := strings.CutPrefix(request.Path, "/repos/"+repo+"/compare/"); compared {
			_, head, _ := strings.Cut(basehead, "...")
			compares[head]++
		}
	}
	return compares
}

func (r *factLimitsRig) shareSends(t *testing.T, share string) int {
	t.Helper()
	var sends int
	if err := r.database.Pool.QueryRow(context.Background(), `
		select coalesce((select cardinality(array(select send from unnest(sends) send where send > clock_timestamp() - interval '1 hour'))
			from github_send_allowances where name = $1), 0)`, share).Scan(&sends); err != nil {
		t.Fatalf("read the sends of the share %s: %v", share, err)
	}
	return sends
}

func carried(string, string) (int, string) { return http.StatusOK, "behind" }

// spendFacts fills installation's facts share for the hour with sends a minute old.
func (r *factLimitsRig) spendFacts(t *testing.T, installation int64) {
	t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `
		insert into github_send_allowances (name, sends)
		select $1, array(select clock_timestamp() - interval '1 minute' from generate_series(1, $2::int))`,
		delivery.ResultsAllowance(r.database.Pool, delivery.ResultsFactShare, installation).Name, delivery.ResultsFactSendsPerHour); err != nil {
		t.Fatalf("spend installation %d's facts share: %v", installation, err)
	}
}

// While the hour's facts share of acme/widgets' installation (77) is spent, a results read of
// either route sends GitHub nothing and answers d1's result unknown; once the share frees sends,
// the next read reads the fact, and every request it made (the repository read, the compare and
// any token request) is one send of the share.
func TestAResultsReadSendsNothingWhileTheFactsShareIsSpent(t *testing.T) {
	t.Parallel()
	commit := factLimitsCommit(1)
	rig := newFactLimitsRig(t, "FLSPENT", carried, commit)
	share := delivery.ResultsAllowance(rig.database.Pool, delivery.ResultsFactShare, 77).Name
	rig.spendFacts(t, 77)
	for _, route := range testserver.CiReadsRoutes {
		stands, requests := rig.read(t, route)
		if len(requests) != 0 || stands[commit] != model.CommitUnknown {
			t.Fatalf("%s with the share spent: d1 stands %q after the requests %+v, want unknown and no request", route.Name, stands[commit], requests)
		}
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `delete from github_send_allowances where name = $1`, share); err != nil {
		t.Fatal(err)
	}
	stands, requests := rig.read(t, testserver.CiReadsRoutes[0])
	if stands[commit] != model.CommitAtBasis || comparesOf(requests)[commit] != 1 {
		t.Fatalf("with the share free: d1 stands %q after the requests %+v, want at_basis after one compare", stands[commit], requests)
	}
	if sends := rig.shareSends(t, share); sends != len(requests) {
		t.Fatalf("the facts share %s holds %d sends, want the read's %d requests: %+v", share, sends, len(requests), requests)
	}
	if stands, requests := rig.read(t, testserver.CiReadsRoutes[1]); stands[commit] != model.CommitAtBasis || len(requests) != 0 {
		t.Fatalf("v2 after the stored answer: d1 stands %q after the requests %+v, want at_basis and no request", stands[commit], requests)
	}
}

// GitHub counts each installation's requests against that installation's own hour, and so do the
// results shares: while installation 77's facts share is spent, a results read of an issue whose
// repository is on installation 88 still reads its fact and answers, every request it made a send
// of installation 88's share; a read of an issue in acme/widgets, on installation 77, sends nothing
// and answers unknown.
func TestOneInstallationsSpentShareKeepsNoOtherInstallationsReadFromGitHub(t *testing.T) {
	t.Parallel()
	const otherRepo = "acme/gadgets"
	commit := factLimitsCommit(0)
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{factLimitsRepo: true, otherRepo: true}, nil, "main", carried,
		apitest.GitHubRoute{Pattern: "GET /repos/" + otherRepo + "/installation", Handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"id":88,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
		}},
		apitest.GitHubRoute{Pattern: "POST /app/installations/88/access_tokens", Handler: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_fake_88","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
		}})
	spent := startFactLimitsRig(t, options, github, "FLINSTA", commit)
	other := &factLimitsRig{handler: spent.handler, database: spent.database, github: github,
		issue: testserver.IssueInRepository(t, spent.handler, "FLINSTB", otherRepo, "Results on another installation").Key}
	apitest.UploadDocument(t, other.handler, "/api/v1/issues/"+other.issue, "verification.md", apitest.ParityDefaultBranchCheck)
	other.record(t, commit)
	spent.spendFacts(t, 77)
	stands, requests := other.read(t, testserver.CiReadsRoutes[0])
	if stands[commit] != model.CommitAtBasis || comparesIn(requests, otherRepo)[commit] != 1 {
		t.Fatalf("with installation 77's share spent, a read in %s on installation 88: d1 stands %q after the requests %+v, want at_basis after one compare",
			otherRepo, stands[commit], requests)
	}
	share := delivery.ResultsAllowance(other.database.Pool, delivery.ResultsFactShare, 88).Name
	if sends := other.shareSends(t, share); sends != len(requests) {
		t.Fatalf("installation 88's facts share %s holds %d sends, want the read's %d requests: %+v", share, sends, len(requests), requests)
	}
	if stands, requests := spent.read(t, testserver.CiReadsRoutes[0]); len(requests) != 0 || stands[commit] != model.CommitUnknown {
		t.Fatalf("a read in %s on installation 77, whose share is spent: d1 stands %q after the requests %+v, want unknown and no request",
			factLimitsRepo, stands[commit], requests)
	}
}

// Below 2,000 requests left on the installation, as GitHub's last answer to the process named, a
// results read sends no compare and answers d1's result unknown; at 2,000 it sends the compare.
func TestAResultsReadSendsNothingBelowTheInstallationsFloor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		left     int
		compares int
		stands   string
	}{
		{left: delivery.ResultsInstallationFloor - 1, compares: 0, stands: model.CommitUnknown},
		{left: delivery.ResultsInstallationFloor, compares: 1, stands: model.CommitAtBasis},
	} {
		t.Run(fmt.Sprintf("%d left", row.left), func(t *testing.T) {
			t.Parallel()
			commit := factLimitsCommit(2)
			rate := func(w http.ResponseWriter) {
				w.Header().Set("X-RateLimit-Limit", "15000")
				w.Header().Set("X-RateLimit-Remaining", fmt.Sprint(row.left))
				w.Header().Set("X-RateLimit-Used", fmt.Sprint(15000-row.left))
				w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(30*time.Minute).Unix()))
				w.Header().Set("X-RateLimit-Resource", "core")
			}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
			})
			mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(apitest.PastTheRun).Format(time.RFC3339))
			})
			mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
				name := r.PathValue("owner") + "/" + r.PathValue("repo")
				repositoryID, _ := apitest.TestPullIDs(name, 0)
				rate(w)
				fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, repositoryID, name)
			})
			mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
				rate(w)
				fmt.Fprint(w, `{"status":"behind"}`)
			})
			github := githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
			options := testserver.TestServerOptions{App: &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: github.URL(), GithubRate: githubrate.NewCounter()}
			rig := startFactLimitsRig(t, options, github, "FLFLOOR", commit)
			stands, requests := rig.read(t, testserver.CiReadsRoutes[0])
			if comparesOf(requests)[commit] != row.compares || stands[commit] != row.stands {
				t.Fatalf("with %d left: d1 stands %q after the requests %+v, want %q after %d compares", row.left, stands[commit], requests, row.stands, row.compares)
			}
		})
	}
}

// A results read stops asking GitHub at its time limit (delivery.ResultsFactStop): the answers it
// read before stay stored, the result whose compare the limit cut answers unknown, and the next
// read sends a compare only for the results the first left unknown. Not parallel: it shortens the
// process's time limit.
func TestAResultsReadKeepsWhatItStoredWhenItsTimeLimitEndsIt(t *testing.T) {
	defer func(stop time.Duration) { delivery.ResultsFactStop = stop }(delivery.ResultsFactStop)
	delivery.ResultsFactStop = 2 * time.Second
	quick, slow := factLimitsCommit(3), factLimitsCommit(4)
	var hang atomic.Bool
	hang.Store(true)
	release := make(chan struct{})
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{factLimitsRepo: true}, nil, "main",
		func(_, head string) (int, string) {
			if head == slow && hang.Load() {
				select {
				case <-release:
				case <-time.After(15 * time.Second):
				}
			}
			return http.StatusOK, "behind"
		})
	t.Cleanup(func() { close(release) })
	rig := startFactLimitsRig(t, options, github, "FLSTOP", quick, slow)
	began := time.Now()
	first, firstRequests := rig.read(t, testserver.CiReadsRoutes[0])
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("the first read took %s: its time limit of %s did not end the compare that hangs for 15 s", took, delivery.ResultsFactStop)
	}
	if first[quick] != model.CommitAtBasis || first[slow] != model.CommitUnknown {
		t.Fatalf("the first read answered %q at the quick compare and %q at the hanging one, want at_basis and unknown; requests %+v",
			first[quick], first[slow], firstRequests)
	}
	hang.Store(false)
	delivery.ResultsFactStop = 40 * time.Second
	second, secondRequests := rig.read(t, testserver.CiReadsRoutes[0])
	for _, commit := range []string{quick, slow} {
		want := 0
		if commit == slow {
			want = 1
		}
		if got := comparesOf(secondRequests)[commit]; got != want || second[commit] != model.CommitAtBasis {
			t.Fatalf("the second read sent %d compares for %s (first read: %q) and answers %q, want %d and at_basis; requests %+v",
				got, commit, first[commit], second[commit], want, secondRequests)
		}
	}
}

// Two results reads that miss the same fact at once send GitHub one compare between them.
func TestTwoResultsReadsOfOneMissingFactSendOneRequest(t *testing.T) {
	t.Parallel()
	commit := factLimitsCommit(5)
	asked := make(chan struct{}, 4)
	release := make(chan struct{})
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{factLimitsRepo: true}, nil, "main",
		func(_, head string) (int, string) {
			if head == commit {
				asked <- struct{}{}
				<-release
			}
			return http.StatusOK, "behind"
		})
	rig := startFactLimitsRig(t, options, github, "FLSHARE", commit)
	before := len(github.Requests())
	go func() {
		select {
		case <-asked:
			time.Sleep(time.Second)
		case <-time.After(30 * time.Second):
		}
		close(release)
	}()
	answers := make([]map[string]string, 2)
	t.Run("two reads at once", func(t *testing.T) {
		for index := range answers {
			t.Run(fmt.Sprint(index), func(t *testing.T) {
				t.Parallel()
				answers[index], _ = rig.read(t, testserver.CiReadsRoutes[0])
			})
		}
	})
	if compares := comparesOf(github.Requests()[before:])[commit]; compares != 1 {
		t.Fatalf("two reads of one missing fact sent %d compares, want 1", compares)
	}
	for index, answer := range answers {
		if answer[commit] != model.CommitAtBasis {
			t.Fatalf("read %d answers %q, want at_basis", index, answer[commit])
		}
	}
}

// A writer's results read whose time limit ends its read of a commit's pull requests in flight
// answers the result unknown and leaves no claim or failed mark on the commit: the merge gate and
// the close, which read the same process's marks, would take a failed mark as a failed read for
// five minutes. The next read asks GitHub at once. Not parallel: it shortens the process's time
// limit.
func TestARefusedResultsReadLeavesNoFailedMarkOnItsCommit(t *testing.T) {
	defer func(stop time.Duration) { delivery.ResultsFactStop = stop }(delivery.ResultsFactStop)
	delivery.ResultsFactStop = 2 * time.Second
	rig := newDiscoveryRig(t, apitest.FixtureAppPEM(t), "FLMARK")
	rig.Upload(t, parityBeforeMergeCheck)
	rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	key := pullsKey(parityRepo, unheadedCommit)
	held := make(chan struct{}, 1)
	var holding sync.Once
	rig.github.Holds(func(_ http.ResponseWriter, r *http.Request, at string) bool {
		hold := false
		if at == key {
			holding.Do(func() { hold = true })
		}
		if !hold {
			return false
		}
		held <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
		return true
	})
	read, made := rig.Read(t, discoveryWriter, "the read whose time limit ends its read of the commit's pull requests")
	select {
	case <-held:
	default:
		t.Fatalf("the read never asked GitHub for %s, so its time limit could not have ended that read (all it asked: %v)", key, made)
	}
	wantAsked(t, made, key, 1)
	if got := standsText(apitest.ResultRead(t, read, "k1", rig.ids[passAtUnheaded]).CommitStands); !strings.HasPrefix(got, model.CommitUnknown) {
		t.Errorf("with its read ended by the time limit, %s stands %q, want unknown", passAtUnheaded, got)
	}
	if hold := api.ServerCommitPullsForTest(rig.served).Held(parityRepo, unheadedCommit, rig.clock.Now()); hold != delivery.CommitPullUnheld {
		t.Fatalf("the read its time limit ended left the commit's pull requests %s, want unheld, so the next reader asks GitHub at once", hold)
	}
	delivery.ResultsFactStop = 40 * time.Second
	rig.github.Answer(key, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
	read, made = rig.Read(t, discoveryWriter, "the read after the time limit")
	wantAsked(t, made, key, 1)
	rig.wantStands(t, read, "k1", passAtUnheaded, fmt.Sprintf("%s pull request 61 at %.7s", model.CommitAtBasis, unheadedCommit))
}
