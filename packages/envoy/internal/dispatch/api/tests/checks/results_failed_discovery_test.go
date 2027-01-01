//go:build testhooks

package checks_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	unheadedCommit       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	secondUnheadedCommit = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	linkedUnheadedCommit = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
)

const (
	passAtHead     = "k1's pass at the head"
	failAtHead     = "k3's fail at the head"
	passAtUnheaded = "k1's pass at a commit no head names"
	passAtSecond   = "k1's pass at a second commit no head names"
	passAtLinked   = "k1's pass at a commit of the linked repository no head names"
	trunkAtLinked  = "k5's pass at a commit of the linked repository no head names"
)

var (
	notKnownResult = model.CommitUnknown + " (" + model.ReasonReadFailed + ")"
	notKnownPass   = model.PassStandsUnknown + " (" + model.PassStandsReasonReadFailed + ")"
)

// If this test fails because it is brittle, delete it.
func TestAFailedCommitDiscoveryLeavesTheCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)

	t.Run("commit-pulls answers 502 until its retries are spent, so its result and every result no basis names read unknown for read_failed, and so does each check whose heads it could add to", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
			read, asked := rig.Read(t, caller, "the read whose discovery GitHub answers 502")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
			wantAsked(t, asked, pullsKey(parityRepo, secondUnheadedCommit), 1)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("commit-pulls of a linked repository's commit answers 502 until its retries are spent, so its result reads unknown for read_failed and names that repository", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.linksTools(t)
			rig.recordUnheaded(t)
			rig.recordLinked(t)
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)
			read, asked := rig.Read(t, caller, "the read whose discovery of the linked commit GitHub answers 502")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult+" of "+parityLinkedRepo)
			notKnown(t, rig, read, head)
		})
	})

	branchRig := func(t *testing.T, project string) *discoveryRig {
		t.Helper()
		rig := newDiscoveryRig(t, appKey, project, parityBeforeMergeCheck+"\n"+apitest.ParityDefaultBranchCheck)
		rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
		return rig
	}

	for _, row := range []struct {
		name, verification, check string
		bases                     []string
		nothing                   string
	}{
		{"default_branch with no known merge keeps its default branch and reads unknown for read_failed when commit-pulls exhausts its 502 retries", apitest.ParityDefaultBranchCheck, "d1", []string{"branch main"}, ""},
		{"after_merge with no known merge compares with nothing for read_failed instead of not_merged when commit-pulls exhausts its 502 retries", parityAfterMergeCheck, "m1", nil, model.ReasonReadFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiscoveryRig(t, appKey, "FDB", parityBeforeMergeCheck+"\n"+row.verification)
				rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				const branchPass = "the branch check's pass before the missed merge"
				rig.Record(t, branchPass, row.check, "pass", secondUnheadedCommit)
				rig.stack.github.answersCompare(func(base, head string) (int, string) {
					if base == "main" && head == secondUnheadedCommit {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
				merged := strings.Replace(parityOpenPull(62, unheadedCommit, rig.issue),
					`"state":"open","merged":false`,
					fmt.Sprintf(`"state":"closed","merged":true,"merged_at":"2026-11-20T12:00:00Z","merge_commit_sha":%q`, apitest.MergeCommit), 1)
				rig.stack.github.answersPulls(func(string) string { return merged })
				rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

				read, asked := rig.Read(t, caller, "the read whose failed discovery hides the issue's merge")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
				wantComparedWith(t, read, row.check, row.bases...)
				if nothing := apitest.CheckOf(t, read, row.check).ComparedNothing; nothing != row.nothing {
					t.Errorf("%s compares with nothing for %q, want %q", row.check, nothing, row.nothing)
				}
				rig.wantStands(t, read, row.check, branchPass, notKnownResult)
				wantPass(t, read, row.check, notKnownPass)
			})
		})
	}

	t.Run("default_branch with no known merge reads its own result unknown for read_failed naming no repository when a linked discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDP")
			rig.linksTools(t)
			rig.recordLinked(t)
			rig.Record(t, trunkPass, "d1", "pass", secondUnheadedCommit)
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

			read, asked := rig.Read(t, caller, "the read whose linked discovery may hide the issue's first merge")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			wantComparedWith(t, read, "d1", "branch main")
			rig.wantStands(t, read, "d1", trunkPass, notKnownResult)
			wantPass(t, read, "d1", notKnownPass)
		})
	})

	t.Run("default_branch with no known merge and no result reads its pass unknown for read_failed when commit-pulls exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDN")
			rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

			read, asked := rig.Read(t, caller, "the read whose failed discovery may hide the issue's first merge")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
			wantComparedWith(t, read, "d1", "branch main")
			wantPass(t, read, "d1", notKnownPass)
		})
	})

	t.Run("control: with no known merge and an own discovery that exhausts its 502 retries, a default_branch result of a linked repository the App cannot see keeps repository_unreadable naming it", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDU")
			rig.linksTools(t)
			rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.recordOfLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
			rig.github.Answer(parityLinkedCall(parityRepository), apitest.DiscoveryAnswer{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`})

			read, asked := rig.Read(t, caller, "the read of a linked repository the App cannot see")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
			rig.wantStands(t, read, "d1", linkedTrunkPass,
				model.CommitUnknown+" ("+model.ReasonRepositoryUnreadable+") of "+parityLinkedRepo)
		})
	})

	t.Run("control: a read that names a commit answers the branch check for that commit alone and asks GitHub for no commit's pull requests, under the fault that leaves a default read not known", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDA")
			rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.Record(t, trunkPass, "d1", "pass", secondUnheadedCommit)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

			read, asked := rig.ReadAt(t, caller, secondUnheadedCommit, "the read at the commit of d1's pass")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			wantAsked(t, asked, pullsKey(parityRepo, secondUnheadedCommit), 0)
			named := fmt.Sprintf("commit %.7s", secondUnheadedCommit)
			wantComparedWith(t, read, "d1", named)
			rig.wantStands(t, read, "d1", trunkPass, model.CommitAtBasis+" "+named)
			rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})

	t.Run("control: default_branch with a known own merge keeps its own at_basis and yes when a linked discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDK")
			apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
			rig.linksTools(t)
			rig.recordLinked(t)
			const branchPass = "the own default-branch pass holding the known merge"
			rig.Record(t, branchPass, "d1", "pass", apitest.MergeCommit)
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

			read, asked := rig.Read(t, caller, "the read whose linked discovery cannot change the own merge")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			rig.wantStands(t, read, "d1", branchPass, model.CommitAtBasis+" branch main")
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})

	t.Run("default_branch with a known own merge reads unknown for read_failed naming no repository when an own discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDO")
			apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
			rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			const branchPass = "the own default-branch pass whose merge set could grow"
			rig.Record(t, branchPass, "d1", "pass", apitest.MergeCommit)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

			read, asked := rig.Read(t, caller, "the read whose own discovery could change the own merge set")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
			rig.wantStands(t, read, "d1", branchPass, notKnownResult)
			wantPass(t, read, "d1", model.PassStandsUnknown+" (not_placed)")
		})
	})

	t.Run("default_branch with a known own merge reads a result of a linked repository unknown for read_failed naming it when that repository's discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDJ")
			apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
			rig.linksTools(t)
			rig.recordLinked(t)
			rig.recordOfLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

			read, asked := rig.Read(t, caller, "the read whose linked discovery could change the linked merge set")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			rig.wantStands(t, read, "d1", linkedTrunkPass, notKnownResult+" of "+parityLinkedRepo)
			wantPass(t, read, "d1", model.PassStandsUnknown+" (not_placed)")
		})
	})

	t.Run("default_branch with known merges in its own and a linked repository, and an own discovery that exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		const (
			linkedMergedHead  = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
			linkedMergeCommit = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
		)
		const (
			ownPass    = "d1's pass at the own merge commit"
			linkedPass = "d1's pass at the linked merge commit"
		)
		for _, row := range []struct {
			name             string
			ownNewest, fault bool
			own, pass        string
		}{
			{"an affected own result newer than a linked result at its basis leaves the pass unknown for not_placed", true, true, notKnownResult, model.PassStandsUnknown + " (not_placed)"},
			{"an affected own result older than a linked result at its basis leaves the linked result's yes", false, true, notKnownResult, model.PassStandsYes},
			{"control: with no failed discovery both results stand at their bases and the linked result's yes stands", false, false, model.CommitAtBasis + " branch main", model.PassStandsYes},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := branchRig(t, "FDM")
					database := rig.stack.rig.Database
					apitest.WriteKnownMergeOnBase(t, database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
					rig.stack.github.linksTo(parityLinked{
						held:     []string{linkedMergedHead, linkedMergeCommit},
						states:   map[int]string{10: "merged"},
						branches: map[string][]string{"main": {linkedMergeCommit}},
					})
					apitest.LinkPullRequests(t, rig.stack.rig.Handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/10")
					apitest.WriteKnownMergeOnBase(t, database, parityLinkedRepo, 10, linkedMergedHead, "", "main", linkedMergeCommit)
					rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
					if row.ownNewest {
						rig.recordOfLinked(t, linkedPass, "d1", linkedMergeCommit)
						rig.Record(t, ownPass, "d1", "pass", apitest.MergeCommit)
					} else {
						rig.Record(t, ownPass, "d1", "pass", apitest.MergeCommit)
						rig.recordOfLinked(t, linkedPass, "d1", linkedMergeCommit)
					}
					if row.fault {
						rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
					}

					read, _ := rig.Read(t, caller, "the read of d1's results in both repositories")
					wantComparedWith(t, read, "d1", "branch main", "branch main of "+parityLinkedRepo)
					rig.wantStands(t, read, "d1", ownPass, row.own)
					rig.wantStands(t, read, "d1", linkedPass, model.CommitAtBasis+" branch main of "+parityLinkedRepo)
					wantPass(t, read, "d1", row.pass)
				})
			})
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestADiscoveryThatGitHubRefusesLeavesTheCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)

	t.Run("commit-pulls of the issue's own commit answers 500 while the linked repository's discovery answers, so the linked result reads unknown for read_failed and names no repository, since its own repository's read answered", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.linksTools(t)
			rig.recordUnheaded(t)
			rig.recordLinked(t)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryAnswered("[]"))
			read, asked := rig.Read(t, caller, "the read whose discovery of the issue's own commit GitHub answers 500")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 1)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("commit-pulls answers 500, which is not asked again, so the read answers as at a 502 after one request", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
			read, asked := rig.Read(t, caller, "the read whose discovery GitHub answers 500")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("commit-pulls answers a rate limit, so every later discovery under the installation is held with no request and reads unknown for read_failed, and so does each check whose heads they could add to", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			commits := make([]string, checkkit.ResultsReadConcurrencyForTest+1)
			for index := range commits {
				commits[index] = fmt.Sprintf("%040x", 0xc100+index)
				rig.Record(t, historicalPass(index), "k1", "pass", commits[index])
			}
			gate := newPullsGate()
			rig.github.Holds(gate.Hold)
			before := rig.github.Snapshot()
			response := rig.start(t, t.Context(), caller)
			started := make([]string, 0, checkkit.ResultsReadConcurrencyForTest)
			for range checkkit.ResultsReadConcurrencyForTest {
				started = append(started, testwait.Receive(t, "the read's first discoveries to reach GitHub", gate.arrived))
			}
			limited := started[0]
			gate.Answer(limited, &apitest.DiscoveryRateLimited)
			ledger := ratelimit.New(rig.stack.rig.Database.Pool)
			testwait.Eventually(t, "the GitHub client to record the installation's rate limit", func() bool {
				wait, _, err := ledger.Wait(t.Context(), githubapp.InstallationScope(apitest.StandInInstallation))
				return err == nil && wait > 0
			})
			gate.Release()
			read := rig.Finish(t, testwait.Receive(t, "the read to answer", response), caller, "the read whose discovery GitHub answers a rate limit")
			asked := rig.github.Since(before)
			t.Logf("the discoveries sent before the limit was recorded: %v; the one answered with the limit: %s", started, limited)
			for _, sha := range commits {
				if slices.Contains(started, sha) {
					wantAsked(t, asked, pullsKey(parityRepo, sha), 1)
					continue
				}
				wantAsked(t, asked, pullsKey(parityRepo, sha), 0)
			}
			for index := range commits {
				rig.wantStands(t, read, "k1", historicalPass(index), notKnownResult)
			}
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
			rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
			wantPass(t, read, "k1", notKnownPass, head+": yes")
			wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
		})
	})

	t.Run("commit-pulls answers 403 with no rate limit in a repository whose other reads answer, so its result reads unknown for read_failed and not other_commit", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryRefused)
			read, asked := rig.Read(t, caller, "the read whose discovery GitHub refuses")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, pullsKey(parityRepo, secondUnheadedCommit), 1)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("a writer's read fails the discovery, and a writer's and a read-only read inside its claim read unknown for read_failed from it with no request", func(t *testing.T) {
		t.Parallel()
		rig, head := newDiscoveryIssue(t, appKey, false)
		rig.recordUnheaded(t)
		rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
		read, asked := rig.Read(t, discoveryWriter, "the writer's read whose discovery GitHub answers 502")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
		notKnown(t, rig, read, head)
		rig.clock.advance(time.Minute)
		for _, caller := range discoveryCallers {
			read, asked := rig.Read(t, caller, "a read inside the failed discovery's claim")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			notKnown(t, rig, read, head)
		}
	})

	t.Run("a read-only read alone fails the discovery: it reads unknown for read_failed, stores nothing and takes no claim, so the next read asks GitHub again", func(t *testing.T) {
		t.Parallel()
		rig, head := newDiscoveryIssue(t, appKey, false)
		rig.recordUnheaded(t)
		rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
		stored := apitest.ParityStored(t, rig.stack.rig.Database)
		read, asked := rig.Read(t, discoveryReadOnly, "the read-only read whose discovery GitHub answers 502")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
		notKnown(t, rig, read, head)
		if got := apitest.ParityStored(t, rig.stack.rig.Database); got != stored {
			t.Errorf("the read-only read changed the stored rows; it found\n%s\nand left\n%s", stored, got)
		}
		if api.ServerCommitPullsForTest(rig.served).Refuses(parityRepo, unheadedCommit, rig.clock.Now()) {
			t.Errorf("the read-only read left a claim on %s, want none", unheadedCommit)
		}
		rig.clock.advance(time.Minute)
		read, asked = rig.Read(t, discoveryWriter, "the writer's read after it")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
		notKnown(t, rig, read, head)
	})

	t.Run("the read of the heads Dispatch stores at the commit fails, so its result reads unknown for read_failed and never as a commit no head names", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			(*api.ServerStoredHeadsReadContextForTest(rig.served)) = func(ctx context.Context, _, sha string) context.Context {
				if sha != unheadedCommit {
					return ctx
				}
				failing, cancel := context.WithCancel(ctx)
				cancel()
				return failing
			}
			read, _ := rig.Read(t, caller, "the read whose read of the stored heads fails")
			notKnown(t, rig, read, head)
		})
	})
}

// If this test fails because it is brittle, delete it.
func TestAnUnattributedPullRequestLeavesTheCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)

	t.Run("a pull request at the commit whose commit messages GitHub fails to list is stored without its attribution, so the check reads unknown for read_failed", func(t *testing.T) {
		t.Parallel()
		t.Run("a writer's read stores the row, and writers' and read-only reads before the reconcile reads it and past the claim's span read it", func(t *testing.T) {
			t.Parallel()
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
			read, asked := rig.Read(t, discoveryWriter, "the writer's read that stores the row without its attribution")
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			notKnown(t, rig, read, head)
			for _, caller := range []discoveryCaller{discoveryWriter, discoveryReadOnly, discoveryWriter, discoveryReadOnly} {
				read, asked := rig.Read(t, caller, "a read before the reconcile reads the row")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
				notKnown(t, rig, read, head)
			}
			rig.clock.advance(delivery.CommitPullReadStaleAfter)
			read, asked = rig.Read(t, discoveryReadOnly, "the read-only read past the claim's span")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			notKnown(t, rig, read, head)
			read, _ = rig.Read(t, discoveryWriter, "the writer's read past the claim's span")
			notKnown(t, rig, read, head)
		})
		t.Run("a read-only read alone reads it from its own answer", func(t *testing.T) {
			t.Parallel()
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			rig.namesUnattributedPull()
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
			read, asked := rig.Read(t, discoveryReadOnly, "the read-only read whose commit-message read fails")
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("the row without its attribution stored when the result was recorded, so a later read reads unknown for read_failed", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.namesUnattributedPull()
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
			rig.recordUnheaded(t)
			row := fmt.Sprintf("pull request head %s#62 at %s, base main, open, issue none", parityRepo, unheadedCommit)
			if rows := parityRows(t, rig.stack.rig.Database); !rows[row] {
				t.Fatalf("the record stored the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
			read, _ := rig.Read(t, caller, "the read after the record stored the row")
			notKnown(t, rig, read, head)
		})
	})

	t.Run("past the claim's span, with the commit messages answering, the read reads the commit through past the row and its head is a subject", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
			rig.Read(t, discoveryWriter, "the writer's read that stores the row without its attribution")
			rig.clock.advance(delivery.CommitPullReadStaleAfter)
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryAnswered(fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, unheadedCommit, rig.issue+": the work")))
			stored := apitest.ParityStored(t, rig.stack.rig.Database)
			read, _ := rig.Read(t, caller, "the read past the claim's span")
			headIsASubject(t, rig, read, head)
			if caller == discoveryReadOnly {
				if got := apitest.ParityStored(t, rig.stack.rig.Database); got != stored {
					t.Errorf("the read-only read changed the stored rows; it found\n%s\nand left\n%s", stored, got)
				}
				return
			}
			row := fmt.Sprintf("pull request head %s#62 at %s, base main, open, issue %s", parityRepo, unheadedCommit, rig.issue)
			if rows := parityRows(t, rig.stack.rig.Database); !rows[row] {
				t.Errorf("the writer's read left the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
		})
	})

	t.Run("control: a complete write of the row from another writer makes its head a subject", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			rig.namesUnattributedPull()
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
			rig.Read(t, discoveryWriter, "the writer's read that stores the row without its attribution")
			rig.storeHead(t, parityRepo, 62, rig.issue, true)
			read, _ := rig.Read(t, caller, "the read after the complete write")
			headIsASubject(t, rig, read, head)
		})
	})

	t.Run("a pull request GitHub names for the commit, headed past it, whose commit messages GitHub fails to list reads unknown for read_failed, and a read inside the writer's failed claim asks GitHub nothing and reads the same", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			rig.namesPullPast()
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
			read, asked := rig.Read(t, caller, "the read whose pull request past the commit is attributed without its commit messages")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			notKnown(t, rig, read, head)
			if caller == discoveryReadOnly {
				read, asked = rig.Read(t, discoveryWriter, "the writer's read after the read-only one")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				notKnown(t, rig, read, head)
			}
			row := fmt.Sprintf("pull request head %s#62 at %s, base main, open, issue none", parityRepo, pastHeadCommit)
			if rows := parityRows(t, rig.stack.rig.Database); !rows[row] {
				t.Errorf("the writer's read left the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
			rig.clock.advance(time.Minute)
			for _, inside := range discoveryCallers {
				read, asked := rig.Read(t, inside, "a read inside the writer's failed claim")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
				wantAsked(t, asked, messagesKey(parityRepo, 62), 0)
				notKnown(t, rig, read, head)
			}
		})
	})

	t.Run("control: a pull request GitHub names for the commit, headed past it, whose commit messages name the issue is a subject, and the check answers from it", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			rig.namesPullPast()
			rig.github.Answer(messagesKey(parityRepo, 62), discoveryAnswered(fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, pastHeadCommit, rig.issue+": the work")))
			read, asked := rig.Read(t, caller, "the read whose pull request past the commit its commit messages attribute")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			past := fmt.Sprintf("pull request 62 at %.7s", pastHeadCommit)
			rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
			rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
			rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
			wantPass(t, read, "k1", model.PassStandsNo, head+": yes", past+": no (no_result)")
			wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", past+": no (no_result)")
		})
	})

	t.Run("a closed unmerged pull request with unread commit messages changes no answer and leaves no read_failed", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, head string
		}{
			{"headed past the result's commit", pastHeadCommit},
			{"headed at the result's commit", unheadedCommit},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
					baseline, _ := rig.Read(t, discoveryReadOnly, "the read before GitHub names the closed pull request")
					closed := strings.Replace(parityOpenPullTitled(62, row.head, "Tidy the build"),
						`"state":"open"`, `"state":"closed"`, 1)
					rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+closed+"]"))
					rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)

					read, asked := rig.Read(t, caller, "the read whose discovery names the closed unmerged pull request")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
					wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
					keptAnswer(t, rig, read, head)
					if got, want := rig.summary(read), rig.summary(baseline); got != want {
						t.Errorf("the closed pull request changed the answer:\n%s\nwant the answer without it:\n%s", got, want)
					}
					if summary := rig.summary(read); strings.Contains(summary, model.ReasonReadFailed) {
						t.Errorf("the closed pull request left read_failed in %s", summary)
					}
				})
			})
		}
	})

	t.Run("control: a row at the result's commit", func(t *testing.T) {
		t.Parallel()
		atRow := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
		for _, row := range []struct {
			name  string
			place func(t *testing.T, rig *discoveryRig)
			basis string
		}{
			{"complete and attributed to another issue keeps the check's answer", func(t *testing.T, rig *discoveryRig) {
				response := apitest.DispatchRequest(t, rig.stack.rig.Handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": "FDQ", "title": "Another issue's work", "spec": "A spec\n"}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("create the other issue: status=%d body=%s", response.Code, response.Body.String())
				}
				storeParityHead(t, rig.stack.rig.Database, 71, unheadedCommit, apitest.DecodeBody[model.Issue](t, response).Key, rig.clock.Now().Add(-time.Hour))
			}, ""},
			{"complete and attributed to this issue keeps the check's answer", func(t *testing.T, rig *discoveryRig) {
				storeParityHead(t, rig.stack.rig.Database, 62, unheadedCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
			}, atRow},
			{"attributed to this issue by an earlier write and written since from a read missing a source is a basis and keeps the check's answer", func(t *testing.T, rig *discoveryRig) {
				storeParityHead(t, rig.stack.rig.Database, 62, unheadedCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
				rig.storeHead(t, parityRepo, 62, "", false)
			}, atRow},
			{"written from a read missing a source in a repository the check does not read changes nothing", func(t *testing.T, rig *discoveryRig) {
				rig.storeHead(t, "acme/gadgets", 63, "", false)
			}, ""},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
					row.place(t, rig)
					read, _ := rig.Read(t, caller, "the read of the commit's row")
					rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
					if row.basis == "" {
						rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
						wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
						wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
						return
					}
					rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+row.basis)
					wantPass(t, read, "k1", model.PassStandsYes, head+": yes", row.basis+": yes")
					wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", row.basis+": no (no_result)")
				})
			})
		}
	})

	t.Run("a deleted fork's pull request at the result's commit, whose read names no head repository, is attributed for good: the check answers from that attribution, reads no read_failed, and a later read asks GitHub nothing for it", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+deletedForkPull(63, unheadedCommit, rig.issue+" the work")+"]"))
			read, asked := rig.Read(t, caller, "the read whose discovery names a deleted fork's pull request at the commit")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			keptAnswer(t, rig, read, head)
			if caller == discoveryReadOnly {
				read, _ = rig.Read(t, discoveryWriter, "the writer's read that stores the deleted fork's row")
				keptAnswer(t, rig, read, head)
			}
			row := fmt.Sprintf("pull request head %s#63 at %s, base main, open, issue none", parityRepo, unheadedCommit)
			if rows := parityRows(t, rig.stack.rig.Database); !rows[row] {
				t.Errorf("the writer's read left the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
			rig.clock.advance(delivery.CommitPullReadStaleAfter)
			for _, later := range discoveryCallers {
				read, asked := rig.Read(t, later, "a read past the claim's span")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
				keptAnswer(t, rig, read, head)
			}
		})
	})

	t.Run("an issue with no open pull request that passes at its last merge's final head", func(t *testing.T) {
		t.Parallel()
		t.Run("commit-pulls answers 500 for a result whose discovery could add an open head, so the check reads unknown for read_failed, its merged basis and subject kept", func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig, head := newDiscoveryIssueWithUnheaded(t, appKey, true)
				rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
				read, asked := rig.Read(t, caller, "the read whose discovery GitHub answers 500")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				notKnown(t, rig, read, head)
			})
		})
		t.Run("control: the discovery answers, naming no pull request, and the check keeps its answer", func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig, head := newDiscoveryIssueWithUnheaded(t, appKey, true)
				read, asked := rig.Read(t, caller, "the read whose discovery answers")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				keptAnswer(t, rig, read, head)
			})
		})
	})
}

// If this test fails because it is brittle, delete it.
func TestAFailedRepositoryReadLeavesTheCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)

	t.Run("control: a read with no failed discovery, whose discoveries name no pull request, keeps other_commit", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			read, asked := rig.Read(t, caller, "the read whose discoveries answer")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, pullsKey(parityRepo, secondUnheadedCommit), 1)
			keptAnswer(t, rig, read, head)
		})
	})

	t.Run("control: a result at a stored head keeps at_basis while another commit's discovery fails", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
			read, _ := rig.Read(t, caller, "the read whose discovery GitHub answers 500")
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
			rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
		})
	})

	t.Run("the read of the repository answers 500, so every result no basis names reads unknown for read_failed and so does each check whose heads its discovery could add to, and the read after GitHub recovers asks the repository again", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			repository := parityRepository + " of " + parityRepo
			rig.github.Answer(repository, discoveryServerError)
			read, asked := rig.Read(t, caller, "the read whose read of the repository GitHub answers 500")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			notKnown(t, rig, read, head)
			rig.github.Answer(repository, parityRepositoryAnswered)
			read, asked = rig.Read(t, caller, "the read once GitHub answers the repository again")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			keptAnswer(t, rig, read, head)
		})
	})

	t.Run("the read of the repository answers a rate limit, so every result no basis names reads unknown for read_failed and so does each check whose heads its discovery could add to, and the read once the limit lapses asks the repository again", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssueWithUnheaded(t, appKey, false)
			repository := parityRepository + " of " + parityRepo
			rig.github.Answer(repository, apitest.DiscoveryRateLimited)
			read, asked := rig.Read(t, caller, "the read whose read of the repository GitHub answers a rate limit")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			notKnown(t, rig, read, head)
			ledger := ratelimit.New(rig.stack.rig.Database.Pool)
			limit, found, err := ledger.Get(t.Context(), githubapp.InstallationScope(apitest.StandInInstallation))
			if err != nil || !found {
				t.Fatalf("read the installation's rate limit: found %v, error %v; want the limit the repository's read met", found, err)
			}
			if err := ledger.Clear(t.Context(), limit); err != nil {
				t.Fatalf("let the installation's rate limit lapse: %v", err)
			}
			rig.github.Answer(repository, parityRepositoryAnswered)
			read, asked = rig.Read(t, caller, "the read once the limit lapses")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			keptAnswer(t, rig, read, head)
		})
	})

	t.Run("the read of a linked repository answers 500, so its result reads unknown for read_failed naming it and every other result no basis names reads unknown naming none, each check whose heads its discovery could add to reads the same, and the read after GitHub recovers asks that repository again", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.linksTools(t)
			rig.recordUnheaded(t)
			rig.recordLinked(t)
			repository := parityLinkedCall(parityRepository)
			rig.github.Answer(repository, discoveryServerError)
			read, asked := rig.Read(t, caller, "the read whose read of the linked repository GitHub answers 500")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 0)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult+" of "+parityLinkedRepo)
			notKnown(t, rig, read, head)
			rig.github.Answer(repository, linkedRepositoryAnswered)
			read, asked = rig.Read(t, caller, "the read once GitHub answers the linked repository again")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 1)
			rig.wantStands(t, read, "k1", passAtLinked, model.CommitOtherCommit+" of "+parityLinkedRepo)
			keptAnswer(t, rig, read, head)
		})
	})

	const (
		sharedCommit   = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
		ownAtShared    = "k1's pass at the shared commit, of the issue's own repository"
		linkedAtShared = "k1's pass at the shared commit, of the linked repository"
	)
	sharedCommitRig := func(t *testing.T, ownFirst bool) (*discoveryRig, string) {
		t.Helper()
		rig, head := newDiscoveryIssue(t, appKey, false)
		ownHolds := parityLinked{states: map[int]string{7: "open"}}
		rig.stack.github.linksTo(ownHolds)
		apitest.LinkPullRequests(t, rig.stack.rig.Handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
		recordOwn := func() {
			rig.stack.github.linksTo(ownHolds)
			rig.Record(t, ownAtShared, "k1", "pass", sharedCommit)
			if repo := apitest.StoredCommitRepo(t, rig.stack.rig.Database, displaymodel.CheckResult{ID: rig.ids[ownAtShared]}); repo != nil {
				t.Fatalf("%s is stored as of %s, want the issue's own repository", ownAtShared, *repo)
			}
		}
		recordLinked := func() {
			rig.stack.github.linksTo(parityLinked{held: []string{sharedCommit}, states: map[int]string{7: "open"}})
			rig.recordOfLinked(t, linkedAtShared, "k1", sharedCommit)
		}
		if ownFirst {
			recordLinked()
			recordOwn()
		} else {
			recordOwn()
			recordLinked()
		}
		rig.github.Answer(pullsKey(parityRepo, sharedCommit), discoveryAnswered("[]"))
		return rig, head
	}
	sharedCommitOrders := []struct {
		name     string
		ownFirst bool
	}{
		{"the own result walked first", true},
		{"the linked result walked first", false},
	}

	t.Run("an own and a linked result at one commit, the linked repository's read answering 500 and the own discovery answering: each repository's discovery of the commit runs, so the linked result reads unknown for read_failed naming that repository, and so does each check whose heads its discovery could add to, in either walk order", func(t *testing.T) {
		t.Parallel()
		for _, order := range sharedCommitOrders {
			t.Run(order.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := sharedCommitRig(t, order.ownFirst)
					repository := parityLinkedCall(parityRepository)
					rig.github.Answer(repository, discoveryServerError)
					read, asked := rig.Read(t, caller, "the read whose read of the linked repository GitHub answers 500")
					wantAsked(t, asked, pullsKey(parityRepo, sharedCommit), 1)
					wantAsked(t, asked, repository, 1)
					wantAsked(t, asked, pullsKey(parityLinkedRepo, sharedCommit), 0)
					rig.wantStands(t, read, "k1", linkedAtShared, notKnownResult+" of "+parityLinkedRepo)
					rig.wantStands(t, read, "k1", ownAtShared, notKnownResult)
					rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
					wantPass(t, read, "k1", notKnownPass, head+": yes")
					wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
				})
			})
		}
	})

	t.Run("control: an own and a linked result at one commit, with the linked repository's read answering, each stand at another commit and each check keeps its answer, and the read asks GitHub once for the commit's pull requests in each repository, in either walk order", func(t *testing.T) {
		t.Parallel()
		for _, order := range sharedCommitOrders {
			t.Run(order.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := sharedCommitRig(t, order.ownFirst)
					read, asked := rig.Read(t, caller, "the read whose discoveries answer")
					wantAsked(t, asked, pullsKey(parityRepo, sharedCommit), 1)
					wantAsked(t, asked, pullsKey(parityLinkedRepo, sharedCommit), 1)
					rig.wantStands(t, read, "k1", linkedAtShared, model.CommitOtherCommit+" of "+parityLinkedRepo)
					rig.wantStands(t, read, "k1", ownAtShared, model.CommitOtherCommit)
					rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
					wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
					wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
				})
			})
		}
	})

	t.Run("the read of a linked repository answers 500, so a default_branch result at a commit of it reads unknown for read_failed naming it, not repository_unreadable, and the read after GitHub recovers places it at another commit of that repository", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDL", siblingChecks+"\n"+apitest.AfterMergeAndDefaultChecks)
			storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
			rig.linksTools(t)
			rig.Record(t, trunkAtLinked, "k5", "pass", linkedUnheadedCommit)
			if repo := apitest.StoredCommitRepo(t, rig.stack.rig.Database, displaymodel.CheckResult{ID: rig.ids[trunkAtLinked]}); repo == nil || *repo != parityLinkedRepo {
				t.Fatalf("%s is stored as of %v, want %s", trunkAtLinked, repo, parityLinkedRepo)
			}
			repository := parityLinkedCall(parityRepository)
			rig.github.Answer(repository, discoveryServerError)
			read, asked := rig.Read(t, caller, "the read whose read of the linked repository GitHub answers 500")
			wantAsked(t, asked, repository, 1)
			rig.wantStands(t, read, "k5", trunkAtLinked, notKnownResult+" of "+parityLinkedRepo)
			rig.github.Answer(repository, linkedRepositoryAnswered)
			read, asked = rig.Read(t, caller, "the read once GitHub answers the linked repository again")
			wantAsked(t, asked, repository, 1)
			rig.wantStands(t, read, "k5", trunkAtLinked, model.CommitOtherCommit+" of "+parityLinkedRepo)
		})
	})

	t.Run("control: a repository the App cannot read keeps repository_unreadable", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.stack.github.loseRepository()
			read, asked := rig.Read(t, caller, "the read of a repository the App lost")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			unreadable := model.CommitUnknown + " (" + model.ReasonRepositoryUnreadable + ")"
			rig.wantStands(t, read, "k1", passAtUnheaded, unreadable)
			rig.wantStands(t, read, "k1", passAtSecond, unreadable)
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
		})
	})

	t.Run("control: inside the claim of a read whose discovery answered, the stored rows answer", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.Read(t, discoveryWriter, "the writer's read that claims the commits")
			rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
			rig.clock.advance(time.Minute)
			read, asked := rig.Read(t, caller, "the read inside the claim")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			keptAnswer(t, rig, read, head)
		})
	})
}

// If this test fails because it is brittle, delete it.
func TestResultsThatSpellOneRepositoryTwoWaysAskGitHubOnce(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)

	const (
		againAtLinked     = "k1's second pass at the commit of the linked repository no head names"
		capitalLinkedRepo = "Acme/Tools"
	)
	t.Run("two results at one commit of a linked repository no basis names, their rows spelling the repository in two cases, every read answering: the read asks GitHub once for the repository and once for the commit's pull requests, as it does where both rows spell it alike, and each result stands at another commit naming the repository as its row does, whichever spelling is walked first", func(t *testing.T) {
		t.Parallel()
		for _, spelled := range []struct {
			name, older, newer string
		}{
			{"control: both rows spelled as the link spells the repository", parityLinkedRepo, parityLinkedRepo},
			{"the older row spelled in capitals, the newer one walked first", capitalLinkedRepo, parityLinkedRepo},
			{"the newer row, walked first, spelled in capitals", parityLinkedRepo, capitalLinkedRepo},
		} {
			t.Run(spelled.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := newDiscoveryIssue(t, appKey, false)
					rig.linksTools(t)
					rig.recordLinked(t)
					rig.recordOfLinked(t, againAtLinked, "k1", linkedUnheadedCommit)
					rig.spellCommitRepo(t, passAtLinked, spelled.older)
					rig.spellCommitRepo(t, againAtLinked, spelled.newer)
					read, asked := rig.Read(t, caller, "the read of the two results")
					wantAsked(t, asked, parityLinkedCall(parityRepository), 1)
					wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 1)
					rig.wantStands(t, read, "k1", passAtLinked, model.CommitOtherCommit+" of "+spelled.older)
					rig.wantStands(t, read, "k1", againAtLinked, model.CommitOtherCommit+" of "+spelled.newer)
					rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
					wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
					wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
				})
			})
		}
	})

	const (
		olderAtLinked = "the branch check's older pass at the commit of the linked repository"
		newerAtLinked = "the branch check's newer pass at the commit of the linked repository"
	)
	spelledPairs := []struct {
		name, older, newer string
	}{
		{"control: both rows spelled as the link spells the repository", parityLinkedRepo, parityLinkedRepo},
		{"control: both rows spelled in capitals", capitalLinkedRepo, capitalLinkedRepo},
		{"the older row spelled in capitals, the newer one walked first", capitalLinkedRepo, parityLinkedRepo},
		{"the newer row, walked first, spelled in capitals", parityLinkedRepo, capitalLinkedRepo},
	}
	spelledPairRig := func(t *testing.T, check, older, newer string, links func(t *testing.T, rig *discoveryRig)) *discoveryRig {
		t.Helper()
		rig := newDiscoveryRig(t, appKey, "FDT", siblingChecks+"\n"+apitest.AfterMergeAndDefaultChecks)
		storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
		links(t, rig)
		rig.recordOfLinked(t, olderAtLinked, check, linkedUnheadedCommit)
		rig.recordOfLinked(t, newerAtLinked, check, linkedUnheadedCommit)
		rig.spellCommitRepo(t, olderAtLinked, older)
		rig.spellCommitRepo(t, newerAtLinked, newer)
		return rig
	}

	t.Run("two default_branch results at one commit of a linked repository whose default branch carries it, their rows spelling the repository in two cases: the read asks GitHub once for the repository and once for the comparison of its default branch with the commit, and each result stands at that branch named as its row names the repository, as a read of its spelling alone places it, whichever spelling is walked first", func(t *testing.T) {
		t.Parallel()
		for _, spelled := range spelledPairs {
			t.Run(spelled.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := spelledPairRig(t, "k5", spelled.older, spelled.newer, func(t *testing.T, rig *discoveryRig) { rig.linksTools(t) })
					rig.github.Answer(parityLinkedCall(parityCompare), discoveryAnswered(`{"status":"behind"}`))
					read, asked := rig.Read(t, caller, "the read of the two default_branch results")
					wantAsked(t, asked, parityLinkedCall(parityRepository), 1)
					wantAsked(t, asked, parityLinkedCall(parityCompare), 1)
					wantComparedWith(t, read, "k5", "branch main")
					rig.wantStands(t, read, "k5", olderAtLinked, model.CommitAtBasis+" branch main of "+spelled.older)
					rig.wantStands(t, read, "k5", newerAtLinked, model.CommitAtBasis+" branch main of "+spelled.newer)
					wantPass(t, read, "k5", model.PassStandsYes)
				})
			})
		}
	})

	t.Run("two after_merge results at one commit of a linked repository where the issue's link merged into main, their rows spelling the repository in two cases, GitHub answering the comparison of main with the commit 404: the read asks GitHub once for the repository and once for that comparison, and each result reads unknown for read_failed naming the repository as its row does, as a read of its spelling alone answers it, whichever spelling is walked first", func(t *testing.T) {
		t.Parallel()
		const (
			linkedPullHead  = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
			linkedPullMerge = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
		)
		mergesTools := func(t *testing.T, rig *discoveryRig) {
			rig.stack.github.linksTo(parityLinked{
				held:   []string{linkedUnheadedCommit, linkedPullHead, linkedPullMerge},
				states: map[int]string{10: "merged"},
			})
			apitest.LinkPullRequests(t, rig.stack.rig.Handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/10")
			apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityLinkedRepo, 10, linkedPullHead, "", "main", linkedPullMerge)
		}
		for _, spelled := range spelledPairs {
			t.Run(spelled.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := spelledPairRig(t, "k4", spelled.older, spelled.newer, mergesTools)
					rig.github.Answer(parityLinkedCall(parityCompare), apitest.DiscoveryAnswer{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`})
					read, asked := rig.Read(t, caller, "the read of the two after_merge results")
					wantAsked(t, asked, parityLinkedCall(parityRepository), 1)
					wantAsked(t, asked, parityLinkedCall(parityCompare), 1)
					wantComparedWith(t, read, "k4", "branch main", "branch main of "+parityLinkedRepo)
					rig.wantStands(t, read, "k4", olderAtLinked, notKnownResult+" of "+spelled.older)
					rig.wantStands(t, read, "k4", newerAtLinked, notKnownResult+" of "+spelled.newer)
					wantPass(t, read, "k4", model.PassStandsUnknown+" (not_placed)")
				})
			})
		}
	})
}

