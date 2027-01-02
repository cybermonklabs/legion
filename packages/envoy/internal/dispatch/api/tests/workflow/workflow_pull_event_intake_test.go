//go:build testhooks

package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/webhooktest"
)

func TestSignedPullIntakeWithoutGitHub(t *testing.T) {
	t.Parallel()
	const number = apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)

	t.Run("a recreated repository supersedes the old merged pull", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		observe := startSignedPullIntake(t, rig)
		at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		observe(number, repositoryID, pullID, at, "opened", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
		observe(number, repositoryID, pullID, at.Add(time.Second), "closed", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "merged", rig.Issue.Key, true, false)
		const countDelivery = `select count(*) from delivery_pull_requests where repo = $1 and number = $2 and issue_key = $3`
		apitest.SeedExec(t, rig.Database, "store the old pull's delivery record", `
			insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
			values ($1, $2, 'The old pull', $3, 'example-author', $4, $5, $6)`,
			apitest.SettlementRepo, number, fmt.Sprintf("https://github.com/%s/pull/%d", apitest.SettlementRepo, number), at, at.Add(time.Second), rig.Issue.Key)
		if got := apitest.CountRows(t, rig.Database, countDelivery, apitest.SettlementRepo, number, rig.Issue.Key); got != 1 {
			t.Fatalf("the old merge has %d delivery records before the refused reopen, want 1", got)
		}
		observe(number, repositoryID+1, 0, at.Add(2*time.Second), "reopened", "A new project under the same repository name.")
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "merged", rig.Issue.Key, true, false)
		if got := apitest.CountRows(t, rig.Database, countDelivery, apitest.SettlementRepo, number, rig.Issue.Key); got != 1 {
			t.Fatalf("the refused signed reopen changed the old merge's delivery records to %d, want 1", got)
		}

		replacement := "A new project under the same repository name."
		observe(number, repositoryID+1, pullID+1, at.Add(time.Second), "opened", replacement)
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "merged", rig.Issue.Key, true, false)
		observe(number, repositoryID+1, pullID+1, at.Add(2*time.Second), "opened", replacement, "updated_at")
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "merged", rig.Issue.Key, true, false)
		observe(number, repositoryID+1, pullID+1, at.Add(2*time.Second), "edited", replacement)
		checkSignedPullHead(t, rig, number, repositoryID+1, pullID+1, "open", "", true, false)
		observe(number, repositoryID, pullID, at.Add(time.Second), "closed", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, number, repositoryID+1, pullID+1, "open", "", true, false)
	})

	t.Run("a signed merge starts a replacement without the opening", func(t *testing.T) {
		t.Parallel()
		mergeFirst := func(t *testing.T, previousRepositoryID, previousPullID int64, omitPreviousMergeTime bool) {
			t.Helper()
			const repo = apitest.SettlementRepo
			rig := testserver.NewTaskWorkflowRig(t)
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			previousMergedAt := at.Add(-time.Second)
			newMerge := strings.Repeat("a", 40)
			refusedMerge := strings.Repeat("b", 40)
			incomingMerge := newMerge
			incomingMergeAt := at.Add(time.Second)
			omitIncomingMergeTime := false
			observe := startSignedPullIntake(t, rig, func(event map[string]any) {
				pull := event["pull_request"].(map[string]any)
				if pull["id"] == pullID+1 {
					pull["merge_commit_sha"] = incomingMerge
					if omitIncomingMergeTime {
						delete(pull, "merged_at")
					} else {
						pull["merged_at"] = incomingMergeAt.Format(time.RFC3339)
					}
					delete(pull, "user")
				} else if _, dated := pull["merged_at"]; dated {
					pull["merged_at"] = previousMergedAt.Format(time.RFC3339)
				}
			})
			oldBody := "Dispatch: " + rig.Issue.Key
			observe(number, repositoryID, pullID, at.Add(-2*time.Second), "opened", oldBody)
			apitest.SeedExec(t, rig.Database, "store an earlier head of the original pull", `
			insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4)`,
				repo, number, signedPullBase, at.Add(-time.Second))
			var oldOmissions []string
			if omitPreviousMergeTime {
				oldOmissions = []string{"merged_at"}
			}
			observe(number, previousRepositoryID, previousPullID, at, "closed", oldBody, oldOmissions...)
			checkOldMerge := func() {
				t.Helper()
				checkSignedPullHead(t, rig, number, previousRepositoryID, previousPullID, "merged", rig.Issue.Key, true, false)
				checkSignedPullIdentityAt(t, rig, number, previousRepositoryID, previousPullID, at)
				var oldMerge, oldAuthor string
				var oldMergedAt *time.Time
				if err := rig.Database.Pool.QueryRow(t.Context(), `select merge_commit_sha, merged_at, coalesce(pull_request_author, '')
				from pull_request_heads where repo = $1 and number = $2`, repo, number).
					Scan(&oldMerge, &oldMergedAt, &oldAuthor); err != nil {
					t.Fatal(err)
				}
				if oldMerge != apitest.TaskWorkflowHead || oldAuthor != "example-author" ||
					omitPreviousMergeTime && oldMergedAt != nil ||
					!omitPreviousMergeTime && (oldMergedAt == nil || !oldMergedAt.Equal(previousMergedAt)) {
					t.Fatalf("original pull has merge %s at %v by %q, want %s at %s (merge time omitted: %t) by example-author",
						oldMerge, oldMergedAt, oldAuthor, apitest.TaskWorkflowHead, previousMergedAt, omitPreviousMergeTime)
				}
			}
			checkOldMerge()
			const originalCIVersion = 7
			checkCI := func(version int64, staleStamp bool) {
				t.Helper()
				var gotVersion int64
				var stamp, gaveUp *string
				var readVersion *int64
				if err := rig.Database.Pool.QueryRow(t.Context(), `
					select ci_head_version, ci_read_sha, ci_read_version, ci_gave_up_sha
					from pull_request_heads where repo = $1 and number = $2`, repo, number).
					Scan(&gotVersion, &stamp, &readVersion, &gaveUp); err != nil {
					t.Fatal(err)
				}
				if gotVersion != version {
					t.Errorf("same-head pull has CI version %d, want %d", gotVersion, version)
				}
				if staleStamp {
					if stamp == nil || *stamp != apitest.TaskWorkflowHead || readVersion == nil || *readVersion != version ||
						gaveUp == nil || *gaveUp != apitest.TaskWorkflowHead {
						t.Fatalf("the original pull lacks its CI read and give-up stamps for the shared head")
					}
				} else if stamp != nil || readVersion != nil || gaveUp != nil {
					t.Errorf("the replacement retained a CI read or give-up stamp from the original pull")
				}
			}
			if previousPullID > 0 {
				apitest.SeedExec(t, rig.Database, "record the original pull's CI read and give-up stamps", `
					update pull_request_heads set ci_head_version = $3, ci_read_version = $3,
						ci_read_sha = head_sha, ci_gave_up_sha = head_sha where repo = $1 and number = $2`,
					repo, number, int64(originalCIVersion))
				checkCI(originalCIVersion, true)
			}
			apitest.SeedExec(t, rig.Database, "store the original pull's delivery record", `
			insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, merge_commit_sha, issue_key)
			values ($1, $2, 'The original pull', $3, 'old-author', $4, $4, $5, $6)`,
				repo, number, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), at, apitest.TaskWorkflowHead, rig.Issue.Key)
			const countDeliveries = `select count(*) from delivery_pull_requests where repo = $1 and number = $2`
			const countFormerHeads = `select count(*) from pull_request_former_heads where repo = $1 and number = $2`
			const branchProof = `select count(*) from branch_commits where repo = $1 and branch = 'main' and sha = $2 and on_branch`
			if deliveries, former, ancestry := apitest.CountRows(t, rig.Database, countDeliveries, repo, number),
				apitest.CountRows(t, rig.Database, countFormerHeads, repo, number),
				apitest.CountRows(t, rig.Database, branchProof, repo, apitest.TaskWorkflowHead); deliveries != 1 || former != 1 || ancestry != 1 {
				t.Fatalf("original pull fixture has %d deliveries, %d former heads and %d branch proofs, want one each", deliveries, former, ancestry)
			}
			if omitPreviousMergeTime {
				incomingMerge = refusedMerge
				for _, tc := range []struct {
					offset time.Duration
					omit   bool
				}{
					{omit: true},
					{offset: -time.Second},
					{offset: 0},
				} {
					incomingMergeAt, omitIncomingMergeTime = at.Add(tc.offset), tc.omit
					t.Logf("require refusal with merge time offset %s from the old event (omitted: %t)", tc.offset, tc.omit)
					observe(number, repositoryID+1, pullID+1, at.Add(2*time.Second), "closed", "Another repository's pull.")
					checkOldMerge()
					if deliveries, former := apitest.CountRows(t, rig.Database, countDeliveries, repo, number),
						apitest.CountRows(t, rig.Database, countFormerHeads, repo, number); deliveries != 1 || former != 1 {
						t.Fatalf("refused replacement left %d deliveries and %d former heads, want one each", deliveries, former)
					}
				}
				if got := apitest.CountRows(t, rig.Database, branchProof, repo, refusedMerge); got != 1 {
					t.Errorf("the refused replacement recorded %d branch proofs, want 1 independently of pull identity", got)
				}
				if got := apitest.CountRows(t, rig.Database, branchProof, repo, newMerge); got != 0 {
					t.Fatalf("the later merge already has %d branch proofs before its delivery, want 0", got)
				}
			}
			newEventAt := at.Add(time.Second)
			mergedAt := at
			if omitPreviousMergeTime {
				mergedAt = newEventAt
			}
			incomingMerge, incomingMergeAt, omitIncomingMergeTime = newMerge, mergedAt, false
			observe(number, repositoryID+1, pullID+1, newEventAt, "closed", "Another repository's pull.")
			observe(number, previousRepositoryID, previousPullID, at, "closed", oldBody, oldOmissions...)
			for _, sha := range []string{apitest.TaskWorkflowHead, newMerge} {
				got := apitest.CountRows(t, rig.Database, branchProof, repo, sha)
				t.Logf("merge %s has %d branch ancestry records", sha, got)
				if got != 1 {
					t.Errorf("ancestry for merge %s has %d branch proofs, want 1", sha, got)
				}
			}
			checkSignedPullHead(t, rig, number, repositoryID+1, pullID+1, "merged", "", true, false)
			checkSignedPullIdentityAt(t, rig, number, repositoryID+1, pullID+1, newEventAt)
			if previousPullID > 0 {
				checkCI(originalCIVersion+1, false)
			}
			var gotMerge, gotAuthor string
			var gotMergedAt time.Time
			if err := rig.Database.Pool.QueryRow(t.Context(), `select merge_commit_sha, merged_at, coalesce(pull_request_author, '')
			from pull_request_heads where repo = $1 and number = $2`, repo, number).
				Scan(&gotMerge, &gotMergedAt, &gotAuthor); err != nil {
				t.Fatal(err)
			}
			if gotMerge != newMerge || !gotMergedAt.Equal(mergedAt) || gotAuthor != "" {
				t.Errorf("replacement observed %s at %s by %q, want new merge %s at %s without old author", gotMerge, gotMergedAt, gotAuthor, newMerge, mergedAt)
			}
			if got := apitest.CountRows(t, rig.Database, countDeliveries, repo, number); got != 0 {
				t.Errorf("merge-first replacement retained %d old delivery records, want 0", got)
			}
			if got := apitest.CountRows(t, rig.Database, countFormerHeads, repo, number); got != 0 {
				t.Errorf("merge-first replacement retained %d old former heads, want 0", got)
			}
		}
		t.Run("identified previous merge", func(t *testing.T) {
			mergeFirst(t, repositoryID, pullID, false)
		})
		t.Run("unidentified previous merge", func(t *testing.T) {
			mergeFirst(t, 0, 0, false)
		})
		t.Run("unidentified previous merge without a merge time", func(t *testing.T) {
			mergeFirst(t, 0, 0, true)
		})
	})

	t.Run("a replacement cannot inherit an unidentified merge's credit", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"project without repository ID", "incomplete signed body"} {
			t.Run(name, func(t *testing.T) {
				rig := testserver.NewTaskWorkflowRig(t)
				observe := startSignedPullIntake(t, rig)
				at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
				oldBody := "Dispatch: " + rig.Issue.Key
				observe(number, repositoryID, pullID, at.Add(-time.Second), "opened", oldBody)
				observe(number, 0, 0, at, "closed", oldBody)
				checkSignedPullHead(t, rig, number, 0, 0, "merged", rig.Issue.Key, true, false)
				body, complete := "Another repository's pull.", true
				if name == "project without repository ID" {
					project := core.LegionProjectOfForTest(rig.Issue.Key)
					const recordedID = `select count(*) from project_repository_ids where project = $1 and repo = $2 and repository_id is not null`
					if got := apitest.CountRows(t, rig.Database, recordedID, project, apitest.SettlementRepo); got != 1 {
						t.Fatalf("project has %d recorded IDs before removal, want 1", got)
					}
					apitest.SeedExec(t, rig.Database, "remove the earlier repository observation",
						`delete from project_repository_ids where project = $1 and repo = $2`, project, apitest.SettlementRepo)
				} else {
					var text strings.Builder
					for i := range 5000 {
						fmt.Fprintf(&text, " EXAMPLE-%d", 10000+i)
					}
					body, complete = text.String(), false
				}
				observe(number, repositoryID+1, pullID+1, at.Add(time.Second), "opened", body)
				checkSignedPullHead(t, rig, number, repositoryID+1, pullID+1, "open", "", complete, !complete)
				var source string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select attribution_source from pull_request_heads where repo = $1 and number = $2`,
					apitest.SettlementRepo, number).Scan(&source); err != nil {
					t.Fatal(err)
				}
				if source != "none" {
					t.Fatalf("replacement without its own attribution has source %q, want none", source)
				}
			})
		}
	})

	t.Run("a signed edit supplies attribution previously owed", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		observe := startSignedPullIntake(t, rig)
		at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		observe(number, repositoryID, pullID, at, "opened", "This change addresses "+rig.Issue.Key+".")
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", "", false, true)
		observe(number, repositoryID, pullID, at.Add(time.Second), "edited", "Dispatch: "+rig.Issue.Key)
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	})

	t.Run("a signed edit without a pull ID keeps the identity in the same repository", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		observe := startSignedPullIntake(t, rig)
		at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		body := "Dispatch: " + rig.Issue.Key
		observe(number, repositoryID, pullID, at, "opened", body)
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
		observe(number, repositoryID, 0, at.Add(time.Second), "edited", "Updated description.\n\n"+body)
		checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
		checkSignedPullIdentityAt(t, rig, number, repositoryID, pullID, at.Add(time.Second))
	})

	t.Run("a partial signed edit needs a matching repository ID", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			repositoryID int64
		}{
			{name: "conflicting", repositoryID: repositoryID + 1},
			{name: "absent"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rig := testserver.NewTaskWorkflowRig(t)
				observe := startSignedPullIntake(t, rig)
				at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
				observe(number, repositoryID, pullID, at, "opened", "Dispatch: "+rig.Issue.Key)
				checkSignedPullIdentityAt(t, rig, number, repositoryID, pullID, at)
				editAt := at.Add(time.Second)
				observe(number, tc.repositoryID, 0, editAt, "edited", "Updated description.")
				if tc.repositoryID > 0 {
					checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
					checkSignedPullIdentityAt(t, rig, number, repositoryID, pullID, at)
				} else {
					checkSignedPullIdentityAt(t, rig, number, 0, 0, editAt)
				}
			})
		}
	})

	t.Run("a new signed opening supersedes an unidentified merge", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		observe := startSignedPullIntake(t, rig)
		at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
		oldBody := "Dispatch: " + rig.Issue.Key
		observe(number, repositoryID, pullID, at.Add(-2*time.Second), "opened", oldBody)
		apitest.SeedExec(t, rig.Database, "store the prior pull's former head", `
			insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4)`,
			apitest.SettlementRepo, number, signedPullBase, at.Add(-time.Second))
		observe(number, 0, 0, at, "closed", oldBody)
		const readMerge = `select state, coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0),
			coalesce(merge_commit_sha, ''), merged_at is not null, coalesce(issue_key, ''), closed_at
			from pull_request_heads where repo = $1 and number = $2`
		var state, merge, issue string
		var repoID, id int64
		var hasMergeTime bool
		var closedAt time.Time
		read := func() {
			t.Helper()
			if err := rig.Database.Pool.QueryRow(t.Context(), readMerge, apitest.SettlementRepo, number).
				Scan(&state, &repoID, &id, &merge, &hasMergeTime, &issue, &closedAt); err != nil {
				t.Fatal(err)
			}
		}
		read()
		if state != "merged" || repoID != 0 || id != 0 || merge != apitest.TaskWorkflowHead || !hasMergeTime || issue != rig.Issue.Key {
			t.Fatalf("old observation = %s/%d/%d/%s/%t/%s, want the unidentified merge at %s credited to %s",
				state, repoID, id, merge, hasMergeTime, issue, apitest.TaskWorkflowHead, rig.Issue.Key)
		}
		apitest.SeedExec(t, rig.Database, "store the previous pull's delivery record", `
			insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
			values ($1, $2, 'The old pull', $3, 'example-author', $4, $4, $5)`,
			apitest.SettlementRepo, number, fmt.Sprintf("https://github.com/%s/pull/%d", apitest.SettlementRepo, number), at, rig.Issue.Key)
		const countDeliveries = `select count(*) from delivery_pull_requests where repo = $1 and number = $2`
		const countFormerHeads = `select count(*) from pull_request_former_heads where repo = $1 and number = $2`
		if got := apitest.CountRows(t, rig.Database, countFormerHeads, apitest.SettlementRepo, number); got != 1 {
			t.Fatalf("the old pull has %d former heads before replacement, want 1", got)
		}
		if got := apitest.CountRows(t, rig.Database, countDeliveries, apitest.SettlementRepo, number); got != 1 {
			t.Fatalf("the old pull has %d delivery records before replacement, want 1", got)
		}
		observe(number, repositoryID+1, pullID+1, at.Add(time.Second), "opened", "A new project under the same repository name.")
		observe(number, 0, 0, at, "closed", oldBody)
		observe(number, 0, 0, at, "closed", oldBody, "updated_at")
		observe(number, 0, 0, at, "closed", oldBody, "updated_at", "merged_at")
		read()
		if state != "open" || repoID != repositoryID+1 || id != pullID+1 || merge != "" || hasMergeTime {
			t.Fatalf("current observation = %s/%d/%d/%s/%t, want only the new opening (%d, %d) without the old merge",
				state, repoID, id, merge, hasMergeTime, repositoryID+1, pullID+1)
		}
		if !closedAt.Equal(at) {
			t.Fatalf("the rejected old merge advanced the close boundary to %s, want %s", closedAt, at)
		}
		checkSignedPullIdentityAt(t, rig, number, repositoryID+1, pullID+1, at.Add(time.Second))
		checkSignedPullHead(t, rig, number, repositoryID+1, pullID+1, "open", "", true, false)
		if got := apitest.CountRows(t, rig.Database, countDeliveries, apitest.SettlementRepo, number); got != 0 {
			t.Fatalf("the new pull still has %d delivery records from the previous lifetime, want 0", got)
		}
		if got := apitest.CountRows(t, rig.Database, countFormerHeads, apitest.SettlementRepo, number); got != 0 {
			t.Fatalf("the new pull still has %d former heads from the previous lifetime, want 0", got)
		}
		observe(number, repositoryID+1, pullID+1, at.Add(2*time.Second), "closed", "The replacement merged.", "updated_at")
		checkSignedPullHead(t, rig, number, repositoryID+1, pullID+1, "merged", "", true, false)
	})
}

func TestSignedMergeWithLateDateSettlesItsDestination(t *testing.T) {
	t.Parallel()
	const repo, number = apitest.SettlementRepo, apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	rig := testserver.NewTaskWorkflowRig(t)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	merge := strings.Repeat("ab", 20)
	observe := startSignedPullIntake(t, rig, func(event map[string]any) {
		pull := event["pull_request"].(map[string]any)
		base := pull["base"].(map[string]any)
		switch event["action"] {
		case "edited":
			base["ref"] = "staging"
			event["changes"] = map[string]any{"base": map[string]any{"ref": map[string]any{"from": "main"}}}
		case "closed":
			base["ref"] = "staging"
			pull["merge_commit_sha"] = merge
			if _, dated := pull["merged_at"]; dated {
				pull["merged_at"] = at.Format(time.RFC3339)
			}
		}
	})
	body := "Dispatch: " + rig.Issue.Key
	observe(number, repositoryID, pullID, at, "opened", body)
	observe(number, repositoryID, pullID, at, "edited", body)
	observe(number, repositoryID, pullID, at, "closed", body, "merged_at")
	checkMerge := func(wantBase string, wantUnordered bool, wantDate *time.Time) {
		t.Helper()
		var base, storedMerge string
		var unordered bool
		var mergedAt *time.Time
		if err := rig.Database.Pool.QueryRow(t.Context(), `select base_ref, merge_commit_sha, base_sha_unordered, merged_at
			from pull_request_heads where repo = $1 and number = $2`, repo, number).
			Scan(&base, &storedMerge, &unordered, &mergedAt); err != nil {
			t.Fatal(err)
		}
		if base != wantBase || storedMerge != merge || unordered != wantUnordered ||
			(wantDate == nil && mergedAt != nil) || (wantDate != nil && (mergedAt == nil || !mergedAt.Equal(*wantDate))) {
			t.Fatalf("stored merge = %s %s unordered=%t at %v, want %s %s unordered=%t at %v",
				base, storedMerge, unordered, mergedAt, wantBase, merge, wantUnordered, wantDate)
		}
	}
	checkMerge("main", true, nil)
	for range 2 {
		observe(number, repositoryID, pullID, at.Add(time.Second), "closed", body)
		checkMerge("staging", false, &at)
	}
}

func TestSignedReplacementOfAnOpenPullStartsItsOwnLifetime(t *testing.T) {
	t.Parallel()
	const repo, number = apitest.SettlementRepo, apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	rig := testserver.NewTaskWorkflowRig(t)
	send := startSignedPullEventSender(t, rig)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	send(repo, number, repositoryID, pullID, at, "opened", body, func(event map[string]any) {
		event["pull_request"].(map[string]any)["head"].(map[string]any)["sha"] = signedPullBase
	})
	send(repo, number, repositoryID, pullID, at.Add(time.Second), "synchronize", body, func(event map[string]any) {
		event["before"] = signedPullBase
	})
	const countFormer = `select count(*) from pull_request_former_heads where repo = $1 and number = $2 and head_sha = $3`
	formerHeads := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, countFormer, repo, number, signedPullBase)
	}
	if count := formerHeads(); count != 1 {
		t.Fatalf("the original pull has %d signed former heads, want 1", count)
	}
	replacementAt := at.Add(2 * time.Second)
	newBody := "A new repository under the same name."
	send(repo, number, repositoryID+1, pullID+1, replacementAt, "opened", newBody, func(map[string]any) {})
	checkSignedPullIdentityAt(t, rig, number, repositoryID+1, pullID+1, replacementAt)
	if count := formerHeads(); count != 0 {
		t.Fatalf("the replacement pull inherited %d signed former heads, want 0", count)
	}
	send(repo, number, repositoryID, pullID, at.Add(time.Second), "synchronize", body, func(event map[string]any) {
		event["before"] = signedPullBase
	})
	checkSignedPullIdentityAt(t, rig, number, repositoryID+1, pullID+1, replacementAt)
	if count := formerHeads(); count != 0 {
		t.Fatalf("a replay restored %d former heads to the replacement pull, want 0", count)
	}
}

func TestSignedSameTimestampMergeRequiresProtectedBase(t *testing.T) {
	const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	const sourceTask = "input"
	merge := strings.Repeat("a", 40)
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	for _, tc := range []struct {
		name, mergeBase                                  string
		omitPullID, omitRepositoryID, advanceWithoutTime bool
	}{
		{name: "same_base_main", mergeBase: "main"},
		{name: "retarget_at_same_timestamp", mergeBase: "staging"},
		{name: "retarget_with_missing_merge_pull_id", mergeBase: "staging", omitPullID: true},
		{name: "retarget_with_both_merge_ids_missing", mergeBase: "staging", omitPullID: true, omitRepositoryID: true},
		{name: "retarget_with_undated_merge_update", mergeBase: "staging", omitPullID: true, omitRepositoryID: true, advanceWithoutTime: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			observe := startSignedPullIntake(t, rig, func(event map[string]any) {
				pull := event["pull_request"].(map[string]any)
				base := pull["base"].(map[string]any)
				switch event["action"] {
				case "edited":
					base["ref"] = "staging"
					event["changes"] = map[string]any{"base": map[string]any{"ref": map[string]any{"from": "main"}}}
				case "closed":
					base["ref"] = tc.mergeBase
					pull["merge_commit_sha"] = merge
					if _, dated := pull["merged_at"]; dated {
						pull["merged_at"] = at.Format(time.RFC3339)
					}
				}
			})
			apitest.WantStatus(t, "register the plan",
				f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
					"source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": sourceTask, "role": "implementer", "merges": true}},
				}), http.StatusOK)
			apitest.SeedExec(t, f.Database, "record the protected main branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, signedPullBase)

			body := "Dispatch: " + f.Issue.Key
			observe(number, repositoryID, pullID, at, "opened", body)
			checkSignedPullHead(t, rig, number, repositoryID, pullID, "open", f.Issue.Key, true, false)
			worker := f.Worker(t, "session-signed-retarget-input")
			input := f.Take(t, sourceTask, f.Team)
			receipt := f.ReportFor(t, input, f.Confirm(t, input, f.Team, worker), worker, report.Facts{
				Summary: "Work published", Body: "{}", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: number},
			})

			type observation struct {
				state, head, merge, base, baseSHA      string
				eventAt                                time.Time
				mergedAt                               *time.Time
				repositoryID, pullID                   int64
				baseMatchesObservation, unordered, due bool
			}
			readPull := func() observation {
				t.Helper()
				var got observation
				err := f.Database.Pool.QueryRow(t.Context(), `select state, head_sha, coalesce(merge_commit_sha, ''), base_ref,
					coalesce(base_sha, ''), event_at, merged_at,
					coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0),
					coalesce(base_sha_head = head_sha and base_sha_ref = base_ref and base_sha_event_at = event_at, false),
					base_sha_unordered, checked_at is null
					from pull_request_heads where repo = $1 and number = $2`, repo, number).
					Scan(&got.state, &got.head, &got.merge, &got.base, &got.baseSHA, &got.eventAt, &got.mergedAt,
						&got.repositoryID, &got.pullID, &got.baseMatchesObservation, &got.unordered, &got.due)
				if err != nil {
					t.Fatalf("read signed pull observation: %v", err)
				}
				return got
			}
			mergeEventAt := at
			checkMergedPull := func() observation {
				t.Helper()
				got := readPull()
				if got.state != "merged" || got.head != head || got.merge != merge ||
					!got.eventAt.Equal(mergeEventAt) || got.mergedAt == nil || !got.mergedAt.Equal(at) {
					t.Fatalf("the signed close did not record the exact pull head, merge, and provider times: %+v", got)
				}
				return got
			}
			checkSettledBase := func(got observation) {
				t.Helper()
				if got.base != tc.mergeBase || got.baseSHA != signedPullBase || !got.baseMatchesObservation ||
					got.unordered || got.repositoryID != repositoryID || got.pullID != pullID {
					t.Errorf("the matching signed merge should settle the exact base %s at %s: %+v", tc.mergeBase, signedPullBase, got)
				}
			}
			if tc.mergeBase == "staging" {
				observe(number, repositoryID, pullID, at, "edited", body)
				if got := readPull(); got.state != "open" || got.head != head || got.merge != "" || got.mergedAt != nil ||
					!got.eventAt.Equal(at) || got.repositoryID != repositoryID || got.pullID != pullID ||
					got.base != "main" || got.baseSHA != signedPullBase || !got.baseMatchesObservation || !got.unordered || !got.due {
					t.Errorf("tied edit should retain the opening's exact base as unordered and leave a read due: %+v", got)
				}
			}

			mergeRepositoryID, mergePullID := repositoryID, pullID
			if tc.omitPullID {
				mergePullID = 0
			}
			if tc.omitRepositoryID {
				mergeRepositoryID = 0
			}
			observe(number, mergeRepositoryID, mergePullID, mergeEventAt, "closed", body)
			stored := checkMergedPull()
			if tc.omitPullID {
				if !stored.unordered || !stored.due {
					t.Errorf("a merge envelope missing the pull ID resolved the unordered base or cleared the read due: %+v", stored)
				}
				if tc.omitRepositoryID && (stored.repositoryID != 0 || stored.pullID != 0 || stored.base != "main") {
					t.Fatalf("the ambiguous merge should retain the opening's base ref without either identity: %+v", stored)
				}
				if tc.advanceWithoutTime {
					mergeEventAt = at.Add(time.Second)
					observe(number, 0, 0, mergeEventAt, "closed", body, "merged_at")
					if got := checkMergedPull(); got.repositoryID != 0 || got.pullID != 0 || got.base != "main" ||
						got.baseSHA != "" || got.baseMatchesObservation || !got.unordered || !got.due {
						t.Fatalf("advancing the event time without merge time or IDs made the old base usable: %+v", got)
					}
				}
				if err := delivery.MarkPullRequestHeadChecked(t.Context(), f.Database.Pool, repo, number, 0, time.Now()); err != nil {
					t.Fatal(err)
				}
				if got := checkMergedPull(); !got.unordered || got.due {
					t.Errorf("an unanswered read should leave the merged base unordered and record that the read ran: %+v", got)
				}
			} else {
				checkSettledBase(stored)
			}

			apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckAfterMerge)
			workflow := f.Workflow(t)
			wantDelivered := tc.mergeBase == "main"
			if !tc.omitPullID && !slices.ContainsFunc(workflow.PullRequests, func(p workflowstore.TaskPull) bool {
				return p.Repository == repo && p.Number == number && p.RepositoryID == repositoryID && p.PullID == pullID &&
					p.Head == head && p.State == "merged" && p.Merge == merge && p.Base == tc.mergeBase &&
					p.BaseCommit == signedPullBase && p.Protected == wantDelivered
			}) {
				t.Errorf("workflow does not project the exact signed merge on %s with protected=%t: %+v",
					tc.mergeBase, wantDelivered, workflow.PullRequests)
			}
			if tc.omitPullID && slices.ContainsFunc(workflow.PullRequests, func(p workflowstore.TaskPull) bool {
				return p.Repository == repo && p.Number == number && (p.Protected || p.BaseCommit != "")
			}) {
				t.Errorf("workflow offered a usable base for the unresolved merge: %+v", workflow.PullRequests)
			}
			if attempt := apitest.TaskAttemptIn(t, workflow, input); attempt.Report == nil ||
				attempt.Report.ID != receipt.ID || attempt.Report.Commit != head || attempt.Delivered != wantDelivered {
				t.Errorf("accepted report %s at %s should have Delivered=%t: %+v", receipt.ID, head, wantDelivered, attempt)
			}
			rig.ServeRepositoryRead(repo)
			closer := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			if !wantDelivered {
				if slices.ContainsFunc(workflow.Tasks, func(slot workflowstore.TaskSlot) bool {
					return strings.HasPrefix(slot.Key, "generated/production/")
				}) {
					t.Errorf("the signed merge outside protected main offered a production-check slot: %+v", workflow.Tasks)
				}
				response := closer.Close(t, f.Daemon, uuid.NewString(), closer.Revision(t))
				if state := closer.CloseState(t, f.Daemon); state.State != "open" || closer.Events(t, "issue.closed") != 0 {
					t.Errorf("the signed merge outside protected main let the issue close: %+v", state)
				}
				testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, sourceTask)
				if tc.omitPullID {
					observe(number, repositoryID, pullID, mergeEventAt, "closed", body)
					checkSettledBase(checkMergedPull())
				}
				return
			}

			testserver.WantCloseRefused(t, closer.Close(t, f.Daemon, uuid.NewString(), closer.Revision(t)),
				apicode.CloseCheckPending, "k1")
			passAfterMerge(t, f, "k1", merge)
			testserver.WantClosed(t, closer.Close(t, f.Daemon, uuid.NewString(), closer.Revision(t)), core.CloseOutcomeClosedForTest)
			if state := closer.CloseState(t, f.Daemon); state.State != "closed" || state.Disposition == nil ||
				*state.Disposition != "verified" || closer.Events(t, "issue.closed") != 1 {
				t.Fatalf("the exact main merge and its standing checks should verify close once: %+v", state)
			}
		})
	}
}

func TestSignedReplacementMergesFollowMergeTimeWhenUpdatesTie(t *testing.T) {
	t.Parallel()
	const number = apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	for _, newestFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("newest_first_%t", newestFirst), func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			send := startSignedPullEventSender(t, rig)
			closePull := func(repoID, id int64, sha string, mergedAt time.Time) {
				t.Helper()
				send(apitest.SettlementRepo, number, repoID, id, at, "closed", "Dispatch: "+rig.Issue.Key, func(event map[string]any) {
					pull := event["pull_request"].(map[string]any)
					pull["merge_commit_sha"], pull["merged_at"] = sha, mergedAt.Format(time.RFC3339)
				})
			}
			older := func() { closePull(repositoryID, pullID, strings.Repeat("a", 40), at.Add(-2*time.Second)) }
			newer := func() { closePull(repositoryID+1, pullID+1, strings.Repeat("b", 40), at.Add(-time.Second)) }
			if newestFirst {
				newer()
				older()
			} else {
				older()
				newer()
			}
			checkSignedPullIdentityAt(t, rig, number, repositoryID+1, pullID+1, at)
			var merge string
			var mergedAt time.Time
			if err := rig.Database.Pool.QueryRow(t.Context(), `select merge_commit_sha, merged_at from pull_request_heads
				where repo = $1 and number = $2`, apitest.SettlementRepo, number).Scan(&merge, &mergedAt); err != nil {
				t.Fatal(err)
			}
			if merge != strings.Repeat("b", 40) || !mergedAt.Equal(at.Add(-time.Second)) {
				t.Fatalf("stored merge = %s at %s, want the newer pull's merge", merge, mergedAt)
			}
		})
	}
}

func TestSignedDirectBlockerDeliveryRequiresTheAcceptedRevisionAndIdentity(t *testing.T) {
	t.Parallel()
	const repo, number, acceptedHead = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	const task = "input"
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	for _, tc := range []struct {
		name string
		head string
		id   int64
		owed bool
	}{
		{name: "unrelated_force_push", head: strings.Repeat("b", 40), id: pullID, owed: true},
		{name: "replacement_on_the_same_revision", head: acceptedHead, id: pullID + 1, owed: true},
		{name: "exact_revision_and_identity", head: acceptedHead, id: pullID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			f.SetPlan(t, map[string]any{"id": task, "role": "implementer", "merges": true})
			send := startSignedPullEventSender(t, rig)
			apitest.SeedExec(t, f.Database, "record the protected main branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, signedPullBase)
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + f.Issue.Key
			send(repo, number, repositoryID, pullID, at, "opened", body, func(map[string]any) {})
			worker := f.Worker(t, "session-signed-direct-blocker")
			attempt := f.Take(t, task, f.Team)
			receipt := f.ReportFor(t, attempt, f.Confirm(t, attempt, f.Team, worker), worker, report.Facts{
				Summary: "Work published", Verdict: "pass", Body: "{}", Commit: acceptedHead,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: number},
			})
			var savedHead string
			var savedRepoID, savedPullID int64
			if err := f.Database.Pool.QueryRow(t.Context(), `select commit_id, pull_repository_id, pull_request_id
				from workflow_run_reports where id = $1 and run_id = $2`, receipt.ID, attempt).
				Scan(&savedHead, &savedRepoID, &savedPullID); err != nil {
				t.Fatal(err)
			}
			if savedHead != acceptedHead || savedRepoID != repositoryID || savedPullID != pullID {
				t.Fatalf("accepted report recorded %s (%d, %d), want %s (%d, %d)", savedHead, savedRepoID, savedPullID, acceptedHead, repositoryID, pullID)
			}
			merge := strings.Repeat("a", 40)
			send(repo, number, repositoryID, tc.id, at.Add(time.Second), "closed", body, func(event map[string]any) {
				pull := event["pull_request"].(map[string]any)
				pull["head"].(map[string]any)["sha"] = tc.head
				pull["merge_commit_sha"] = merge
			})
			if n := apitest.CountRows(t, f.Database, `select count(*) from events where issue_key = $1
				and type = 'pull_request.finalized' and payload @> jsonb_build_object('repository', $2::text, 'number', $3::int,
					'state', 'merged', 'protected', true, 'head', $4::text, 'merge', $5::text)`,
				f.Issue.Key, repo, number, tc.head, merge); n != 1 {
				t.Fatalf("found %d protected finalizations for the observed pull, want 1", n)
			}
			checkSignedPullIdentityAt(t, rig, number, repositoryID, tc.id, at.Add(time.Second))
			var integrations, qualified, owed int64
			if err := f.Database.Pool.QueryRow(t.Context(), `
				select integrations, qualified, owed from issue_blocker_deliveries(array[$1::text])`, f.Issue.Key).
				Scan(&integrations, &qualified, &owed); err != nil {
				t.Fatal(err)
			}
			if integrations != 1 || (qualified == 1 && owed == 0) != !tc.owed || (qualified == 0 && owed == 1) != tc.owed {
				t.Fatalf("blocker delivery = (%d integrations, %d qualified, %d owed), want one integration with owed = %t",
					integrations, qualified, owed, tc.owed)
			}
		})
	}
}

func TestSignedForwardedDeliveryWaitsForAnOrderedJoiner(t *testing.T) {
	t.Parallel()
	const repo, source, joiner, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.SettlementPull + 1, apitest.TaskWorkflowHead
	const task = "input"
	sourceMerge, joinerMerge := strings.Repeat("a", 40), strings.Repeat("b", 40)
	repositoryID, sourceID := apitest.TestPullIDs(repo, source)
	_, joinerID := apitest.TestPullIDs(repo, joiner)
	for _, order := range []string{"source_closes_first", "joiner_closes_first", "intermediate_order_confirmation"} {
		t.Run(order, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			send := startSignedPullEventSender(t, rig)
			joinedIssue := apitest.CreateIssue(t, f.Handler, map[string]any{
				"project": core.LegionProjectOfForTest(f.Issue.Key), "title": "Integrate the reported work", "force": true,
			}, "alice")
			f.SetPlan(t, map[string]any{"id": task, "role": "implementer", "merges": true})
			apitest.SeedExec(t, f.Database, "record the protected main branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, signedPullBase)

			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			sourceBody, joinerBody := "Dispatch: "+f.Issue.Key, "Dispatch: "+joinedIssue.Key
			send(repo, source, repositoryID, sourceID, at, "opened", sourceBody, func(map[string]any) {})
			checkSignedPullHead(t, rig, source, repositoryID, sourceID, "open", f.Issue.Key, true, false)
			sendJoiner := func(action, base string, pullID int64) {
				t.Helper()
				send(repo, joiner, repositoryID, pullID, at.Add(2*time.Second), action, joinerBody, func(event map[string]any) {
					pull := event["pull_request"].(map[string]any)
					pull["head"].(map[string]any)["sha"] = sourceMerge
					pull["base"].(map[string]any)["ref"] = base
					switch action {
					case "edited":
						event["changes"] = map[string]any{"base": map[string]any{"ref": map[string]any{"from": "main"}}}
					case "closed":
						pull["merge_commit_sha"] = joinerMerge
					}
				})
			}

			worker := f.Worker(t, "session-signed-forward-input")
			attempt := f.Take(t, task, f.Team)
			receipt := f.ReportFor(t, attempt, f.Confirm(t, attempt, f.Team, worker), worker, report.Facts{
				Summary: "Work published", Verdict: "pass", Body: "{}", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: source},
			})
			closeSource := func() {
				t.Helper()
				send(repo, source, repositoryID, sourceID, at.Add(time.Second), "closed", sourceBody, func(event map[string]any) {
					event["pull_request"].(map[string]any)["merge_commit_sha"] = sourceMerge
				})
			}
			closeUnorderedJoiner := func() {
				t.Helper()
				sendJoiner("opened", "main", joinerID)
				sendJoiner("edited", "staging", joinerID)
				sendJoiner("closed", "staging", 0)
			}
			if order == "source_closes_first" {
				closeSource()
				var directlyFinalized bool
				if err := f.Database.Pool.QueryRow(t.Context(), `select exists (
					select from events where issue_key = $1 and type = 'pull_request.finalized'
					and payload @> jsonb_build_object('repository', $2::text, 'number', $3::int,
						'state', 'merged', 'merge', $4::text, 'protected', true)
				)`, f.Issue.Key, repo, source, sourceMerge).Scan(&directlyFinalized); err != nil || !directlyFinalized {
					t.Fatalf("the source did not have a protected finalization before the joiner arrived: %t, %v", directlyFinalized, err)
				}
				closeUnorderedJoiner()
			} else {
				closeUnorderedJoiner()
				closeSource()
			}

			if order == "intermediate_order_confirmation" {
				terminal := joiner + 1
				_, terminalID := apitest.TestPullIDs(repo, terminal)
				terminalMerge := strings.Repeat("c", 40)
				send(repo, terminal, repositoryID, terminalID, at.Add(3*time.Second), "closed", joinerBody, func(event map[string]any) {
					pull := event["pull_request"].(map[string]any)
					pull["head"].(map[string]any)["sha"] = joinerMerge
					pull["merge_commit_sha"] = terminalMerge
				})
			}
			checkJoiner := func(wantUnordered bool) {
				t.Helper()
				var storedHead, merge, base, state, issue string
				var storedRepositoryID, storedPullID int64
				var unordered, complete bool
				if err := f.Database.Pool.QueryRow(t.Context(), `select head_sha, merge_commit_sha, base_ref, state,
					coalesce(issue_key, ''), coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0),
					base_sha_unordered, attribution_complete
					from pull_request_heads where repo = $1 and number = $2`, repo, joiner).
					Scan(&storedHead, &merge, &base, &state, &issue, &storedRepositoryID, &storedPullID, &unordered, &complete); err != nil {
					t.Fatal(err)
				}
				if storedHead != sourceMerge || merge != joinerMerge || base != "main" || state != "merged" ||
					issue != joinedIssue.Key || storedRepositoryID != repositoryID || storedPullID != joinerID ||
					unordered != wantUnordered || !complete {
					t.Fatalf("joiner #%d stored %s/%s on %s, state %s, issue %s, IDs (%d, %d), complete %t, unordered %t (want %t)",
						joiner, storedHead, merge, base, state, issue, storedRepositoryID, storedPullID, complete, unordered, wantUnordered)
				}
			}
			checkDelivery := func(wantDelivered bool, wantQualified, wantOwed int64) {
				t.Helper()
				workflow := f.Workflow(t)
				if !slices.ContainsFunc(workflow.PullRequests, func(p workflowstore.TaskPull) bool {
					return p.Repository == repo && p.Number == source && p.RepositoryID == repositoryID && p.PullID == sourceID &&
						p.Head == head && p.Merge == sourceMerge && p.Base == "main" && p.State == "merged" && !p.Protected
				}) {
					t.Fatalf("workflow did not show the source's exact unprotected merge: %+v", workflow.PullRequests)
				}
				result := apitest.TaskAttemptIn(t, workflow, attempt)
				if result.Report == nil || result.Report.ID != receipt.ID || result.Report.Commit != head || result.Delivered != wantDelivered {
					t.Errorf("the signed joiner should leave report %s at %s with Delivered=%t: %+v", receipt.ID, head, wantDelivered, result)
				}
				if slot := apitest.TaskSlotIn(t, workflow, task); slot.DeliveryReady == nil || *slot.DeliveryReady != wantDelivered {
					t.Errorf("workflow delivery readiness should be %t: %+v", wantDelivered, slot)
				}
				var integrations, qualified, owed int64
				if err := f.Database.Pool.QueryRow(t.Context(), `
					select integrations, qualified, owed from issue_blocker_deliveries(array[$1::text])`, f.Issue.Key).
					Scan(&integrations, &qualified, &owed); err != nil {
					t.Fatal(err)
				}
				if integrations != 1 || qualified != wantQualified || owed != wantOwed {
					t.Errorf("blocker delivery = (%d integrations, %d qualified, %d owed); want (1, %d, %d)",
						integrations, qualified, owed, wantQualified, wantOwed)
				}
			}

			checkJoiner(true)
			checkDelivery(false, 0, 1)
			if order == "intermediate_order_confirmation" {
				waiter := apitest.CreateIssue(t, f.Handler, map[string]any{
					"project": core.LegionProjectOfForTest(f.Issue.Key), "title": "Wait for the original work", "force": true,
				}, "alice")
				apitest.EnablePlannedBlockerDelivery(t, f.Database)
				apitest.PatchRankOrderIssue(t, f.Handler, waiter.Key, map[string]any{"needs_add": []string{f.Issue.Key}})
				readWait := func(want ...string) {
					t.Helper()
					var unmet []string
					if err := f.Database.Pool.QueryRow(t.Context(), `select `+store.IssueUnmetBlockersOf("$1::text"), waiter.Key).Scan(&unmet); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(unmet, want) {
						t.Fatalf("whole-issue wait = %v, want %v", unmet, want)
					}
				}
				countNotices := func() int64 {
					t.Helper()
					return apitest.CountRows(t, f.Database, `select count(*) from events where issue_key = $1 and type = 'issue.eligibility_changed'`, waiter.Key)
				}
				countFinalizations := func() int64 {
					t.Helper()
					return apitest.CountRows(t, f.Database, `select count(*) from events where issue_key = $1 and type = 'pull_request.finalized'`, joinedIssue.Key)
				}
				readWait(f.Issue.Key)
				before, finalized := countNotices(), countFinalizations()
				if finalized != 2 {
					t.Fatalf("the two joiners have %d finalizations before confirmation, want 2", finalized)
				}
				sendJoiner("closed", "main", joinerID)
				checkJoiner(false)
				readWait()
				if after := countNotices(); after != before+1 {
					t.Errorf("ordering the intermediate base changed the waiter's eligibility notices from %d to %d, want one new notice", before, after)
				}
				if after := countFinalizations(); after != finalized {
					t.Errorf("ordering the intermediate base changed the joiners' number of finalizations from %d to %d", finalized, after)
				}
				sendJoiner("closed", "main", joinerID)
				if after := countNotices(); after != before+1 {
					t.Errorf("replaying the same base proof left %d eligibility notices, want %d", after, before+1)
				}
				checkDelivery(true, 1, 0)
				return
			}
			sendJoiner("closed", "main", joinerID)
			checkJoiner(false)
			checkDelivery(true, 1, 0)
		})
	}
}

const signedPullBase = "0000000000000000000000000000000000000001"

func checkSignedPullIdentityAt(t *testing.T, rig testserver.TaskWorkflowRig, number int, repositoryID, pullID int64, at time.Time) {
	t.Helper()
	var gotRepositoryID, gotPullID int64
	var gotAt time.Time
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0), event_at
		from pull_request_heads where repo = $1 and number = $2`, apitest.SettlementRepo, number).
		Scan(&gotRepositoryID, &gotPullID, &gotAt); err != nil {
		t.Fatal(err)
	}
	if gotRepositoryID != repositoryID || gotPullID != pullID || !gotAt.Equal(at) {
		t.Fatalf("stored identity = (%d, %d) at %s, want (%d, %d) at %s", gotRepositoryID, gotPullID, gotAt, repositoryID, pullID, at)
	}
}

