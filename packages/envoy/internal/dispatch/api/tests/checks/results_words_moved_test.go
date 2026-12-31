//go:build testhooks

package checks_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/checks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const wordsMovedBranch = ` branches="` + partRef + `"`

func TestAResultCountsAfterOnlyItsChecksBranchesChange(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, before, after string
		missing, deferred   bool
	}{
		{name: "add", after: wordsMovedBranch},
		{name: "change", before: ` branches="` + partRef + ` ` + wholeIssueRef + `"`, after: wordsMovedBranch},
		{name: "remove", before: wordsMovedBranch},
		{name: "missing recorded text", after: wordsMovedBranch, missing: true},
		{name: "texts recorded by later indexing", after: wordsMovedBranch, deferred: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const id = "words"
			block := func(branches string) string {
				return apitest.CheckStatesBlock(id, `surface="cli" run="go test ./..."`+branches, "The server builds.")
			}
			seed := row.before
			if row.missing {
				seed = wordsMovedBranch
			}
			rig := testserver.NewCheckStatesRig(t, block(seed))
			if row.missing {
				rig.Upload(t, rig.Issue, block(row.before))
			}
			route := newRouteServer(t, rig)
			writeBranchCheckHead(t, apitest.HeadRuleRig{Database: rig.Database, Issue: rig.Issue}, 1, partRef, ciJobCommit, nil)
			pass := testserver.RecordStored(t, rig.Handler, rig.Issue, id, ciJobCommit)
			assertWordsMoved(t, "before edit", apitest.CheckOf(t, apitest.ReadResults(t, route, rig.Issue), id), pass, false)
			rig.Upload(t, rig.Issue, block(row.after))
			if row.missing {
				deleted, err := rig.Database.Pool.Exec(t.Context(), `delete from document_block_texts
					where artifact_id = $1 and block_id = $2 and version = $3`, rig.Verification, id, pass.CheckVersion)
				if err != nil || deleted.RowsAffected() != 1 {
					t.Fatalf("delete the recorded block: %d rows (%v)", deleted.RowsAffected(), err)
				}
			}
			check := apitest.CheckOf(t, apitest.ReadResults(t, route, rig.Issue), id)
			if check.SHA256 == pass.CheckSHA256 || check.Version <= pass.CheckVersion {
				t.Fatalf("edit did not move both index stamps: version %d -> %d, digest %s -> %s",
					pass.CheckVersion, check.Version, pass.CheckSHA256, check.SHA256)
			}
			if row.deferred {
				deleted, err := rig.Database.Pool.Exec(t.Context(), `delete from document_indexed_versions
					where artifact_id = $1 and version in ($2, $3)`, rig.Verification, pass.CheckVersion, check.Version)
				if err != nil || deleted.RowsAffected() != 2 {
					t.Fatalf("delete the indexed-version markers: %d rows (%v)", deleted.RowsAffected(), err)
				}
				check = apitest.CheckOf(t, apitest.ReadResults(t, route, rig.Issue), id)
			}
			assertWordsMoved(t, "v1 results", check, pass, row.missing)
			v2 := "/api/v2/issues/" + rig.Issue + "/checks"
			for _, path := range []string{v2, v2 + "?at=" + ciJobCommit} {
				response := apitest.DispatchRequest(t, route, http.MethodGet, path, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: %d: %s", path, response.Code, response.Body.String())
				}
				read := apitest.DecodeBody[checks.IssueChecksV2ForTest](t, response)
				if len(read.Items) != 1 || read.Items[0].BlockID != id {
					t.Fatalf("GET %s: want only %s, got %+v", path, id, read.Items)
				}
				assertWordsMoved(t, path, read.Items[0].CheckBlock, pass, row.missing)
			}
			testserver.SettleOwed(t, rig)
			want := stateAt{state: "yes"}
			if pass.Role != "" {
				want.roles = []string{pass.Role}
			}
			if row.missing {
				want = routeNoResult
			}
			wantPublished(t, "after edit", rig, id, apitest.CiJobRepository, ciJobCommit, want)
		})
	}
}

