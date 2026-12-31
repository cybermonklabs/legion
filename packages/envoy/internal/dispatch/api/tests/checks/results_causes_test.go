//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func captureProductionLog(t *testing.T) *logtest.Buffer {
	t.Helper()
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, logging.NewCloudHandler(logged))
	testcleanup.Add(t, accesslog.SetOutput(logged))
	return logged
}

type loggedRead struct {
	logID  string
	causes []map[string]string
}

func loggedReadOf(t *testing.T, logged *logtest.Buffer, issue string, nth int) loggedRead {
	t.Helper()
	causes := map[string][]map[string]string{}
	var reads []string
	for _, line := range logtest.JSONLines(t, logged.String()) {
		fields := map[string]string{}
		for name, value := range line {
			fields[name] = fmt.Sprint(value)
		}
		switch {
		case fields["dependency"] != "":
			causes[fields["log_id"]] = append(causes[fields["log_id"]], fields)
		case fields["message"] == accesslog.Message && fields["path"] == "/api/v1/issues/"+issue+"/results":
			reads = append(reads, fields["log_id"])
		}
	}
	if len(reads) <= nth || reads[nth] == "" || len(causes[reads[nth]]) == 0 {
		t.Fatalf("the results reads of %s have the log ids %q and the log holds the causes %v, want a cause of read %d", issue, reads, causes, nth)
	}
	return loggedRead{logID: reads[nth], causes: causes[reads[nth]]}
}

type wantedCause struct {
	fields map[string]string
	reason string
}

const (
	reasonServerError = "upstream_status=500"
	reasonBadGateway  = "upstream_status=502"
	reasonUnseen      = "github_access=the GitHub App cannot read the repository"
)

func (r loggedRead) wantCause(t *testing.T, fields map[string]string, reason string) {
	t.Helper()
	r.wantCauses(t, wantedCause{fields, reason})
}

func (r loggedRead) wantCauses(t *testing.T, want ...wantedCause) {
	t.Helper()
	if len(r.causes) != len(want) {
		t.Fatalf("the read logged the causes %v, want %v", r.causes, want)
	}
	for index, cause := range want {
		got := maps.Clone(r.causes[index])
		field, value, _ := strings.Cut(cause.reason, "=")
		if got[field] != value || got["site"] == "" {
			t.Errorf("the cause %v does not give %s and its site", got, cause.reason)
		}
		for _, name := range []string{"time", "severity", "message", "log_id", "error_types", "site", field} {
			delete(got, name)
		}
		if !maps.Equal(got, cause.fields) {
			t.Errorf("the read's cause names %v, want %v", got, cause.fields)
		}
	}
}

func commitPullsCause(commit string) map[string]string {
	return map[string]string{"dependency": "the pull requests of a commit", "repo": parityRepo, "commit": commit}
}

func attributionCause(repo, head string) map[string]string {
	return map[string]string{"dependency": "the attribution of a pull request", "repo": repo, "number": "62", "head": head}
}

func unheadedRig(t *testing.T, appKey string) *discoveryRig {
	t.Helper()
	rig, _ := newDiscoveryIssue(t, appKey, false)
	rig.recordUnheaded(t)
	return rig
}

func oneResultRig(t *testing.T, appKey, block, check, commit string) *discoveryRig {
	t.Helper()
	rig := newDiscoveryRig(t, appKey, "CSE")
	rig.Upload(t, block)
	rig.Record(t, check+"'s pass", check, "pass", commit)
	return rig
}