func startSignedPullIntake(t *testing.T, rig testserver.TaskWorkflowRig, customize ...func(map[string]any)) func(number int, repositoryID, pullID int64, at time.Time, action, body string, omittedFields ...string) {
	t.Helper()
	send := startSignedPullEventSender(t, rig)
	return func(number int, repositoryID, pullID int64, at time.Time, action, body string, omittedFields ...string) {
		t.Helper()
		send(apitest.SettlementRepo, number, repositoryID, pullID, at, action, body, func(event map[string]any) {
			pull := event["pull_request"].(map[string]any)
			for _, field := range omittedFields {
				delete(pull, field)
			}
			for _, edit := range customize {
				edit(event)
			}
		})
	}
}

func startSignedRepositoryPullIntake(t *testing.T, rig testserver.TaskWorkflowRig) func(repo string, number int, repositoryID, pullID int64, at time.Time, action, body string, changeHead ...func(map[string]any)) {
	t.Helper()
	send := startSignedPullEventSender(t, rig)
	return func(repo string, number int, repositoryID, pullID int64, at time.Time, action, body string, changeHead ...func(map[string]any)) {
		t.Helper()
		send(repo, number, repositoryID, pullID, at, action, body, func(event map[string]any) {
			pull := event["pull_request"].(map[string]any)
			head := pull["head"].(map[string]any)
			for _, edit := range changeHead {
				edit(head)
			}
		})
	}
}