func TestAnyOtherChangeOfACheckMovesItsWords(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	owner := "/api/v1/issues/" + rig.Issue
	apitest.UploadDocument(t, rig.Handler, owner, "spec.md", apitest.TwoRequirements)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	const body = "Read the [report](https://example.com/before)."
	var before, after strings.Builder
	var ciRows []string
	var ids []string
	for _, row := range []struct{ name, oldAttr, newAttr, newBody string }{
		{name: "text", newBody: "Read the [report](https://example.com/after)."},
		{name: "serves", oldAttr: ` serves="dispatch://` + rig.Issue + `/spec#b-r1"`, newAttr: ` serves="dispatch://` + rig.Issue + `/spec#b-r2"`},
		{name: "surface", oldAttr: ` surface="cli"`, newAttr: ` surface="api"`},
		{name: "run", oldAttr: ` run="go test ./..."`, newAttr: ` run="go test ./api"`},
		{name: "when", oldAttr: ` when="before_merge"`, newAttr: ` when="default_branch"`},
		{name: "negative_control", oldAttr: ` negative_control="Break the route."`, newAttr: ` negative_control="Break the reader."`},
		{name: "ci_check"},
		{name: "subject", oldAttr: ` subject="code"`, newAttr: ` subject="graph"`},
		{name: "program", oldAttr: ` program="dispatch"`, newAttr: ` program="envoy"`},
		{name: "ci_repo", newAttr: ` ci_repo="` + apitest.CiJobRepository + `"`},
	} {
		for _, together := range []bool{false, true} {
			id := strings.ReplaceAll(row.name, "_", "-")
			branches := wordsMovedBranch
			if together {
				id += "-with-branches"
				branches = ` branches="` + partRef + ` ` + wholeIssueRef + `"`
			}
			oldAttr, newAttr := row.oldAttr, row.newAttr
			words := row.newBody
			if words == "" {
				words = body
			}
			if row.name == "ci_check" {
				oldAttr = ` negative_control="Break the job."`
				newAttr = oldAttr
				ciRows = append(ciRows, id)
			}
			ids = append(ids, id)
			before.WriteString(apitest.CheckStatesBlock(id, strings.TrimSpace(oldAttr+wordsMovedBranch), body) + "\n")
			after.WriteString(apitest.CheckStatesBlock(id, strings.TrimSpace(newAttr+branches), words) + "\n")
		}
	}
	write := func(markdown string) apitest.UploadedArtifact {
		return apitest.UploadDocument(t, rig.Handler, owner, "verification.md", markdown)
	}
	write(before.String())
	passes := make(map[string]displaymodel.CheckResult, len(ids))
	for _, id := range ids {
		passes[id] = testserver.RecordStored(t, rig.Handler, rig.Issue, id, ciJobCommit)
	}
	prior := apitest.ReadResults(t, rig.Handler, rig.Issue)
	for _, id := range ids {
		assertWordsMoved(t, "before edit", apitest.CheckOf(t, prior, id), passes[id], false)
	}
	version := write(after.String())
	addRecordedFixtureCIChecks(t, rig, version.Artifact.ID, version.Version.Number, ciRows)
	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			check := apitest.CheckOf(t, read, id)
			pass := passes[id]
			if check.Version <= pass.CheckVersion || check.SHA256 == pass.CheckSHA256 {
				t.Errorf("edit did not move both index stamps: version %d -> %d, digest %s -> %s",
					pass.CheckVersion, check.Version, pass.CheckSHA256, check.SHA256)
			}
			assertWordsMoved(t, "v1 results", check, pass, true)
		})
	}
}