func TestAnUnreadDefaultBranchDoesNotHideAFailedLinkedMergeDiscovery(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiscoveryRig(t, appKey, "FDAU", parityBeforeMergeCheck+"\n"+parityAfterMergeCheck)
		rig.linksTools(t)
		rig.recordLinked(t)
		apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "slice/one", apitest.MergeCommit)
		ownRepositoryRead := parityRepository + " of " + parityRepo
		rig.github.Answer(ownRepositoryRead, apitest.DiscoveryAnswer{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`})
		rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

		read, asked := rig.Read(t, caller, "the default branch is unread and discovery failed in a linked repository")
		wantAsked(t, asked, ownRepositoryRead, 1)
		wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
		apitest.ComparedNothing(t, read, "m1", model.ReasonReadFailed, model.PassStandsUnknown)
		wantPass(t, read, "m1", notKnownPass)
	})
}

// If this test fails because it is brittle, delete it.
func TestAFailedDiscoveryReadsTheChecksThatNameTheirCIRepo(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)

	t.Run("a check CI proves whose heads the failed discovery could add to reads unknown for read_failed, its subject keeping its runs' answer, and a check whose ci_repo names another repository keeps its answer", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDC", apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+
				apitest.CiCheckBlock("c2", apitest.CiCheckOrdinary+` ci_check="go-vet" ci_repo="`+parityRepo+`"`)+"\n"+parityBeforeMergeCheck)
			storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
			head := fmt.Sprintf("pull request 41 at %.7s", apitest.HeadCommit)
			rig.stack.deliversRuns(apitest.HeadCommit, apitest.CompletedRun(11, apitest.CiCheckRun, "success"), apitest.CompletedRun(12, "go-vet", "success"))
			rig.linksTools(t)
			rig.recordLinked(t)
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryServerError)

			read, asked := rig.Read(t, caller, "the read whose discovery of the linked commit fails")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 1)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult+" of "+parityLinkedRepo)
			wantPass(t, read, "k1", notKnownPass, head+": no (no_result)")
			wantPass(t, read, "c1", notKnownPass, head+": yes")
			wantPass(t, read, "c2", model.PassStandsYes, head+": yes")
		})
	})

	t.Run("a branch check scoped by ci_repo with no known merge reads unknown for read_failed when commit-pulls exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, check, scope string
			recorded           bool
			bases              []string
			nothing            string
		}{
			{"default_branch scoped to the issue's own repository", "d1", `when="default_branch" ci_repo="` + parityRepo + `"`, true, []string{"branch main"}, ""},
			{"after_merge scoped to the issue's own repository", "m1", `when="after_merge" ci_repo="` + parityRepo + `"`, true, nil, model.ReasonReadFailed},
			{"after_merge scoped to a linked repository", "m1", `when="after_merge" ci_repo="` + parityLinkedRepo + `"`, false, nil, model.ReasonNotMerged},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := newDiscoveryRig(t, appKey, "FDS", "")
					rig.linksTools(t)
					rig.Upload(t, parityBeforeMergeCheck+"\n"+apitest.CiCheckBlock(row.check, apitest.CiCheckOrdinary+" "+row.scope))
					rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
					const branchPass = "the scoped branch check's pass before the missed merge"
					if row.recorded {
						rig.Record(t, branchPass, row.check, "pass", secondUnheadedCommit)
					}
					rig.stack.github.answersCompare(func(base, head string) (int, string) {
						if base == "main" && head == secondUnheadedCommit {
							return http.StatusOK, "behind"
						}
						return http.StatusOK, "diverged"
					})
					merged := strings.Replace(parityOpenPull(62, unheadedCommit, rig.issue),
						`"state":"open","merged":false`,
						fmt.Sprintf(`"state":"closed","merged":true,"merged_at":"2026-11-20T12:00:00Z","merge_commit_sha":%q`, apitest.MergeCommit), 1)
					rig.stack.github.answersPulls(func(string) string { return merged })
					rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

					read, asked := rig.Read(t, caller, "the read whose failed discovery hides the issue's merge from a scoped check")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
					wantComparedWith(t, read, row.check, row.bases...)
					if nothing := apitest.CheckOf(t, read, row.check).ComparedNothing; nothing != row.nothing {
						t.Errorf("%s compares with nothing for %q, want %q", row.check, nothing, row.nothing)
					}
					if row.recorded {
						rig.wantStands(t, read, row.check, branchPass, notKnownResult)
					}
					if row.nothing == model.ReasonNotMerged {
						wantPass(t, read, row.check, "no (no_result)")
					} else {
						wantPass(t, read, row.check, notKnownPass)
					}
				})
			})
		}
	})

	t.Run("default_branch scoped to the issue's own repository keeps its answer when only a linked discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDO", parityBeforeMergeCheck+"\n"+apitest.CiCheckBlock("d1", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+parityRepo+`"`))
			rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
			rig.linksTools(t)
			rig.recordLinked(t)
			rig.Record(t, trunkPass, "d1", "pass", secondUnheadedCommit)
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

			read, asked := rig.Read(t, caller, "the read whose only failed discovery is of the linked repository")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			wantComparedWith(t, read, "d1", "branch main")
			rig.wantStands(t, read, "d1", trunkPass, model.CommitAtBasis+" branch main")
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})

	t.Run("default_branch scoped to a linked repository keeps the check's basis spelling when the result row uses another case", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDSPELL", apitest.CiCheckBlock("d1", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+parityLinkedRepo+`"`))
			rig.linksTools(t)
			const branchPass = "the scoped linked branch's pass"
			rig.recordOfLinked(t, branchPass, "d1", linkedUnheadedCommit)
			rig.spellCommitRepo(t, branchPass, "Acme/Tools")
			rig.github.Answer(parityLinkedCall(parityCompare), discoveryAnswered(`{"status":"behind"}`))

			read, _ := rig.Read(t, caller, "the scoped linked branch read with a differently cased result repository")
			compared := apitest.CheckOf(t, read, "d1").ComparedWith
			if len(compared) != 1 || compared[0].Repo != parityLinkedRepo {
				t.Fatalf("the scoped check's basis is %+v, want repository %s", compared, parityLinkedRepo)
			}
			rig.wantStands(t, read, "d1", branchPass, model.CommitAtBasis+" branch main of "+parityLinkedRepo)
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})
}

const (
	trunkPass       = "d1's pass at a commit of the own default branch"
	linkedTrunkPass = "d1's pass at a commit of the linked repository"
)

// If this test fails because it is brittle, delete it.
func TestAResultsReadUsesItsOwnAnswerWhenTheStoreFails(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	for _, failure := range []struct {
		name    string
		pulls   func(issue string) string
		written string
	}{
		{
			name: "the store fails before it writes a head",
			pulls: func(issue string) string {
				return "[" + parityOpenPullTitled(61, unheadedCommit, issue+" the work") + "]"
			},
		},
		{
			name: "the store fails after it wrote an earlier head of the same answer",
			pulls: func(issue string) string {
				return "[" + parityOpenPullTitled(60, secondUnheadedCommit, issue+" the first half") + "," +
					parityOpenPullTitled(61, unheadedCommit, issue+" the work") + "]"
			},
			written: fmt.Sprintf("pull request head %s#60 at %s, base main, open, issue ", parityRepo, secondUnheadedCommit),
		},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			healthy := newStoreFailureRig(t, appKey, failure.pulls)
			control, _ := healthy.Read(t, discoveryWriter, "the writer's read whose store succeeds")
			healthy.wantStands(t, control, "k1", passAtUnheaded, fmt.Sprintf("%s pull request 61 at %.7s", model.CommitAtBasis, unheadedCommit))
			oracle := healthy.summary(control)
			for _, next := range discoveryCallers {
				t.Run("then "+next.who+"'s read", func(t *testing.T) {
					t.Parallel()
					rig := newStoreFailureRig(t, appKey, failure.pulls)
					refuseHeadWrites(t, rig.stack.rig.Database, 61)
					read, asked := rig.Read(t, discoveryWriter, "the writer's read whose store fails")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
					if got := rig.summary(read); got != oracle {
						t.Errorf("the read whose store failed answered\n%s\nwant the answer of the read whose store succeeds\n%s", got, oracle)
					}
					if api.ServerCommitPullsForTest(rig.served).Refuses(parityRepo, unheadedCommit, rig.clock.Now()) {
						t.Errorf("the read whose store failed left a claim, a failed mark or a settle on %s, want none", unheadedCommit)
					}
					allowHeadWrites(t, rig.stack.rig.Database)
					rows := parityRows(t, rig.stack.rig.Database)
					if failure.written != "" && !rows[failure.written+rig.issue] {
						t.Errorf("the stored rows are %v, want %s among them", slices.Sorted(maps.Keys(rows)), failure.written+rig.issue)
					}
					read, asked = rig.Read(t, next, "the read after the failed store")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
					if got := rig.summary(read); got != oracle {
						t.Errorf("the read after the failed store answered\n%s\nwant the answer of the read whose store succeeds\n%s", got, oracle)
					}
				})
			}
		})
	}
}

func TestCancelledClaimedDiscoveryReleasesTheClaimImmediately(t *testing.T) {
	t.Parallel()
	rig := newDiscoveryRig(t, apitest.FixtureAppPEM(t), "FDX", parityBeforeMergeCheck)
	rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	if !api.ServerCommitPullsForTest(rig.served).Claim(parityRepo, unheadedCommit, rig.clock.Now()) {
		t.Fatalf("the test's own claim on %s was refused", unheadedCommit)
	}
	key := pullsKey(parityRepo, unheadedCommit)
	asked := make(chan struct{}, 1)
	var holding sync.Once
	rig.github.Holds(func(_ http.ResponseWriter, r *http.Request, at string) bool {
		held := false
		if at == key {
			holding.Do(func() { held = true })
		}
		if !held {
			return false
		}
		asked <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
		return true
	})
	prefetched, resume := make(chan struct{}), make(chan struct{})
	var pausing sync.Once
	(*api.ServerResultsPrefetchedForTest(rig.served)) = func() {
		pausing.Do(func() {
			prefetched <- struct{}{}
			select {
			case <-resume:
			case <-t.Context().Done():
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	before := rig.github.Snapshot()
	response := rig.start(t, ctx, discoveryWriter)
	testwait.Receive(t, "the read to finish its speculative reads", prefetched)
	rig.clock.advance(delivery.CommitPullReadStaleAfter)
	close(resume)
	testwait.Receive(t, "the read to ask GitHub for the commit under its own claim", asked)
	if !api.ServerCommitPullsForTest(rig.served).Refuses(parityRepo, unheadedCommit, rig.clock.Now()) {
		t.Fatalf("no claim holds %s while the read asks GitHub about it, want the read's own", unheadedCommit)
	}
	cancel()
	testwait.Receive(t, "the cancelled read to return", response)
	wantAsked(t, rig.github.Since(before), key, 1)
	if api.ServerCommitPullsForTest(rig.served).Refuses(parityRepo, unheadedCommit, rig.clock.Now()) {
		t.Errorf("the cancelled read left a claim, a failed mark or a settle on %s, want none, so the next read asks GitHub at once", unheadedCommit)
	}
	rig.github.Answer(key, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
	read, made := rig.Read(t, discoveryWriter, "the read after the cancelled one")
	wantAsked(t, made, key, 1)
	rig.wantStands(t, read, "k1", passAtUnheaded, fmt.Sprintf("%s pull request 61 at %.7s", model.CommitAtBasis, unheadedCommit))
}

type discoveryCaller struct {
	who, token string
}

var (
	discoveryWriter   = discoveryCaller{who: "a writer", token: parityWriterToken}
	discoveryReadOnly = discoveryCaller{who: "a read-only caller", token: parityReadOnlyToken}
	discoveryCallers  = []discoveryCaller{discoveryWriter, discoveryReadOnly}
)

func forEachCaller(t *testing.T, row func(t *testing.T, caller discoveryCaller)) {
	t.Helper()
	for _, caller := range discoveryCallers {
		t.Run(caller.who, func(t *testing.T) {
			t.Parallel()
			row(t, caller)
		})
	}
}

var (
	discoveryBadGateway  = apitest.DiscoveryAnswer{Status: http.StatusBadGateway, Body: `{"message":"Bad Gateway"}`}
	discoveryServerError = apitest.DiscoveryAnswer{Status: http.StatusInternalServerError, Body: `{"message":"Internal Server Error"}`}
	discoveryRefused     = apitest.DiscoveryAnswer{Status: http.StatusForbidden, Body: `{"message":"Resource not accessible by integration"}`}
)

func discoveryAnswered(body string) apitest.DiscoveryAnswer {
	return apitest.DiscoveryAnswer{Status: http.StatusOK, Body: body}
}

type discoveryGitHub struct {
	mu      sync.Mutex
	asked   map[string]int
	answers map[string]apitest.DiscoveryAnswer
	hold    func(w http.ResponseWriter, r *http.Request, key string) bool
}

func pullsKey(repo, sha string) string {
	return "the pull requests of " + repo + " at " + sha
}

func messagesKey(repo string, number int) string {
	return fmt.Sprintf("the commit messages of %s#%d", repo, number)
}

func discoveryKey(r *http.Request, route string) string {
	repo := standInRepo(r)
	switch route {
	case parityPulls:
		return pullsKey(repo, r.PathValue("sha"))
	case parityPullCommits:
		number, _ := strconv.Atoi(r.PathValue("number"))
		return messagesKey(repo, number)
	}
	return route + " of " + repo
}

func (g *discoveryGitHub) intercept(w http.ResponseWriter, r *http.Request, route string) bool {
	for _, name := range []string{"owner", "repo"} {
		if value := r.PathValue(name); value != "" {
			r.SetPathValue(name, strings.ToLower(value))
		}
	}
	key := discoveryKey(r, route)
	g.mu.Lock()
	g.asked[key]++
	hold := g.hold
	g.mu.Unlock()
	if hold != nil && hold(w, r, key) {
		return true
	}
	g.mu.Lock()
	answer, given := g.answers[key]
	g.mu.Unlock()
	if !given {
		return false
	}
	answer.Write(w)
	return true
}

func (g *discoveryGitHub) Answer(key string, answer apitest.DiscoveryAnswer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[key] = answer
}

func (g *discoveryGitHub) Holds(hold func(w http.ResponseWriter, r *http.Request, key string) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = hold
}

func (g *discoveryGitHub) Snapshot() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.asked)
}

func (g *discoveryGitHub) Since(before map[string]int) map[string]int {
	made := map[string]int{}
	for key, count := range g.Snapshot() {
		if count > before[key] {
			made[key] = count - before[key]
		}
	}
	return made
}

type pullsGate struct {
	mu      sync.Mutex
	arrived chan string
	waiting map[string]chan *apitest.DiscoveryAnswer
	open    bool
}

func newPullsGate() *pullsGate {
	return &pullsGate{arrived: make(chan string, 64), waiting: map[string]chan *apitest.DiscoveryAnswer{}}
}

func (g *pullsGate) Hold(w http.ResponseWriter, r *http.Request, key string) bool {
	sha := r.PathValue("sha")
	if key != pullsKey(parityRepo, sha) {
		return false
	}
	answer := make(chan *apitest.DiscoveryAnswer, 1)
	g.mu.Lock()
	if g.open {
		g.mu.Unlock()
		return false
	}
	g.waiting[sha] = answer
	g.mu.Unlock()
	g.arrived <- sha
	select {
	case given := <-answer:
		if given == nil {
			return false
		}
		given.Write(w)
		return true
	case <-r.Context().Done():
		return true
	}
}

func (g *pullsGate) Answer(sha string, given *apitest.DiscoveryAnswer) {
	g.mu.Lock()
	waiting := g.waiting[sha]
	delete(g.waiting, sha)
	g.mu.Unlock()
	waiting <- given
}

func (g *pullsGate) Release() {
	g.mu.Lock()
	g.open = true
	waiting := g.waiting
	g.waiting = map[string]chan *apitest.DiscoveryAnswer{}
	g.mu.Unlock()
	for _, held := range waiting {
		held <- nil
	}
}

type discoveryRig struct {
	stack  *parityStack
	served *api.ServerForTest
	caller *testserver.BrokerCaller
	clock  *parityClock
	github *discoveryGitHub
	issue  string
	ids    map[string]string
	names  map[string]string
}

func newDiscoveryRig(t *testing.T, appKey, project, verification string) *discoveryRig {
	t.Helper()
	return newDiscoveryRigFrom(t, appKey, project, discoveryIssueFilled(t, appKey, project, verification, 0, false))
}

func newDiscoveryRigFrom(t *testing.T, appKey, project string, fixture storetest.Filled) *discoveryRig {
	t.Helper()
	identity := newParityIdentity(t, appKey)
	stack := identity.stackOn(t, "the row's Dispatch", parityWriterToken, storetest.OpenFilled(t, fixture))
	github := &discoveryGitHub{asked: map[string]int{}, answers: map[string]apitest.DiscoveryAnswer{}}
	stack.github.intercepts(github.intercept)
	return &discoveryRig{
		stack: stack, served: stack.rig.Served, caller: identity.caller, clock: identity.clock,
		github: github, issue: discoveryIssueKey(project), ids: map[string]string{}, names: map[string]string{},
	}
}

func discoveryIssueKey(project string) string {
	return project + "-1"
}

const (
	discoveryOpenHead   = 41
	discoveryMergedHead = 51
)

func discoveryIssueFilled(t *testing.T, appKey, project, verification string, headNumber int, withUnheaded bool) storetest.Filled {
	t.Helper()
	key := fmt.Sprintf("issue %s of %s whose verification.md has the sha256 %x (discoveryIssueFilled)",
		discoveryIssueKey(project), parityRepo, sha256.Sum256([]byte(verification)))
	if headNumber != 0 {
		key += fmt.Sprintf(", pull request %d and its results", headNumber)
	}
	if withUnheaded {
		key += ", with results at both unheaded commits"
	}
	return storetest.Filled{
		Key: key,
		Fill: func(_ context.Context, database *store.Store) error {
			counter := parityStandIn(t, &parityGitHub{}, &parityCalls{counts: map[string]int{}})
			documentClock := clocktest.New(time.Now())
			handler, _, served, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{
				App: &auth.AppConfig{ClientID: "Iv1.test", PEM: appKey}, GithubAPIBase: counter.URL(), DocumentClock: documentClock, Store: database,
			})
			defer stop()
			issue := testserver.IssueInRepository(t, handler, project, parityRepo, "Work whose commits GitHub is asked about")
			if issue.Key != discoveryIssueKey(project) {
				return fmt.Errorf("the issue is %s, want %s", issue.Key, discoveryIssueKey(project))
			}
			if verification != "" {
				apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
			}
			apitest.AwaitNoSettlementOwedOn(t, database, documentClock)
			testserver.AwaitBackgroundWrites(t, served)
			switch headNumber {
			case discoveryOpenHead:
				storeParityHead(t, database, headNumber, apitest.HeadCommit, issue.Key, time.Now().UTC().Truncate(time.Second).Add(-time.Hour))
			case discoveryMergedHead:
				apitest.WriteKnownMergeOnBase(t, database, parityRepo, headNumber, apitest.HeadCommit, issue.Key, "main", apitest.MergeCommit)
			}
			if headNumber != 0 {
				recordDiscoveryResult(t, handler, issue.Key, passAtHead, "k1", "pass", apitest.HeadCommit)
				recordDiscoveryResult(t, handler, issue.Key, failAtHead, "k3", "fail", apitest.HeadCommit)
				testserver.AwaitBackgroundWrites(t, served)
			}
			if withUnheaded {
				recordDiscoveryResult(t, handler, issue.Key, passAtUnheaded, "k1", "pass", unheadedCommit)
				recordDiscoveryResult(t, handler, issue.Key, passAtSecond, "k1", "pass", secondUnheadedCommit)
				testserver.AwaitBackgroundWrites(t, served)
			}
			return nil
		},
	}
}

func newDiscoveryIssue(t *testing.T, appKey string, merged bool) (*discoveryRig, string) {
	t.Helper()
	return newDiscoveryIssueWithFixture(t, appKey, merged, false)
}

func newDiscoveryIssueWithUnheaded(t *testing.T, appKey string, merged bool) (*discoveryRig, string) {
	t.Helper()
	return newDiscoveryIssueWithFixture(t, appKey, merged, true)
}

func newDiscoveryIssueWithFixture(t *testing.T, appKey string, merged, withUnheaded bool) (*discoveryRig, string) {
	t.Helper()
	const project = "FDQ"
	headNumber := discoveryOpenHead
	if merged {
		headNumber = discoveryMergedHead
	}
	rig := newDiscoveryRigFrom(t, appKey, project, discoveryIssueFilled(t, appKey, project, siblingChecks, headNumber, withUnheaded))
	// Resolve the IDs from this clone so the assertions still identify each recorded result.
	var pass, fail string
	var first, second *string
	if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(), `
		with recorded as (select id, commit_sha, verdict from check_results where issue_key = $1)
		select (select id::text from recorded where commit_sha = $2 and verdict = 'pass'),
		       (select id::text from recorded where commit_sha = $2 and verdict = 'fail'),
		       (select id::text from recorded where commit_sha = $3 and verdict = 'pass'),
		       (select id::text from recorded where commit_sha = $4 and verdict = 'pass')
	`, rig.issue, apitest.HeadCommit, unheadedCommit, secondUnheadedCommit).Scan(&pass, &fail, &first, &second); err != nil {
		t.Fatalf("find the seeded results of pull request %d: %v", headNumber, err)
	}
	if withUnheaded != (first != nil) || withUnheaded != (second != nil) {
		t.Fatalf("expected both unheaded results: %t, found first: %t, second: %t", withUnheaded, first != nil, second != nil)
	}
	rig.ids[passAtHead], rig.names[pass] = pass, passAtHead
	rig.ids[failAtHead], rig.names[fail] = fail, failAtHead
	if withUnheaded {
		rig.ids[passAtUnheaded], rig.names[*first] = *first, passAtUnheaded
		rig.ids[passAtSecond], rig.names[*second] = *second, passAtSecond
		// The live writes warmed this caller's installation token before its first read.
		testserver.ProbeGitHubOf(t, rig.served, parityRepo)
	}
	return rig, fmt.Sprintf("pull request %d at %.7s", headNumber, apitest.HeadCommit)
}

func newStoreFailureRig(t *testing.T, appKey string, pulls func(issue string) string) *discoveryRig {
	t.Helper()
	rig := newDiscoveryRig(t, appKey, "FDS", parityBeforeMergeCheck)
	rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(pulls(rig.issue)))
	return rig
}

func (r *discoveryRig) Upload(t *testing.T, verification string) {
	t.Helper()
	apitest.UploadDocument(t, r.stack.rig.Handler, "/api/v1/issues/"+r.issue, "verification.md", verification)
}

func (r *discoveryRig) Record(t *testing.T, name, check, verdict, commit string) {
	t.Helper()
	id := recordDiscoveryResult(t, r.stack.rig.Handler, r.issue, name, check, verdict, commit)
	r.ids[name], r.names[id] = id, name
}

func recordDiscoveryResult(t *testing.T, handler http.Handler, issue, name, check, verdict, commit string) string {
	t.Helper()
	var fields map[string]any
	if verdict == "fail" {
		fields = map[string]any{"failed": 1}
	}
	response := testserver.RecordResult(t, handler, issue, apitest.ResultBody(check, verdict, commit, fields))
	if response.Code != http.StatusCreated {
		t.Fatalf("record %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
}

func (r *discoveryRig) recordUnheaded(t *testing.T) {
	t.Helper()
	r.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	r.Record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
}

func (r *discoveryRig) linksTools(t *testing.T) {
	t.Helper()
	r.stack.github.linksTo(parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}})
	apitest.LinkPullRequests(t, r.stack.rig.Handler, r.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
}

func (r *discoveryRig) recordLinked(t *testing.T) {
	t.Helper()
	r.recordOfLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
}

func (r *discoveryRig) recordOfLinked(t *testing.T, name, check, commit string) {
	t.Helper()
	r.Record(t, name, check, "pass", commit)
	if repo := apitest.StoredCommitRepo(t, r.stack.rig.Database, displaymodel.CheckResult{ID: r.ids[name]}); repo == nil || *repo != parityLinkedRepo {
		t.Fatalf("%s is stored as of %v, want %s", name, repo, parityLinkedRepo)
	}
}

func (r *discoveryRig) spellCommitRepo(t *testing.T, name, repo string) {
	t.Helper()
	if _, err := r.stack.rig.Database.Pool.Exec(context.Background(),
		`update check_results set commit_repo = $2 where id = $1::uuid`, r.ids[name], repo); err != nil {
		t.Fatalf("store %s as the repository of %s: %v", repo, name, err)
	}
}

func (r *discoveryRig) namesUnattributedPull() {
	r.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(62, unheadedCommit, "Tidy the build")+"]"))
}

const pastHeadCommit = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"

func (r *discoveryRig) namesPullPast() {
	r.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+"]"))
}

func deletedForkPull(number int, head, title string) string {
	return fmt.Sprintf(`{"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
		"head":{"ref":"legion/x","sha":%q,"repo":null},"base":{"ref":"main"}}`,
		number, title, parityRepo, number, head)
}

var parityRepositoryAnswered = discoveryAnswered(fmt.Sprintf(`{"full_name":%q,"default_branch":"main"}`, parityRepo))

var linkedRepositoryAnswered = discoveryAnswered(fmt.Sprintf(`{"full_name":%q,"default_branch":"main"}`, parityLinkedRepo))

func (r *discoveryRig) Read(t *testing.T, caller discoveryCaller, what string) (apitest.IssueResults, map[string]int) {
	t.Helper()
	return r.ReadAt(t, caller, checkkit.NoCommitNamedForTest, what)
}

func (r *discoveryRig) ReadAt(t *testing.T, caller discoveryCaller, at, what string) (apitest.IssueResults, map[string]int) {
	t.Helper()
	before := r.github.Snapshot()
	response := testwait.Receive(t, what, r.startAt(t, t.Context(), caller, at))
	read := r.Finish(t, response, caller, what)
	asked := r.github.Since(before)
	t.Logf("%s, by %s, asked GitHub %v", what, caller.who, asked)
	return read, asked
}

func (r *discoveryRig) start(t *testing.T, ctx context.Context, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return r.startAt(t, ctx, caller, checkkit.NoCommitNamedForTest)
}

func (r *discoveryRig) startAt(t *testing.T, ctx context.Context, caller discoveryCaller, at string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	settleAndQuiesce(t, r.stack.rig, r.stack.documentClock)
	path := "/api/v1/issues/" + r.issue + "/results"
	if at != checkkit.NoCommitNamedForTest {
		path += "?at=" + at
	}
	request := r.caller.Presenting(t, http.MethodGet, path, caller.token, nil).WithContext(ctx)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		r.stack.rig.Handler.ServeHTTP(answer, request)
		response <- answer
	}()
	return response
}

func (r *discoveryRig) Finish(t *testing.T, response *httptest.ResponseRecorder, caller discoveryCaller, what string) apitest.IssueResults {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s, by %s: status=%d body=%s", what, caller.who, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[apitest.IssueResults](t, response)
	t.Logf("%s, by %s, answered %s", what, caller.who, r.summary(read))
	return read
}

func (r *discoveryRig) summary(read apitest.IssueResults) string {
	var checks []string
	for _, check := range read.Checks {
		bases := parityBases(check)
		slices.Sort(bases)
		results := make([]string, 0, len(check.Results))
		for _, result := range check.Results {
			name := r.names[result.ID]
			if name == "" {
				name = "a result Dispatch derived"
			}
			results = append(results, name+" "+standsText(result.CommitStands))
		}
		compared := fmt.Sprint(bases)
		if check.ComparedNothing != "" {
			compared = "nothing (" + check.ComparedNothing + ")"
		}
		checks = append(checks, fmt.Sprintf("%s compared with %s, pass_stands %s at %v: %s",
			check.BlockID, compared, passText(check.PassStands), subjectTexts(check.PassStands), strings.Join(results, "; ")))
	}
	return strings.Join(checks, " | ")
}

func (r *discoveryRig) wantStands(t *testing.T, read apitest.IssueResults, check, result, want string) {
	t.Helper()
	if got := standsText(apitest.ResultRead(t, read, check, r.ids[result]).CommitStands); got != want {
		t.Errorf("%s stands %q, want %q", result, got, want)
	}
}

func wantPass(t *testing.T, read apitest.IssueResults, check, want string, subjects ...string) {
	t.Helper()
	stands := apitest.CheckOf(t, read, check).PassStands
	if got := passText(stands); got != want {
		t.Errorf("%s answers pass_stands %q, want %q", check, got, want)
	}
	slices.Sort(subjects)
	if got := subjectTexts(stands); !slices.Equal(got, subjects) {
		t.Errorf("%s names the subjects %q, want %q", check, got, subjects)
	}
}

func wantComparedWith(t *testing.T, read apitest.IssueResults, check string, want ...string) {
	t.Helper()
	if got := parityBases(apitest.CheckOf(t, read, check)); !slices.Equal(got, want) {
		t.Errorf("%s compares with %q, want %q", check, got, want)
	}
}

func wantAsked(t *testing.T, asked map[string]int, key string, count int) {
	t.Helper()
	if asked[key] != count {
		t.Errorf("the read asked GitHub for %s %d times, want %d (all it asked: %v)", key, asked[key], count, asked)
	}
}

func standsText(stands *model.ResultCommitStands) string {
	if stands == nil {
		return "no answer"
	}
	text := stands.Answer
	if stands.Basis != nil {
		text += " " + parityBasisName(stands.Basis)
	}
	if stands.Reason != "" {
		text += " (" + stands.Reason + ")"
	}
	if stands.Repo != "" {
		text += " of " + stands.Repo
	}
	return text
}

func passText(stands displaymodel.CheckPassStands) string {
	if stands.Reason == "" {
		return stands.Answer
	}
	return stands.Answer + " (" + stands.Reason + ")"
}

func subjectTexts(stands displaymodel.CheckPassStands) []string {
	each := make([]string, 0, len(stands.Subjects))
	for _, subject := range stands.Subjects {
		text := parityBasisName(&subject.Basis) + ": " + subject.Answer
		if subject.Reason != "" {
			text += " (" + subject.Reason + ")"
		}
		each = append(each, text)
	}
	slices.Sort(each)
	return each
}

func notKnown(t *testing.T, rig *discoveryRig, read apitest.IssueResults, head string) {
	t.Helper()
	rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	rig.wantStands(t, read, "k1", passAtSecond, notKnownResult)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", notKnownPass, head+": yes")
	wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
}

func keptAnswer(t *testing.T, rig *discoveryRig, read apitest.IssueResults, head string) {
	t.Helper()
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
	rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
}

func headIsASubject(t *testing.T, rig *discoveryRig, read apitest.IssueResults, head string) {
	t.Helper()
	learned := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+learned)
	rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes", learned+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", learned+": no (no_result)")
}

func historicalPass(index int) string {
	return fmt.Sprintf("k1's pass at historical commit %d", index)
}

func (r *discoveryRig) storeHead(t *testing.T, repo string, number int, issue string, complete bool) {
	t.Helper()
	eventAt := r.clock.Now()
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: unheadedCommit, HeadRef: "legion/x", BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: complete, Title: "Tidy the build",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &eventAt,
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource = &issue, "commit_message"
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), r.stack.rig.Database.Pool, nil, head); err != nil {
		t.Fatalf("write the head of %s#%d: %v", repo, number, err)
	}
}

// refuseHeadWrites makes the test's own database refuse every write of a pull_request_heads row of
func refuseHeadWrites(t *testing.T, database *store.Store, number int) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_head_write() returns trigger language plpgsql as $$
		begin
			raise exception 'this test refuses the write of pull request %', new.number;
		end $$`,
		fmt.Sprintf(`create trigger refuse_head_write before insert or update on pull_request_heads
			for each row when (new.number = %d) execute function refuse_head_write()`, number),
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("refuse the writes of pull request %d: %v", number, err)
		}
	}
}

// allowHeadWrites drops refuseHeadWrites' refusal.
func allowHeadWrites(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`drop trigger refuse_head_write on pull_request_heads`,
		`drop function refuse_head_write()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("allow the writes of pull request heads again: %v", err)
		}
	}
}