func startSignedPullEventSender(t *testing.T, rig testserver.TaskWorkflowRig) func(repo string, number int, repositoryID, pullID int64, at time.Time, action, body string, edit func(map[string]any)) {
	t.Helper()
	rig.ServeRepositoryRead(apitest.SettlementRepo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.SettlementRepo)

	rejectRead := func(w http.ResponseWriter, request *http.Request) {
		t.Errorf("the pull request intake made a GitHub request: %s %s", request.Method, request.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}
	repoPath := "/repos/" + apitest.SettlementRepo
	rig.Github.Answer(http.MethodGet, repoPath+"/installation", rejectRead)
	rig.Github.Answer(http.MethodGet, fmt.Sprintf("%s/pulls/%d", repoPath, apitest.SettlementPull), rejectRead)
	rig.Github.Answer(http.MethodGet, repoPath, rejectRead)
	rig.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation), rejectRead)

	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch("example-worker", natslayout.StoreAccountWords())
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	publisher, err := envoybustest.ConnectOwningStream([]string{server.AdminURL}, envoybustest.WithName("listener-publisher"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	callers, err := rig.Database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	deps := api.ServerDepsForTest(rig.Served)
	ctx, cancel := context.WithCancel(t.Context())
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{server.URL()}, envoybustest.WithName(name), envoybustest.WithEnvironment(testnats.SeedOnly(seed)))
		},
		Pool: rig.Database.Pool, Leases: leases, Broker: deps.Events, Attributor: deps.Attributor,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); stop() })
	js := publisher.JS()
	const stream, durable = testnatsstream.NotificationsStream, "delivery-pull-requests"
	wait := natsgo.Context(testwait.ReadingContext(t))
	testwait.Until(t, "the pull request durable to bind", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable, wait)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("push bound = %t", info.PushBound), info.PushBound
	})

	const secret = "report-pull-webhook-test"
	route := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	return func(repo string, number int, repositoryID, pullID int64, at time.Time, action, body string, edit func(map[string]any)) {
		t.Helper()
		owner, name, _ := strings.Cut(repo, "/")
		repository := map[string]any{"full_name": repo, "name": name, "owner": map[string]any{"login": owner}}
		if repositoryID > 0 {
			repository["id"] = repositoryID
		}
		head := map[string]any{"sha": apitest.TaskWorkflowHead, "ref": "legion/work", "repo": repository}
		pull := map[string]any{
			"number": number, "state": "open", "title": "Add widget support",
			"body": body, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
			"user": map[string]any{"login": "example-author"}, "updated_at": at.Format(time.RFC3339),
			"head": head,
			"base": map[string]any{"sha": signedPullBase, "ref": "main", "repo": repository},
		}
		if pullID > 0 {
			pull["id"] = pullID
		}
		if action == "closed" {
			pull["state"], pull["merged"] = "closed", true
			pull["merge_commit_sha"], pull["merged_at"] = apitest.TaskWorkflowHead, at.Format(time.RFC3339)
		}
		event := map[string]any{"action": action, "number": number, "repository": repository, "pull_request": pull}
		edit(event)
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		apitest.PostSignedDelivery(t, route, secret, "pull_request", uuid.NewString(), payload, nil)
		wait := natsgo.Context(testwait.Context(t))
		subject := contracts.GithubResourceSubject(owner, name, "pr", fmt.Sprint(number))
		stored, err := js.GetLastMsg(stream, subject, wait)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the pull request durable to acknowledge the webhook", func() (string, bool) {
			info, err := js.ConsumerInfo(stream, durable, wait)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("acknowledged through %d, want %d", info.AckFloor.Stream, stored.Sequence), info.AckFloor.Stream >= stored.Sequence
		})
	}
}