func alterStored(t *testing.T, rig *discoveryRig, statement string, args ...any) {
	t.Helper()
	if _, err := rig.stack.rig.Database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func TestAResultsReadLogsWhatItCouldNotLearn(t *testing.T) {
	// Not parallel: it replaces the default logger.
	appKey := apitest.FixtureAppPEM(t)
	for _, row := range []struct {
		name   string
		rig    func(t *testing.T) *discoveryRig
		want   map[string]string
		reason string
	}{
		{"GitHub answers a commit's pull requests 502", func(t *testing.T) *discoveryRig {
			rig := unheadedRig(t, appKey)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
			return rig
		}, commitPullsCause(unheadedCommit), reasonBadGateway},
		{"GitHub does not list a pull request's commits", func(t *testing.T) *discoveryRig {
			rig := unheadedRig(t, appKey)
			rig.namesUnattributedPull()
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
			return rig
		}, attributionCause(parityRepo, unheadedCommit), reasonServerError},
		{"a stored head has incomplete attribution", func(t *testing.T) *discoveryRig {
			rig := unheadedRig(t, appKey)
			rig.storeHead(t, parityRepo, 62, "", false)
			return rig
		}, attributionCause(parityRepo, unheadedCommit), "stored_incomplete=attribution"},
		{"the database does not answer the heads stored at a commit", func(t *testing.T) *discoveryRig {
			rig := unheadedRig(t, appKey)
			(*api.ServerStoredHeadsReadContextForTest(rig.served)) = func(ctx context.Context, _, sha string) context.Context {
				if sha != unheadedCommit {
					return ctx
				}
				failing, cancel := context.WithCancel(ctx)
				cancel()
				return failing
			}
			return rig
		}, map[string]string{"dependency": "the stored pull request heads of a commit", "repo": parityRepo, "commit": unheadedCommit}, "sentinels=[context.Canceled]"},
		{"the database does not answer which merges contain each other", func(t *testing.T) *discoveryRig {
			rig := oneResultRig(t, appKey, parityAfterMergeCheck, "m1", apitest.IntegrationCommit)
			rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
			apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
			apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 52, apitest.NewHeadCommit, rig.issue, "main", apitest.BaseMergeCommit)
			alterStored(t, rig, `alter table commit_holds rename to commit_holds_unreadable`)
			return rig
		}, map[string]string{"dependency": "which merges of a repository contain each other", "repo": parityRepo}, "pg_code=42P01"},
		{"GitHub does not answer a merged pull request stored without its merge time", func(t *testing.T) *discoveryRig {
			rig := newDiscoveryRig(t, appKey, "CSE")
			rig.Upload(t, parityBeforeMergeCheck)
			apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
			apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 52, apitest.NewHeadCommit, rig.issue, "main", apitest.BaseMergeCommit)
			rig.Record(t, passAtHead, "k1", "pass", apitest.HeadCommit)
			alterStored(t, rig, `update pull_request_heads set merged_at = null, attribution_rule = $1 where number = 51`, delivery.AttributionRuleVersion-1)
			rig.github.Answer(parityPull+" of "+parityRepo, discoveryBadGateway)
			return rig
		}, map[string]string{"dependency": "a merged pull request", "repo": parityRepo, "number": "51"}, reasonBadGateway},
		{"GitHub does not answer the repository's default branch", func(t *testing.T) *discoveryRig {
			rig := unheadedRig(t, appKey)
			rig.github.Answer(parityRepository+" of "+parityRepo, discoveryServerError)
			return rig
		}, map[string]string{"dependency": "the default branch of a repository", "repo": parityRepo}, reasonServerError},
		{"GitHub does not compare a commit with the branch", func(t *testing.T) *discoveryRig {
			rig := oneResultRig(t, appKey, apitest.ParityDefaultBranchCheck, "d1", apitest.MergeCommit)
			rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusBadGateway, "" })
			return rig
		}, map[string]string{"dependency": "whether a commit is on a branch", "repo": parityRepo, "branch": "main", "commit": apitest.MergeCommit}, reasonBadGateway},
		{"GitHub does not answer whether a commit holds the merge", func(t *testing.T) *discoveryRig {
			rig := oneResultRig(t, appKey, parityAfterMergeCheck, "m1", apitest.IntegrationCommit)
			apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
			rig.stack.github.answersCompare(func(base, _ string) (int, string) {
				if base == "main" {
					return http.StatusOK, "behind"
				}
				return http.StatusBadGateway, ""
			})
			return rig
		}, map[string]string{"dependency": "whether a commit holds a merge", "repo": parityRepo, "commit": apitest.IntegrationCommit, "merge": apitest.MergeCommit}, reasonBadGateway},
	} {
		for _, caller := range discoveryCallers {
			t.Run(row.name+", read by "+caller.who, func(t *testing.T) {
				rig := row.rig(t)
				logged := captureProductionLog(t)
				read, _ := rig.Read(t, caller, "the read whose dependency fails")
				if summary := rig.summary(read); !strings.Contains(summary, model.PassStandsUnknown) {
					t.Fatalf("the read answered %s, want an answer that is not known", summary)
				}
				loggedReadOf(t, logged, rig.issue, 0).wantCause(t, row.want, row.reason)
			})
		}
	}

	for _, row := range []struct {
		name, dependency, reason string
		serve                    func(t *testing.T) (http.Handler, *store.Store)
	}{
		{"GitHub does not list a commit's check runs", "the check runs of a commit", "upstream_status=422", func(t *testing.T) (http.Handler, *store.Store) {
			handler, database, _ := resultsLegacyOfHeads(t, map[string]bool{parityRepo: true}, newLegacyEachHeadGitHub())
			return handler, database
		}},
		{"the database does not answer the CI record", "Dispatch's CI record of a commit", "error_types=[*errors.errorString]", func(t *testing.T) (http.Handler, *store.Store) {
			options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{parityRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.CiEvidence = apitest.FailingCIEvidence{}
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, options)
			return handler, database
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database := row.serve(t)
			issue := testserver.IssueInRepository(t, handler, "CSC", parityRepo, "A check CI proves").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept))
			apitest.WriteHead(t, database, parityRepo, 70, apitest.HeadCommit, "open", issue)
			logged := captureProductionLog(t)
			if unread := ciUnreadOf(t, handler, "/api/v1/issues/"+issue+"/results", "c1"); unread != "true" {
				t.Fatalf("c1 reads ci_unread %q, want true", unread)
			}
			loggedReadOf(t, logged, issue, 0).wantCause(t,
				map[string]string{"dependency": row.dependency, "repo": parityRepo, "commit": apitest.HeadCommit}, row.reason)
		})
	}
}

