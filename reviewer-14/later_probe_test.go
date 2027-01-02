//go:build testhooks

package github_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A file of a private repository is stored and the name has no visibility row: what main leaves when an
// event comes during the first read of a name and the recheck after it fails.
func TestZFileWithoutAVisibilityRow(t *testing.T) {
	for _, row := range []struct {
		name      string
		noVisible bool
	}{{"control: with its visibility row", false}, {"without a visibility row", true}} {
		t.Run(row.name, func(t *testing.T) {
			rig := newSnippetAuthorityRig(t, "PRIVATE")
			rig.Connect(t, "alice", 10)
			answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "private.go"))
			requireLines(t, answer, apitest.SnippetCommit, 10, 12)
			endSnippetAuthority(t, rig, dispatchgithub.AuthorityChange{RepositoryIDs: []int64{3130}}, false)
			if row.noVisible {
				apitest.SeedExec(t, rig.database, "no visibility row", `delete from github_repository_visibility`)
				apitest.SeedExec(t, rig.database, "no id", `update github_repository_generations set repository_id = null`)
			}
			rig.github.passNameOn()
			if _, body := testserver.SnippetAnswer(t, rig.response(t, 1, "carol", apitest.SnippetCommit, "public.go")); !strings.Contains(body, `"later 10"`) {
				t.Fatalf("carol gets %s, want the lines of the repository that has the name now", body)
			}
			if _, body := testserver.SnippetAnswer(t, rig.response(t, 1, "carol", apitest.SnippetCommit, "private.go")); strings.Contains(body, `"line `) {
				t.Errorf("carol, without a GitHub account, gets a line of the old private repository: %s", body)
			}
		})
	}
}

// The recheck of a linked reader learns "private" while another read stores "public".
func TestZLinkedRecheck(t *testing.T) {
	for _, row := range []struct {
		name string
		omit bool
	}{{"control: with the id", false}, {"without the id", true}} {
		t.Run(row.name, func(t *testing.T) {
			rig := newSnippetAuthorityRig(t, "PRIVATE")
			rig.Connect(t, "alice", 10)
			rig.Connect(t, "bob", 11)
			answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "private.go"))
			requireLines(t, answer, apitest.SnippetCommit, 10, 12)
			if row.omit {
				rig.github.omitRepositoryID()
			}
			answered, deliver := rig.github.Hold("ghu_bob")
			defer deliver()
			asking := rig.begin(t, 0, "bob", apitest.SnippetCommit, "private.go")
			testwait.Receive(t, "GitHub's private answer to bob's recheck", answered)
			rig.github.mu.Lock()
			rig.github.repositoryID, rig.github.visibility = 3130, "PUBLIC"
			rig.github.mu.Unlock()
			apitest.SeedExec(t, rig.database, "expired visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
			answer, _ = testserver.SnippetAnswer(t, rig.response(t, 1, "carol", apitest.SnippetCommit, "public.go"))
			requireLines(t, answer, apitest.SnippetCommit, 10, 12)
			rig.github.turn("PRIVATE")
			deliver()
			_, body := testserver.SnippetAnswer(t, testwait.Receive(t, "bob's answer", asking))
			t.Logf("bob: %.120s", body)
			if _, body := testserver.SnippetAnswer(t, rig.response(t, 1, "carol", apitest.SnippetCommit, "private.go")); strings.Contains(body, `"line `) {
				t.Errorf("carol, without a GitHub account, gets the lines after bob's recheck learned private: %.160s", body)
			}
		})
	}
}