func checkSignedPullHead(t *testing.T, rig testserver.TaskWorkflowRig, number int, repositoryID, pullID int64, state, issue string, complete, readDue bool) {
	t.Helper()
	checkSignedRepositoryPullHead(t, rig, apitest.SettlementRepo, number, repositoryID, pullID, state, issue, complete, readDue)
}

func checkSignedRepositoryPullHead(t *testing.T, rig testserver.TaskWorkflowRig, repository string, number int, repositoryID, pullID int64, state, issue string, complete, readDue bool) {
	t.Helper()
	var gotRepository, gotPull int64
	var gotHead, gotBase, gotBaseSHA, gotState, gotIssue string
	var gotComplete, awaitingRead bool
	err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0), head_sha, base_ref,
		base_sha, state, coalesce(issue_key, ''), attribution_complete, checked_at is null
		from pull_request_heads where repo = $1 and number = $2`, repository, number).
		Scan(&gotRepository, &gotPull, &gotHead, &gotBase, &gotBaseSHA, &gotState, &gotIssue, &gotComplete, &awaitingRead)
	if err != nil {
		t.Fatal(err)
	}
	if gotRepository != repositoryID || gotPull != pullID || gotHead != apitest.TaskWorkflowHead || gotBase != "main" || gotBaseSHA != signedPullBase ||
		gotState != state || gotIssue != issue || gotComplete != complete || awaitingRead != readDue {
		t.Fatalf("stored pull = (%d, %d) at %s against %s (%s), state %q, issue %q, complete %t, read due %t; want (%d, %d) at %s against main (%s), state %q, issue %q, complete %t, read due %t",
			gotRepository, gotPull, gotHead, gotBase, gotBaseSHA, gotState, gotIssue, gotComplete, awaitingRead,
			repositoryID, pullID, apitest.TaskWorkflowHead, signedPullBase, state, issue, complete, readDue)
	}
}

func TestBoundImplementerUsesTheProvedHeadAfterARename(t *testing.T) {
	t.Parallel()
	const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(original, number)
	rig := testserver.NewTaskWorkflowRig(t)
	observe := startSignedRepositoryPullIntake(t, rig)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	observe(original, number, repositoryID, pullID, at, "opened", body)
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "pull_request": number})

	apitest.SeedExec(t, rig.Database, "retain the original pre-upgrade repository observation", `
		update pull_request_heads set verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
		where repo = $1 and number = $2`, original, number)
	ctx, now := t.Context(), time.Now()
	originalOffer := func() *delivery.PullRequestHead {
		t.Helper()
		offers, err := delivery.StalePullRequestHeads(ctx, rig.Database.Pool, 50, now, now.Add(-delivery.ReconcileInterval/2))
		if err != nil {
			t.Fatal(err)
		}
		for _, offer := range offers {
			if offer.Repo == original && offer.Number == number {
				return &offer
			}
		}
		return nil
	}
	if offer := originalOffer(); offer == nil || offer.PullRepositoryID != repositoryID || offer.PullRequestID != pullID {
		t.Fatalf("reconciliation offer = %+v, want %s#%d with repository and pull IDs %d/%d", offer, original, number, repositoryID, pullID)
	}
	observe(renamed, number, repositoryID, pullID, at.Add(time.Second), "edited", body)
	checkSignedRepositoryPullHead(t, rig, renamed, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	var oldHead, newHead string
	var oldSeen bool
	for _, pull := range testserver.ReadOriginalPullWorkflow(t, rig).PullRequests {
		if pull.Repository == original && pull.Number == number {
			oldHead = pull.Head
			oldSeen = true
		}
		if pull.Repository == renamed && pull.Number == number {
			newHead = pull.Head
		}
	}
	if !oldSeen || oldHead != "" || newHead != apitest.TaskWorkflowHead {
		t.Fatalf("projected heads under the old and new names = %q (present %t) and %q", oldHead, oldSeen, newHead)
	}
	if offer := originalOffer(); offer != nil {
		t.Fatalf("reconciliation unexpectedly offers the superseded spelling: %+v", offer)
	}

	team := uuid.NewString()
	attempt := rig.Take(t, "work", team)
	worker := rig.Worker(t, "session-renamed-implementer")
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
		ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: original, PullRequest: number}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	response := rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm implementation on the proved renamed pull", response, http.StatusOK))
	if p := confirmation.Placement; p == nil || p.Repository != renamed || p.PullRequest != number ||
		p.Revision != newHead || p.RepositoryID != repositoryID || p.PullID != pullID {
		t.Fatalf("implementation placement = %+v, want %s#%d at %s with IDs %d/%d", p, renamed, number, newHead, repositoryID, pullID)
	}
	binding.Repository, binding.Revision = renamed, newHead
	response = rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
	replay := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the exact placement before starting the implementer", response, http.StatusOK))
	if replay.Placement == nil || *replay.Placement != *confirmation.Placement {
		t.Fatalf("implementation placement changed on confirmation: %+v", replay.Placement)
	}
}

func TestReturnedImplementerUsesNewestObservationOfItsBoundPull(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		rename, push, takeover, reportOnly, fork bool
		reportAtRenamedRepository                bool
		legacyReportAt                           string
		takeoverNumberOffset                     int
		takeoverBeforeReport                     bool
	}{
		{name: "same name and head"},
		{name: "rename at the same head", rename: true},
		{name: "released daemon exact request and report under former name", rename: true, legacyReportAt: apitest.SettlementRepo},
		{name: "released daemon exact request and report under renamed repository", rename: true, legacyReportAt: "acme/widgets-renamed"},
		{name: "rename and push", rename: true, push: true},
		{name: "former name taken over", rename: true, takeover: true},
		{name: "former name taken over at a different pull number before exact launch", rename: true, takeover: true, takeoverNumberOffset: 1},
		{name: "former name taken over at a different pull number before report", rename: true, takeover: true, takeoverNumberOffset: 1, takeoverBeforeReport: true},
		{name: "former name taken over after a verified report", rename: true, takeover: true, reportOnly: true},
		{name: "verified prior report used the renamed repository", rename: true, takeover: true, reportOnly: true, reportAtRenamedRepository: true},
		{name: "rename to a pull with a fork head", rename: true, fork: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
			const firstHead = apitest.TaskWorkflowHead
			repositoryID, pullID := apitest.TestPullIDs(original, number)
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString(),
				Settler: apidelivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(rig.Served), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})}
			observe := startSignedRepositoryPullIntake(t, rig)
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + rig.Issue.Key
			observe(original, number, repositoryID, pullID, at, "opened", body)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "pull_request": number, "merges": false},
				map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
			first, implementer := rig.Take(t, "work", f.Team), rig.Worker(t, "session-implementer")
			firstBinding := f.ConfirmAt(t, first, implementer, firstHead)
			produced := f.ReportFor(t, first, firstBinding, implementer, report.Facts{Summary: "First implementation", Commit: firstHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: original, Number: number, RepositoryID: repositoryID, PullID: pullID}})
			check, tester := rig.Take(t, "test", f.Team), rig.Worker(t, "session-tester")
			checkBinding := f.ConfirmAt(t, check, tester, firstHead)
			f.PublishAt(t, firstHead, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
				Check: "a-proof", State: "no", Reason: "fail", Version: 1}))
			receipt := f.ReportFor(t, check, checkBinding, tester, report.Facts{Summary: "Return first implementation", FailedTasks: []string{"work"}, Body: "{}"})
			f.RequireStoredDecision(t, receipt.ID, "fail")
			returned := rig.TakeReturned(t, "work", "", produced, []string{receipt.ID})
			if got := apitest.TaskAttemptIn(t, f.Workflow(t), returned); got.Previous != first {
				t.Fatalf("returned attempt %s follows %q, want %s", returned, got.Previous, first)
			}
			if tc.reportOnly {
				if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports
					where issue_key = $1 and run_id = $2 and pull_identity_checked
					  and pull_repository_id = $3 and pull_request_id = $4`, rig.Issue.Key, first, repositoryID, pullID); count != 1 {
					t.Fatalf("verified reports with the original pull IDs = %d, want one", count)
				}
				apitest.SeedExec(t, rig.Database, "restore a binding made before it stored the pull IDs", `
					update workflow_task_pull_requests set original_repository_id = null, original_pull_request_id = null
					where issue_key = $1 and repo = $2 and number = $3`, rig.Issue.Key, original, number)
			}
			repository, head := original, firstHead
			if tc.rename {
				repository = renamed
				observe(renamed, number, repositoryID, pullID, at.Add(time.Second), "edited", body)
			}
			if tc.reportAtRenamedRepository {
				apitest.SeedExec(t, rig.Database, "restore a prior launch and report that followed the rename", `
					update workflow_run_launches set placement = jsonb_set(placement, '{repository}', to_jsonb($3::text))
					where issue_key = $1 and run_id = $2`, rig.Issue.Key, first, renamed)
				apitest.SeedExec(t, rig.Database, "restore the verified report's repository name", `
					update workflow_run_reports set result_pull_request = jsonb_set(result_pull_request, '{repository}', to_jsonb($3::text))
					where issue_key = $1 and run_id = $2`, rig.Issue.Key, first, renamed)
			}
			if tc.push {
				head = strings.Repeat("c", 40)
				observe(renamed, number, repositoryID, pullID, at.Add(2*time.Second), "synchronize", body,
					func(fields map[string]any) { fields["sha"] = head })
			}
			if tc.fork {
				observe(renamed, number, repositoryID, pullID, at.Add(2*time.Second), "synchronize", body, func(fields map[string]any) {
					fields["repo"] = map[string]any{"id": repositoryID + 1, "full_name": "contributor/widgets", "name": "widgets",
						"owner": map[string]any{"login": "contributor"}}
				})
			}
			observeTakeover := func() {
				t.Helper()
				foreignNumber := number + tc.takeoverNumberOffset
				foreignRepositoryID, foreignPullID := repositoryID+1000000, pullID+1000000
				observe(original, foreignNumber, foreignRepositoryID, foreignPullID, at.Add(3*time.Second), "opened", body)
				checkSignedRepositoryPullHead(t, rig, original, foreignNumber, foreignRepositoryID, foreignPullID, "open", "", true, false)
			}
			if tc.takeover && !tc.takeoverBeforeReport {
				observeTakeover()
			}
			if !tc.takeover || tc.takeoverNumberOffset != 0 {
				checkSignedRepositoryPullHead(t, rig, original, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
			}
			view := f.Workflow(t)
			// Decode the added field through JSON so this regression can run against a server that omits it.
			attemptJSON, err := json.Marshal(apitest.TaskAttemptIn(t, view, returned))
			if err != nil {
				t.Fatal(err)
			}
			var projected struct {
				BoundPull *report.ResultPullRequest `json:"bound_pull"`
			}
			if err := json.Unmarshal(attemptJSON, &projected); err != nil {
				t.Fatal(err)
			}
			want := report.ResultPullRequest{Repository: repository, Number: number, RepositoryID: repositoryID, PullID: pullID}
			if tc.rename && (projected.BoundPull == nil || *projected.BoundPull != want) {
				t.Fatalf("returned attempt's bound pull = %+v, want %+v", projected.BoundPull, want)
			}
			worker := rig.Worker(t, "session-returned-implementer")
			binding := report.Binding{TeamRun: f.Team, Session: worker.Token, BindingID: uuid.NewString(),
				ReadinessRevision: rig.LaunchRevision(t, returned), Repository: original, PullRequest: number, Revision: firstHead}
			path := "/runs/" + returned + "/launches/1" + apitest.DurableReportBind
			if tc.legacyReportAt != "" {
				checkOlderDaemonRenameLaunch(t, f, binding, returned, want, tc.legacyReportAt)
				return
			}
			if tc.takeoverNumberOffset != 0 {
				binding.AgentKey = "work"
			}
			if tc.takeoverBeforeReport {
				launched := apitest.WantStatus(t, "confirm the exact former-name launch before takeover",
					rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusOK)
				placement := apitest.DecodeBody[report.Confirmation](t, launched).Placement
				wantFormer := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: original,
					PullRequest: number, Revision: firstHead, RepositoryID: repositoryID, PullID: pullID}
				if placement == nil || *placement != wantFormer {
					t.Fatalf("exact launch placement = %+v, want %+v", placement, wantFormer)
				}
				observeTakeover()
				checkSignedRepositoryPullHead(t, rig, original, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
				result := report.ResultPullRequest{Repository: original, Number: number}
				answer := f.Submit(t, returned, binding.BindingID, worker, report.Facts{
					Summary: "Second implementation under the former name", Commit: firstHead, Body: "{}", PullRequest: &result,
				})
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the report of the already bound launch", answer, http.StatusOK))
				if !receipt.ForLaunch(rig.Issue.Key, returned, 1, worker.Token) || receipt.Status != report.Accepted {
					t.Fatalf("report receipt = %+v, want acceptance for the original launch", receipt)
				}
				var savedRepositoryID, savedPullID int64
				var checked bool
				err := rig.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id, pull_identity_checked
					from workflow_run_reports where issue_key = $1 and id = $2`, rig.Issue.Key, receipt.ID).
					Scan(&savedRepositoryID, &savedPullID, &checked)
				if err != nil || !checked || savedRepositoryID != repositoryID || savedPullID != pullID {
					t.Fatalf("report %s stored repository ID %d and pull ID %d (checked %t), want %d and %d: %v",
						receipt.ID, savedRepositoryID, savedPullID, checked, repositoryID, pullID, err)
				}
				workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				delivery := workflow.DeliveryPull(workflow.Attempt(returned))
				if delivery == nil || delivery.Repository != renamed || delivery.Number != number || delivery.Head != firstHead ||
					delivery.RepositoryID != repositoryID || delivery.PullID != pullID {
					t.Fatalf("delivery pull = %+v, want %+v at %s", delivery, want, firstHead)
				}
				t.Logf("accepted report %s stored repository ID %d and pull ID %d and delivers to %s#%d",
					receipt.ID, savedRepositoryID, savedPullID, delivery.Repository, delivery.Number)
				return
			} else if tc.push || tc.takeover {
				apitest.WantStatus(t, "refuse an exact request from before the rename",
					rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusConflict)
				if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
					rig.Issue.Key, returned); count != 0 {
					t.Fatalf("the stale exact confirmation recorded %d launches", count)
				}
			}
			if tc.rename {
				binding.Revision = ""
			}
			if tc.takeoverNumberOffset != 0 {
				binding.Session = ""
			}
			if tc.fork {
				apitest.WantStatus(t, "refuse the returned implementation on a fork head",
					rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusConflict)
				if count := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
					rig.Issue.Key, returned); count != 0 {
					t.Fatalf("a confirmation without own-repository proof recorded %d launches", count)
				}
				return
			}
			confirm := func(binding report.Binding) report.Confirmation {
				t.Helper()
				response := rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
				return apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the returned implementation", response, http.StatusOK))
			}
			initial := confirm(binding).Placement
			if initial == nil || initial.Repository != repository || initial.PullRequest != number ||
				initial.RepositoryID != repositoryID || initial.PullID != pullID || initial.Revision != head {
				t.Fatalf("implementation placement = %+v, want %+v at %s", initial, want, head)
			}
			binding.Repository, binding.Revision = repository, head
			if replay := confirm(binding).Placement; replay == nil || *replay != *initial {
				t.Fatalf("replaying the exact confirmation returned %+v, want %+v", replay, initial)
			}
		})
	}
}

func checkOlderDaemonRenameLaunch(t *testing.T, f testserver.TaskSettlementFixture, binding report.Binding, attempt string, renamed report.ResultPullRequest, reportRepository string) {
	t.Helper()
	// These are the fields v51.0.0's taskLaunchBinding sends for a ready worker.
	binding.AgentKey = "work"
	path := "/runs/" + attempt + "/launches/"
	want := report.Placement{Workspace: "issue", PlaceKey: f.Issue.Key, Repository: binding.Repository,
		Revision: binding.Revision, PullRequest: binding.PullRequest, RepositoryID: renamed.RepositoryID, PullID: renamed.PullID}
	confirm := func(launch int, binding report.Binding) string {
		t.Helper()
		response := apitest.WantStatus(t, "accept the released daemon's exact request under the former name",
			f.Call(t, http.MethodPut, fmt.Sprintf("%s%d%s", path, launch, apitest.DurableReportBind), f.Daemon, binding), http.StatusOK)
		got := apitest.DecodeBody[report.Confirmation](t, response)
		if got.Placement == nil || *got.Placement != want || got.ReportWriteRoute != report.DurableWriteRoute {
			t.Fatalf("confirmation = %+v, want durable placement %+v", got, want)
		}
		return response.Body.String()
	}
	first := confirm(1, binding)
	if replay := confirm(1, binding); replay != first {
		t.Fatalf("the first confirmation replay changed from %s to %s", first, replay)
	}
	apitest.WantStatus(t, "retire the first launch of the returned attempt", f.Call(t, http.MethodDelete, path+"1", f.Daemon, nil), http.StatusOK)
	worker := f.Worker(t, "session-replacement-implementer")
	binding.Session, binding.BindingID, binding.ReadinessRevision = worker.Token, uuid.NewString(), f.LaunchRevision(t, attempt)
	next := confirm(2, binding)
	if replay := confirm(2, binding); replay != next {
		t.Fatalf("the next confirmation replay changed from %s to %s", next, replay)
	}
	result := renamed
	result.Repository = reportRepository
	head := binding.Revision
	if reportRepository == renamed.Repository {
		foreign := result
		foreign.Repository = "acme/unobserved"
		request := f.ReportRequest(t, attempt, worker, report.Submission{Launch: 2, BindingID: binding.BindingID,
			Facts: report.Facts{Summary: "Unobserved repository", Commit: head, Body: "{}", PullRequest: &foreign}}, uuid.NewString())
		apitest.WantStatus(t, "refuse a repository name without a matching observation", f.Serve(request), http.StatusBadRequest)
	}
	request := f.ReportRequest(t, attempt, worker, report.Submission{Launch: 2, BindingID: binding.BindingID,
		Facts: report.Facts{Summary: "Second implementation", Commit: head, Body: "{}", PullRequest: &result}}, uuid.NewString())
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept a report on the saved former-name placement",
		f.Serve(request), http.StatusOK))
	if !receipt.ForLaunch(f.Issue.Key, attempt, 2, worker.Token) || receipt.Status != report.Accepted {
		t.Fatalf("receipt = %+v, want the report of the second launch", receipt)
	}
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if pull := workflow.DeliveryPull(workflow.Attempt(attempt)); pull == nil ||
		pull.Number != renamed.Number || pull.RepositoryID != renamed.RepositoryID || pull.PullID != renamed.PullID || pull.Head != head {
		t.Fatalf("delivery pull = %+v, want %+v at %s", pull, renamed, head)
	}

	check, tester := f.Take(t, "test", f.Team), f.Worker(t, "session-second-tester")
	testBinding := report.Binding{TeamRun: f.Team, Session: tester.Token, BindingID: uuid.NewString(),
		ReadinessRevision: f.LaunchRevision(t, check), Repository: renamed.Repository, PullRequest: renamed.Number, Revision: head}
	apitest.WantStatus(t, "confirm the second tester", f.Call(t, http.MethodPut, "/runs/"+check+"/launches/1"+apitest.DurableReportBind,
		f.Daemon, testBinding), http.StatusOK)
	failedCheck := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{
		Check: "a-proof", State: "no", Reason: "fail", Version: 2})
	checked := *apidelivery.NewHeadStatesForTest(apidelivery.HeadStatesFieldsForTest{
		Repo: renamed.Repository, Head: head, PullRequests: []int{renamed.Number}, States: []apidelivery.CheckStateAtForTest{failedCheck}})
	*apidelivery.HeadStatesChecksForTest(&checked) = append(*apidelivery.HeadStatesChecksForTest(&checked), *apidelivery.CheckStateAtCheckForTest(&failedCheck))
	if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0,
		*apidelivery.NewCheckStatesComputedForTest(apidelivery.CheckStatesComputedFieldsForTest{
			Artifact: &f.Issue.Document, PullScopeOwed: f.ScopeMarks(t), Heads: []apidelivery.HeadStatesForTest{checked},
		})); err != nil {
		t.Fatal(err)
	}
	failed := f.ReportFor(t, check, testBinding.BindingID, tester, report.Facts{Summary: "Return second implementation", FailedTasks: []string{"work"}, Body: "{}"})
	f.RequireStoredDecision(t, failed.ID, "fail")
	third := f.TaskWorkflowRig.TakeReturned(t, "work", "", receipt, []string{failed.ID})
	view := f.Workflow(t)
	if next := apitest.TaskAttemptIn(t, view, third); next.Previous != attempt || next.BoundPull == nil || *next.BoundPull != renamed {
		t.Fatalf("third implementation = %+v, want the renamed pull after %s", next, attempt)
	}
	binding.Session, binding.Revision, binding.BindingID, binding.ReadinessRevision = "", "", uuid.NewString(), f.LaunchRevision(t, third)
	response := apitest.WantStatus(t, "confirm the third implementation under the renamed repository",
		f.Call(t, http.MethodPut, "/runs/"+third+"/launches/1"+apitest.DurableReportBind, f.Daemon, binding), http.StatusOK)
	current := apitest.DecodeBody[report.Confirmation](t, response).Placement
	want.Repository = renamed.Repository
	if current == nil || *current != want {
		t.Fatalf("third implementation placement = %+v, want %+v", current, want)
	}
}

func TestDefaultCheckerLaunchUsesOpenPullIdentityAfterRename(t *testing.T) {
	testDefaultCheckerLaunchAfterRename(t, false)
}

func TestDefaultCheckerWaitsForRenamedPullAttribution(t *testing.T) {
	testDefaultCheckerLaunchAfterRename(t, true)
}

func testDefaultCheckerLaunchAfterRename(t *testing.T, attributionDue bool) {
	t.Helper()
	const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(original, number)
	rig := testserver.NewTaskWorkflowRig(t)
	observe := startSignedRepositoryPullIntake(t, rig)
	rig.Github.RejectRequests(t)
	ctx, pool := t.Context(), rig.Database.Pool
	apitest.SeedExec(t, rig.Database, "retain the opening name and immutable pull IDs", `update events set payload = jsonb_set(payload,
		'{opening_github_reference}', jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request',
		    'repository_id', $4::bigint, 'pull_id', $5::bigint)) where issue_key = $1 and type = 'issue.created'`,
		rig.Issue.Key, original, number, repositoryID, pullID)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	observe(original, number, repositoryID, pullID, at, "opened", body)
	checkSignedRepositoryPullHead(t, rig, original, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	apitest.WantStatus(t, "select the check-only plan for the original pull",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": 1,
			"tasks": []map[string]any{
				{"id": "checker", "role": "tester"},
				{"id": "acceptance", "role": "acceptance", "needs": []string{"checker"}, "repository": original, "pull_request": number, "merges": true},
			},
		}), http.StatusOK)
	team := uuid.NewString()
	attempt := rig.Take(t, "checker", team)
	otherHead := strings.Repeat("e", 40)
	otherAt := at.Add(time.Second)
	if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
		Repo: original, Number: number, HeadSHA: otherHead, HeadRef: "replacement-work", BaseRef: "main", State: "open",
		PullRepositoryID: repositoryID + 1, PullRequestID: pullID + 1, VerifiedHeadRepository: original,
		EventAt: &otherAt, CheckedAt: &otherAt, FromEvent: true,
		IssueKey: &rig.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	requireOpen := func(repo, head string, repositoryID, pullID int64) {
		t.Helper()
		got, err := workflowstore.ReadTaskPullHead(ctx, pool, repo, number)
		if err != nil || got.State != "open" || got.Head != head || got.RepositoryID != repositoryID || got.PullRequestID != pullID ||
			got.InRepository == nil || !*got.InRepository || !got.AttributionComplete || got.Issue != rig.Issue.Key {
			t.Fatalf("open observation at %s: %+v, %v", repo, got, err)
		}
	}
	requireOpen(original, otherHead, repositoryID+1, pullID+1)
	worker := rig.Worker(t, "session-open-renamed-checker")
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
		ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: original, PullRequest: number, Revision: apitest.TaskWorkflowHead}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	if attributionDue {
		observe(renamed, number, repositoryID, pullID, at.Add(2*time.Second), "edited", "This change addresses "+rig.Issue.Key+".")
		checkSignedRepositoryPullHead(t, rig, renamed, number, repositoryID, pullID, "open", "", false, true)
		apitest.WantStatus(t, "refuse the first confirmation while the renamed pull's attribution is due",
			rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusConflict)
		var launches int
		if err := pool.QueryRow(ctx, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
			rig.Issue.Key, attempt).Scan(&launches); err != nil || launches != 0 {
			t.Fatalf("launches while attribution is due = %d, want zero: %v", launches, err)
		}
	}
	observe(renamed, number, repositoryID, pullID, at.Add(3*time.Second), "edited", body)
	requireOpen(renamed, apitest.TaskWorkflowHead, repositoryID, pullID)
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if err := delivery.LockPullRequestHead(ctx, writer, renamed, number); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "refuse confirmation while the renamed head is locked",
		rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusConflict)
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	response := rig.Call(t, http.MethodPut, path, rig.Daemon, binding)
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the checker on the open renamed original", response, http.StatusOK))
	p := confirmation.Placement
	if p == nil || p.Repository != renamed || p.PullRequest != number || p.RepositoryID != repositoryID || p.PullID != pullID || p.Revision != apitest.TaskWorkflowHead {
		t.Fatalf("first checker placement = %+v, want the open %s#%d (%d/%d) at %s", p, renamed, number, repositoryID, pullID, apitest.TaskWorkflowHead)
	}
	var saved report.Placement
	if err := pool.QueryRow(ctx, `select placement from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
		rig.Issue.Key, attempt).Scan(&saved); err != nil || saved != *p {
		t.Fatalf("saved first checker placement = %+v, want %+v: %v", saved, p, err)
	}
	const renamedAgain = "acme/widgets-final"
	observe(renamedAgain, number, repositoryID, pullID, at.Add(4*time.Second), "edited", body)
	requireOpen(renamedAgain, apitest.TaskWorkflowHead, repositoryID, pullID)
	binding.Repository = p.Repository
	replayed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the same binding under the former name",
		rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusOK))
	if replayed.Placement == nil || *replayed.Placement != *p {
		t.Fatalf("replayed checker placement = %+v, want %+v", replayed.Placement, p)
	}
}