func TestAForkAndItsParentAtOneNumberAreTwoCauses(t *testing.T) {
	// Not parallel: it replaces the default logger.
	rig := unheadedRig(t, apitest.FixtureAppPEM(t))
	rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+
		","+strings.Trim(apitest.ParityParentPull(62, pastHeadCommit, "tidy"), "[]")+"]"))
	rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
	rig.github.Answer(messagesKey(apitest.ParityParentRepo, 62), discoveryRefused)
	logged := captureProductionLog(t)
	rig.Read(t, discoveryWriter, "the read whose commit heads neither pull request")
	refused := attributionCause(apitest.ParityParentRepo, pastHeadCommit)
	refused["upstream_status"] = "403"
	loggedReadOf(t, logged, rig.issue, 0).wantCauses(t,
		wantedCause{attributionCause(parityRepo, pastHeadCommit), reasonServerError},
		wantedCause{refused, reasonUnseen})
}

func TestAResultsReadNamesTheEarlierFailedReadItAnswersFrom(t *testing.T) {
	// Not parallel: it replaces the default logger.
	appKey := apitest.FixtureAppPEM(t)
	for _, row := range []struct {
		name   string
		rig    func(t *testing.T) *discoveryRig
		want   map[string]string
		reason string
	}{
		{"a commit's pull requests, which GitHub answered 502", func(t *testing.T) *discoveryRig {
			rig := unheadedRig(t, appKey)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
			return rig
		}, commitPullsCause(unheadedCommit), reasonBadGateway},
		{"a commit's pull requests, one of them attributed without its commits", func(t *testing.T) *discoveryRig {
			rig := unheadedRig(t, appKey)
			rig.namesPullPast()
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
			return rig
		}, commitPullsCause(unheadedCommit), reasonServerError},
		{"the default branch of a repository the App cannot see", func(t *testing.T) *discoveryRig {
			rig := oneResultRig(t, appKey, apitest.ParityDefaultBranchCheck, "d1", apitest.MergeCommit)
			rig.github.Answer(parityRepository+" of "+parityRepo, discoveryAnswer{status: http.StatusNotFound, body: `{"message":"Not Found"}`})
			return rig
		}, map[string]string{"dependency": "the default branch of a repository", "repo": parityRepo}, reasonUnseen},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := row.rig(t)
			logged := captureProductionLog(t)
			rig.Read(t, discoveryWriter, "the read that fails")
			want := maps.Clone(row.want)
			want["earlier_read"] = loggedReadOf(t, logged, rig.issue, 0).logID
			rig.clock.advance(time.Minute)
			for index, caller := range discoveryCallers {
				rig.Read(t, caller, "a read that answers from the failed one")
				loggedReadOf(t, logged, rig.issue, index+1).wantCause(t, want, row.reason)
			}
		})
	}
}