func TestEachResultOfACheckIsJudgedAgainstItsOwnVersion(t *testing.T) {
	t.Parallel()
	const id = "words"
	block := func(run, branches string) string {
		return apitest.CheckStatesBlock(id, `surface="cli" run="`+run+`"`+branches, "The server builds.")
	}
	rig := testserver.NewCheckStatesRig(t, block("go test ./...", ""))
	route := newRouteServer(t, rig)
	writeBranchCheckHead(t, apitest.HeadRuleRig{Database: rig.Database, Issue: rig.Issue}, 1, partRef, ciJobCommit, nil)
	older := testserver.RecordStored(t, rig.Handler, rig.Issue, id, ciJobCommit)
	rig.Upload(t, rig.Issue, block("go test ./api", ""))
	newer := testserver.RecordStored(t, rig.Handler, rig.Issue, id, ciJobCommit)
	rig.Upload(t, rig.Issue, block("go test ./api", wordsMovedBranch))

	read := apitest.ReadResults(t, route, rig.Issue)
	check := apitest.CheckOf(t, read, id)
	if older.CheckVersion >= newer.CheckVersion || newer.CheckVersion >= check.Version ||
		check.SHA256 == older.CheckSHA256 || check.SHA256 == newer.CheckSHA256 {
		t.Fatalf("expected three versions and both result digests to differ from the current digest: versions %d, %d, %d",
			older.CheckVersion, newer.CheckVersion, check.Version)
	}
	assertWordsMoved(t, "v1 results", check, newer, false)
	moved := apitest.ResultRead(t, read, id, older.ID).CheckWordsMoved
	if moved == nil {
		t.Fatal("the older result did not answer check_words_moved")
	}
	if !*moved {
		t.Errorf("check_words_moved = false for result %s at version %d; want true", older.ID, older.CheckVersion)
	}
}

func TestARecordedCheckTextReadErrorDoesNotPublishAState(t *testing.T) {
	t.Parallel()
	const id = "words"
	block := func(branches string) string {
		return apitest.CheckStatesBlock(id, `surface="cli" run="go test ./..."`+branches, "The server builds.")
	}
	rig := testserver.NewCheckStatesRig(t, block(""))
	route := newRouteServer(t, rig)
	writeBranchCheckHead(t, apitest.HeadRuleRig{Database: rig.Database, Issue: rig.Issue}, 1, partRef, ciJobCommit, nil)
	pass := testserver.RecordStored(t, rig.Handler, rig.Issue, id, ciJobCommit)
	testserver.SettleOwed(t, rig)
	want := stateAt{state: "yes", roles: []string{pass.Role}}
	wantPublished(t, "before edit", rig, id, apitest.CiJobRepository, ciJobCommit, want)
	rig.Upload(t, rig.Issue, block(wordsMovedBranch))
	after := apitest.LastEventID(t, rig.Database)
	ctx := poolguard.WithTransactionTracking(t.Context())
	marks, _, err := delivery.DueMarksOfForTest(ctx, rig.Database.Pool, rig.Issue)
	if err != nil || len(marks) == 0 {
		t.Fatalf("the edit left no due mark: %v (%v)", marks, err)
	}

	rig.Exec(t, `alter view document_block_history rename to unavailable_block_history`)
	response := apitest.DispatchRequest(t, route, http.MethodGet, "/api/v1/issues/"+rig.Issue+"/results", nil, "alice")
	if response.Code != http.StatusInternalServerError {
		t.Errorf("results status = %d, want %d: %s", response.Code, http.StatusInternalServerError, response.Body)
	}
	ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(rig.Settler, ctx, rig.Issue)
	if !ran || !failed || owed {
		t.Errorf("settle = (%t, %t, %t), want it to fail and retry", ran, failed, owed)
	}
	rig.Exec(t, `alter view unavailable_block_history rename to document_block_history`)
	left, _, err := delivery.DueMarksOfForTest(ctx, rig.Database.Pool, rig.Issue)
	if err != nil || !slices.Equal(left, marks) {
		t.Errorf("failed settle left marks %v (%v), want %v", left, err, marks)
	}
	if events := apitest.CheckStateEventsAfter(t, rig.Database, after); len(events) != 0 {
		t.Errorf("failed read published check states: %v", events)
	}
	wantPublished(t, "after failed read", rig, id, apitest.CiJobRepository, ciJobCommit, want)
	testserver.SettleOwed(t, rig)
	wantPublished(t, "after retry", rig, id, apitest.CiJobRepository, ciJobCommit, want)
}