func TestDefaultCheckerRecoversRepositoryProofAfterReadingARenamedPull(t *testing.T) {
	const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
	const head, branch = apitest.TaskWorkflowHead, "legion/work"
	repositoryID, pullID := apitest.TestPullIDs(original, number)
	rig := testserver.NewTaskWorkflowRig(t)
	ctx, pool := t.Context(), rig.Database.Pool
	rig.ServeRepositoryRead(original)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), original)
	observe := startSignedRepositoryPullIntake(t, rig)
	apitest.SeedExec(t, rig.Database, "record the original opening pull", `update events set payload = jsonb_set(payload,
		'{opening_github_reference}', jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request',
			'repository_id', $4::bigint, 'pull_id', $5::bigint)) where issue_key = $1 and type = 'issue.created'`,
		rig.Issue.Key, original, number, repositoryID, pullID)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	observe(original, number, repositoryID, pullID, at, "opened", body)
	checkSignedRepositoryPullHead(t, rig, original, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
	rig.SetPlan(t, map[string]any{"id": "checker", "role": "tester"},
		map[string]any{"id": "acceptance", "role": "acceptance", "needs": []string{"checker"}, "repository": original, "pull_request": number, "merges": true})
	team := uuid.NewString()
	attempt := rig.Take(t, "checker", team)
	worker := rig.Worker(t, "session-restore-renamed-pull-proof")
	binding := report.Binding{TeamRun: team, Session: worker.Token, BindingID: uuid.NewString(),
		Repository: original, PullRequest: number, Revision: head}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	launch := func() report.Binding {
		binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
		return binding
	}

	updated := at.Add(time.Second)
	repository := map[string]any{"id": repositoryID, "full_name": renamed, "name": "widgets-renamed", "owner": map[string]string{"login": "acme"}}
	pull := map[string]any{
		"id": pullID, "number": number, "state": "open", "title": "Add widget support", "body": body,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", renamed, number), "updated_at": updated.Format(time.RFC3339),
		"user": map[string]any{"login": "example-author"},
		"head": map[string]any{"sha": head, "ref": branch, "repo": repository},
		"base": map[string]any{"sha": signedPullBase, "ref": "main", "repo": repository},
	}
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", original, number)
	rig.Github.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, pull)
	})
	rig.Github.Answer(http.MethodGet, pullPath+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, []any{})
	})
	deps := api.ServerDepsForTest(rig.Served)
	if err := deps.Attributor.RefreshPullRequestHead(ctx, pool, deps.GitHub, deps.Events, nil, original, number, time.Now()); err != nil {
		t.Fatal(err)
	}
	read := func() workflowstore.TaskPullHead {
		t.Helper()
		got, err := workflowstore.ReadTaskPullHead(ctx, pool, original, number)
		if err != nil || got.Repository != original || got.State != "open" || got.Head != head || got.RepositoryID != repositoryID ||
			got.PullRequestID != pullID || got.EventAt == nil || !got.EventAt.Equal(updated) || !got.AttributionComplete || got.Issue != rig.Issue.Key {
			t.Fatalf("the original row did not take the renamed pull's updated facts: %+v, %v", got, err)
		}
		return got
	}
	if current := read(); current.InRepository != nil {
		t.Fatalf("the ordinary read should leave repository proof unread at the new update: %+v", current)
	}
	apitest.WantStatus(t, "refuse the first checker confirmation while repository proof is unread",
		rig.Call(t, http.MethodPut, path, rig.Daemon, launch()), http.StatusConflict)
	if n := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, rig.Issue.Key, attempt); n != 0 {
		t.Fatalf("the refused confirmation stored %d launches", n)
	}

	runLegacyPullReconcile(t, rig)
	if current := read(); current.InRepository == nil || !*current.InRepository {
		t.Fatalf("the recovery sweep did not restore proof to the original row: %+v", current)
	}
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the checker after the sweep",
		rig.Call(t, http.MethodPut, path, rig.Daemon, launch()), http.StatusOK))
	want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: original, PullRequest: number,
		Revision: head, RepositoryID: repositoryID, PullID: pullID}
	if confirmed.Placement == nil || *confirmed.Placement != want {
		t.Fatalf("checker placement = %+v, want %+v", confirmed.Placement, want)
	}
	var saved report.Placement
	if err := pool.QueryRow(ctx, `select placement from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`,
		rig.Issue.Key, attempt).Scan(&saved); err != nil || saved != want {
		t.Fatalf("saved checker placement = %+v, want %+v: %v", saved, want, err)
	}
}