func TestAResultsReadNamesTheReadThatLeftAStoredHeadIncomplete(t *testing.T) {
	// Not parallel: it replaces the default logger.
	rig := unheadedRig(t, apitest.FixtureAppPEM(t))
	rig.namesPullPast()
	rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
	rig.github.Answer(pullsKey(parityRepo, pastHeadCommit), discoveryAnswered("[]"))
	other := *rig
	other.issue = testserver.IssueInRepository(t, rig.stack.rig.Handler, "CSI", parityRepo, "Work at the stored head").Key
	other.Upload(t, parityBeforeMergeCheck)
	other.Record(t, "the pass at the stored head", "k1", "pass", pastHeadCommit)
	logged := captureProductionLog(t)
	rig.Read(t, discoveryWriter, "the read that stores the head without its commit messages")
	want := attributionCause(parityRepo, pastHeadCommit)
	want["earlier_read"] = loggedReadOf(t, logged, rig.issue, 0).logID
	other.Read(t, discoveryWriter, "the read at the stored head")
	loggedReadOf(t, logged, other.issue, 0).wantCause(t, want, "stored_incomplete=attribution")
}

func TestOverlappingResultsReadsEachLogTheirOwnCause(t *testing.T) {
	// Not parallel: it replaces the default logger.
	rig := newDiscoveryRig(t, apitest.FixtureAppPEM(t), "CSO")
	rig.Upload(t, parityBeforeMergeCheck)
	other := *rig
	other.issue = testserver.IssueInRepository(t, rig.stack.rig.Handler, "CSP", parityRepo, "Work at another commit").Key
	other.Upload(t, parityBeforeMergeCheck)
	reads := []struct {
		rig    *discoveryRig
		commit string
		answer discoveryAnswer
		reason string
	}{
		{rig, unheadedCommit, discoveryServerError, reasonServerError},
		{&other, secondUnheadedCommit, discoveryRefused, reasonUnseen},
	}
	for _, read := range reads {
		read.rig.Record(t, "the pass at "+read.commit, "k1", "pass", read.commit)
	}
	gate := newPullsGate()
	rig.github.Holds(gate.Hold)
	logged := captureProductionLog(t)
	first := rig.start(t, t.Context(), discoveryWriter)
	testwait.Receive(t, "the first read's commit to reach GitHub", gate.arrived)
	second := other.start(t, t.Context(), discoveryWriter)
	testwait.Receive(t, "the second read's commit to reach GitHub", gate.arrived)
	for _, read := range reads {
		gate.Answer(read.commit, &read.answer)
	}
	rig.Finish(t, testwait.Receive(t, "the first read to answer", first), discoveryWriter, "the first read")
	other.Finish(t, testwait.Receive(t, "the second read to answer", second), discoveryWriter, "the second read")
	gate.Release()

	for _, read := range reads {
		failed := loggedReadOf(t, logged, read.rig.issue, 0)
		want := commitPullsCause(read.commit)
		failed.wantCause(t, want, read.reason)
		read.rig.Read(t, discoveryWriter, "the issue's next read")
		want["earlier_read"] = failed.logID
		loggedReadOf(t, logged, read.rig.issue, 1).wantCause(t, want, read.reason)
	}
}