func addRecordedFixtureCIChecks(t *testing.T, rig apitest.HeadRuleRig, artifact string, version int, ids []string) {
	t.Helper()
	var markdown string
	ctx := t.Context()
	if err := rig.Database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 and number = $2`, artifact, version).Scan(&markdown); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		read, err := refs.BlockTextAt(ctx, rig.Database.Pool, artifact, id, version)
		if err != nil || read.Text == nil || strings.Count(markdown, *read.Text) != 1 {
			t.Fatalf("expected one indexed block %s in the current version: %+v (%v)", id, read, err)
		}
		open, rest, ok := strings.Cut(*read.Text, "}\n")
		if !ok {
			t.Fatalf("check %s has no opening line: %q", id, *read.Text)
		}
		block := open + ` ci_check="test job"}` + "\n" + rest
		markdown = strings.Replace(markdown, *read.Text, block, 1)
		_, err = rig.Database.Pool.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text)
			values ($1, $2, $3, $4) on conflict (artifact_id, block_id, version) do update set text = excluded.text`, artifact, id, version, block)
		if err != nil {
			t.Fatal(err)
		}
		updated, err := rig.Database.Pool.Exec(ctx, `update document_blocks set changed_version = $3, text_sha256 = $4
			where artifact_id = $1 and block_id = $2`, artifact, id, version, refs.BlockTextSum(block))
		if err != nil || updated.RowsAffected() != 1 {
			t.Fatalf("index the edit to %s: %d rows (%v)", id, updated.RowsAffected(), err)
		}
	}
	stamp := pmdoc.RendererVersion
	apitest.StoreVersionAs(t, rig.Database, artifact, version, markdown, &stamp)
}

func assertWordsMoved(t *testing.T, surface string, check displaymodel.CheckBlock, pass displaymodel.CheckResult, moved bool) {
	t.Helper()
	var read *displaymodel.CheckResult
	for i := range check.Results {
		if check.Results[i].ID == pass.ID {
			read = &check.Results[i]
			break
		}
	}
	if read == nil || read.CheckVersion != pass.CheckVersion || read.CheckSHA256 != pass.CheckSHA256 {
		t.Fatalf("%s: check %s did not return the pre-edit result %s intact", surface, check.BlockID, pass.ID)
	}
	if read.CheckWordsMoved == nil {
		t.Errorf("%s: check %s has no check_words_moved for result %s", surface, check.BlockID, pass.ID)
	} else if *read.CheckWordsMoved != moved {
		t.Errorf("%s: check %s check_words_moved = %t, want %t", surface, check.BlockID, *read.CheckWordsMoved, moved)
	}
	standing := check.PassStands
	resultIDs := standing.Results
	for _, subject := range standing.Subjects {
		if subject.Basis.Commit == ciJobCommit {
			resultIDs = subject.Results
		}
	}
	if moved {
		if standing.Answer == model.PassStandsYes || slices.Contains(resultIDs, pass.ID) {
			t.Errorf("%s: check %s pass_stands = %+v, want result %s not standing", surface, check.BlockID, standing, pass.ID)
		}
	} else if standing.Answer != model.PassStandsYes || !slices.Equal(resultIDs, []string{pass.ID}) {
		t.Errorf("%s: check %s pass_stands = %+v, want yes from %s alone", surface, check.BlockID, standing, pass.ID)
	}
}