func TestCheckerLaunchConfirmsTheRenamedPlacementAtEachDaemonRequest(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		planned, next, sameHead, legacy bool
	}{
		{name: "default opening"},
		{name: "pull named by the plan", planned: true},
		{name: "next launch after replacement", next: true},
		{name: "next launch after same-head replacement", next: true, sameHead: true},
		{name: "next launch from an older planned placement", planned: true, next: true, sameHead: true, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
			const head = apitest.TaskWorkflowHead
			repositoryID, pullID := apitest.TestPullIDs(original, number)
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(original)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), original)
			observe := startSignedRepositoryPullIntake(t, rig)
			check := map[string]any{"id": "checker", "role": "tester"}
			if tc.planned {
				check["repository"], check["pull_request"] = original, number
			} else {
				apitest.SeedExec(t, rig.Database, "record the original opening pull", `update events set payload = jsonb_set(payload,
					'{opening_github_reference}', jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request',
						'repository_id', $4::bigint, 'pull_id', $5::bigint)) where issue_key = $1 and type = 'issue.created'`,
					rig.Issue.Key, original, number, repositoryID, pullID)
			}
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + rig.Issue.Key
			observe(original, number, repositoryID, pullID, at, "opened", body)
			rig.SetPlan(t, check)
			team := uuid.NewString()
			attempt := rig.Take(t, "checker", team)
			makeBinding := func() report.Binding {
				return report.Binding{TeamRun: team, BindingID: uuid.NewString(),
					Repository: original, PullRequest: number, Revision: head}
			}
			path := "/runs/" + attempt + "/launches/"
			binding := makeBinding()
			ask := func(launch int, binding report.Binding, step string, status int) report.Confirmation {
				t.Helper()
				binding.ReadinessRevision = rig.LaunchRevision(t, attempt)
				answer := apitest.WantStatus(t, step, rig.Call(t, http.MethodPut,
					fmt.Sprintf("%s%d%s", path, launch, apitest.DurableReportBind), rig.Daemon, binding), status)
				if status != http.StatusOK {
					return report.Confirmation{}
				}
				return apitest.DecodeBody[report.Confirmation](t, answer)
			}
			want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: original,
				PullRequest: number, Revision: head, RepositoryID: repositoryID, PullID: pullID}
			requirePlacement := func(step string, got report.Confirmation) {
				t.Helper()
				if got.Placement == nil || *got.Placement != want {
					t.Fatalf("%s placement = %+v, want %+v", step, got.Placement, want)
				}
			}
			if tc.next {
				binding.Session = rig.Worker(t, "session-original-checker").Token
				requirePlacement("original placement", ask(1, binding, "confirm under the original name before rename", http.StatusOK))
				if tc.legacy {
					apitest.SeedExec(t, rig.Database, "restore the saved placement from before plan-bound confirmations recorded IDs", `
						update workflow_run_launches set placement = placement - 'repository_id' - 'pull_id'
						where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt)
					want.RepositoryID, want.PullID = 0, 0
					requirePlacement("older same-name replay", ask(1, binding, "replay the saved placement before its repository changes names", http.StatusOK))
					want.RepositoryID, want.PullID = repositoryID, pullID
				}
			}
			observe(renamed, number, repositoryID, pullID, at.Add(time.Second), "edited", body)
			replacementHead := strings.Repeat("e", 40)
			if tc.sameHead || !tc.next {
				replacementHead = head
			}
			observe(original, number, repositoryID+1, pullID+1, at.Add(2*time.Second), "opened", body,
				func(fields map[string]any) { fields["sha"] = replacementHead })
			launch := 1
			if tc.next {
				if tc.legacy {
					ask(1, binding, "refuse the unanchored placement after the name is replaced", http.StatusConflict)
				} else {
					requirePlacement("running process replay", ask(1, binding, "replay the active original confirmation after rename", http.StatusOK))
				}
				apitest.WantStatus(t, "retire the first worker", rig.Call(t, http.MethodDelete, path+"1", rig.Daemon, nil), http.StatusOK)
				launch = 2
				binding = makeBinding()
			}
			wrong := binding
			wrong.Repository = "acme/unrelated"
			ask(launch, wrong, "refuse an unrelated name", http.StatusConflict)
			if tc.planned {
				binding.Revision = ""
			}
			want.Repository = renamed
			first := ask(launch, binding, "confirm using the name in the plan", http.StatusOK)
			requirePlacement("initial confirmation", first)
			binding.Repository, binding.Revision = first.Placement.Repository, first.Placement.Revision
			requirePlacement("pre-start confirmation", ask(launch, binding, "reconfirm using the returned name", http.StatusOK))
			binding.Session = rig.Worker(t, "session-restored-checker").Token
			requirePlacement("worker attachment", ask(launch, binding, "attach the worker using its confirmed name", http.StatusOK))
			var saved report.Placement
			if err := rig.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = $3`, rig.Issue.Key, attempt, launch).Scan(&saved); err != nil || saved != want {
				t.Fatalf("saved placement = %+v, want %+v: %v", saved, want, err)
			}
			binding.Repository = saved.Repository
			requirePlacement("restarted daemon replay", ask(launch, binding, "replay using the saved name after restart", http.StatusOK))
		})
	}
}

func TestRenamedCheckerConfirmationTracksHeadRepositoryProof(t *testing.T) {
	for _, tc := range []struct {
		name       string
		changeHead func(map[string]any)
		deleted    bool
	}{
		{name: "head_repository_deleted", changeHead: func(head map[string]any) { head["repo"] = nil }, deleted: true},
		{name: "head_repository_omitted", changeHead: func(head map[string]any) { delete(head, "repo") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const original, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
			repositoryID, pullID := apitest.TestPullIDs(original, number)
			rig := testserver.NewTaskWorkflowRig(t)
			observe := startSignedRepositoryPullIntake(t, rig)
			rig.ServeRepositoryRead(renamed)
			rig.Github.Answer(http.MethodGet, "/repos/"+renamed, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"id": repositoryID, "full_name": renamed, "default_branch": "main"})
			})
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), renamed)
			rig.Github.RejectRequests(t)
			ctx, pool := t.Context(), rig.Database.Pool
			apitest.SeedExec(t, rig.Database, "record the opening pull under the current name", `update events set payload = jsonb_set(payload,
				'{opening_github_reference}', jsonb_build_object('repository', $2::text, 'number', $3::int, 'kind', 'pull_request',
					'repository_id', $4::bigint, 'pull_id', $5::bigint)) where issue_key = $1 and type = 'issue.created'`,
				rig.Issue.Key, renamed, number, repositoryID, pullID)
			at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
			body := "Dispatch: " + rig.Issue.Key
			observe(original, number, repositoryID, pullID, at, "opened", body)
			observe(renamed, number, repositoryID, pullID, at.Add(time.Second), "edited", body)
			checkSignedRepositoryPullHead(t, rig, renamed, number, repositoryID, pullID, "open", rig.Issue.Key, true, false)
			rig.SetPlan(t,
				map[string]any{"id": "checker", "role": "tester"},
				map[string]any{"id": "second-checker", "role": "tester"},
				map[string]any{"id": "acceptance", "role": "acceptance", "needs": []string{"checker", "second-checker"}, "merges": true,
					"repository": renamed, "pull_request": number})
			team := uuid.NewString()
			first, second := rig.Take(t, "checker", team), rig.Take(t, "second-checker", team)
			makeBinding := func(attempt, session string) report.Binding {
				return report.Binding{TeamRun: team, Session: rig.Worker(t, session).Token, BindingID: uuid.NewString(),
					ReadinessRevision: rig.LaunchRevision(t, attempt), Repository: renamed, PullRequest: number, Revision: apitest.TaskWorkflowHead}
			}
			saved := makeBinding(first, "session-confirmed-renamed-checker")
			pathOf := func(attempt string) string { return "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind }
			want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: renamed, PullRequest: number,
				Revision: apitest.TaskWorkflowHead, RepositoryID: repositoryID, PullID: pullID}
			confirm := func(step, attempt string, binding report.Binding) {
				t.Helper()
				response := apitest.WantStatus(t, step, rig.Call(t, http.MethodPut, pathOf(attempt), rig.Daemon, binding), http.StatusOK)
				got := apitest.DecodeBody[report.Confirmation](t, response)
				if got.Placement == nil || *got.Placement != want {
					t.Fatalf("%s: placement = %+v, want %+v", step, got.Placement, want)
				}
			}
			confirm("confirm the first checker on the renamed pull", first, saved)
			observe(renamed, number, repositoryID, pullID, at.Add(2*time.Second), "edited", body, tc.changeHead)
			current, err := workflowstore.ReadTaskPullHead(ctx, pool, renamed, number)
			if err != nil || current.RepositoryID != repositoryID || current.PullRequestID != pullID ||
				current.Head != want.Revision || current.State != "open" || current.EventAt == nil || !current.EventAt.Equal(at.Add(2*time.Second)) ||
				tc.deleted && (current.InRepository == nil || *current.InRepository) || !tc.deleted && current.InRepository != nil {
				t.Fatalf("current proof at %s after %s = %+v, want the same open pull and head with its updated proof: %v", renamed, tc.name, current, err)
			}
			fresh := makeBinding(second, "session-new-renamed-checker")
			apitest.WantStatus(t, "refuse a first confirmation without current own-repository proof",
				rig.Call(t, http.MethodPut, pathOf(second), rig.Daemon, fresh), http.StatusConflict)
			apitest.WantStatus(t, "refuse an exact replay without current own-repository proof",
				rig.Call(t, http.MethodPut, pathOf(first), rig.Daemon, saved), http.StatusConflict)
			var launches int
			if err := pool.QueryRow(ctx, `select count(*) from workflow_run_launches where issue_key = $1`, rig.Issue.Key).
				Scan(&launches); err != nil || launches != 1 {
				t.Fatalf("stored launches = %d, want only the confirmed checker: %v", launches, err)
			}
			var storedBinding, storedSession string
			var storedPlacement report.Placement
			if err := pool.QueryRow(ctx, `select binding_id::text, session, placement from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, first).
				Scan(&storedBinding, &storedSession, &storedPlacement); err != nil ||
				storedBinding != saved.BindingID || storedSession != saved.Session || storedPlacement != want {
				t.Fatalf("stored binding, session, placement = %q, %q, %+v, want %q, %q, %+v: %v",
					storedBinding, storedSession, storedPlacement, saved.BindingID, saved.Session, want, err)
			}
			observe(renamed, number, repositoryID, pullID, at.Add(3*time.Second), "edited", body)
			confirm("replay the saved binding once current proof returns", first, saved)
			confirm("confirm the new checker once current proof returns", second, fresh)
		})
	}
}
