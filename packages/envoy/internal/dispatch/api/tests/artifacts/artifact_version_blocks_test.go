//go:build testhooks

package artifacts_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A version read with include=blocks carries the blocks of that version's own text, not the live
// document's: each typed block under the id its opening line writes, with its attributes and the
// byte range of its rendering in the markdown the same answer carries. Two versions of a plan
// task therefore compare by the id of its block, the comparison a plan's later version rests on.
func TestAVersionReadCarriesThatVersionsBlocks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)

	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", ":::plan_task{#a steps=\"implementer reviewer\"}\nDo the change.\n:::\n")
	apitest.EditToVersionFrom(t, handler, plan.ID, 2, apitest.UploadBase(t, handler, plan.ID), map[string]any{
		"op": "replace", "find": "Do the change.", "with": ":::plan_task{#a steps=\"planner implementer\"}\nDo it again.\n:::",
	})
	v1 := apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+plan.ID+"/versions/1?include=blocks")
	v2 := apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+plan.ID+"/versions/2?include=blocks")
	assertPlanTask(t, v1, "a", "implementer reviewer", "Do the change.")
	assertPlanTask(t, v2, "a", "planner implementer", "Do it again.")
	bySlug := apitest.ReadVersionBlocks(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts/plan-md/versions/1?blocks=true")
	assertPlanTask(t, bySlug, "a", "implementer reviewer", "Do the change.")
	for _, answer := range []apitest.VersionBlocksAnswer{v1, v2} {
		if len(*answer.Blocks) != 1 {
			t.Fatalf("version %d lists %+v, want its one plan task alone", answer.Number, *answer.Blocks)
		}
	}

	unnamed := testserver.CreateIssueDocument(t, handler, issue.Key, "unnamed.md", ":::plan_task{steps=\"implementer\"}\nX\n:::\n")
	first := apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+unnamed.ID+"/versions/1?include=blocks")
	minted := apitest.OnlyBlock(t, first, "plan_task").ID
	if minted == "" {
		t.Fatalf("version 1 of a plan task written with no id lists it with none: %+v", first)
	}
	if again := apitest.OnlyBlock(t, apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+unnamed.ID+"/versions/1?include=blocks"), "plan_task").ID; again != minted {
		t.Fatalf("version 1 read twice names its plan task %q, then %q", minted, again)
	}
	apitest.EditToVersionFrom(t, handler, unnamed.ID, 2, apitest.UploadBase(t, handler, unnamed.ID), map[string]any{
		"op": "retype", "block": minted, "type": "plan_task", "attributes": map[string]any{"steps": "implementer reviewer"},
	})
	second := apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+unnamed.ID+"/versions/2?include=blocks")
	if got := apitest.OnlyBlock(t, second, "plan_task").ID; got != minted {
		t.Fatalf("a task block changed its id between versions: %q in version 1, %q in version 2\nversion 2's markdown: %q", minted, got, second.Markdown)
	}
	assertPlanTask(t, first, minted, "implementer", "X")
	assertPlanTask(t, second, minted, "implementer reviewer", "X")

	for _, query := range []string{"", "?blocks=false", "?blocks=1", "?blocks="} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1"+query, nil, "alice")
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"blocks"`) {
			t.Fatalf("GET version 1%s: status=%d body=%s, want the version with no blocks key", query, response.Code, response.Body.String())
		}
	}
	live := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"?include=text,blocks", nil, "alice"))
	assertPlanTask(t, live, "a", "planner implementer", "Do it again.")
}

// The blocks of a version index the markdown its answer carries. A version an earlier renderer
// stored can render otherwise today; its answer then carries the rendering the blocks were read
// from, and the digest and size of that text, so a reader slicing the markdown at a block's range
// reads that block.
func TestAVersionsBlocksIndexTheMarkdownItsAnswerCarries(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", "Intro.\n\n:::plan_task{#a steps=\"implementer\"}\nBody.\n:::\n")
	stored := "Intro.\n\n\n\n:::plan_task{#a steps=\"implementer\"}\nBody.\n:::\n"
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, plan.ID, stored); err != nil {
		t.Fatalf("store version 1's older rendering: %v", err)
	}
	plain := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"/versions/1", nil, "alice"))
	if plain.Markdown != stored {
		t.Fatalf("version 1 without blocks = %q, want the stored %q", plain.Markdown, stored)
	}
	answer := apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+plan.ID+"/versions/1?include=blocks")
	if answer.Markdown == stored {
		t.Fatalf("version 1 with blocks answers the stored %q, which no block indexes", stored)
	}
	assertPlanTask(t, answer, "a", "implementer", "Body.")
	digest := sha256.Sum256([]byte(answer.Markdown))
	if answer.SHA256 == nil || *answer.SHA256 != hex.EncodeToString(digest[:]) || answer.Size == nil || *answer.Size != len(answer.Markdown) {
		t.Fatalf("version 1 with blocks: sha256=%v size=%v, want those of the markdown it carries (%q)", answer.SHA256, answer.Size, answer.Markdown)
	}
}

func blockAttributes(block model.ArtifactBlock) map[string]string {
	attributes := make(map[string]string, len(block.Attributes))
	for _, attribute := range block.Attributes {
		attributes[attribute.Name] = attribute.Value
	}
	return attributes
}

func assertPlanTask(t *testing.T, answer apitest.VersionBlocksAnswer, id, steps, body string) {
	t.Helper()
	for _, block := range *answer.Blocks {
		if block.ID != id {
			continue
		}
		if block.Type != "plan_task" {
			t.Fatalf("block %s is a %s, want a plan_task", id, block.Type)
		}
		if blockAttributes(block)["steps"] != steps {
			t.Fatalf("block %s carries attributes %+v, want steps %q", id, block.Attributes, steps)
		}
		if block.From < 0 || block.To > len(answer.Markdown) || block.To < block.From {
			t.Fatalf("block %+v does not index the markdown it came with (%q)", block, answer.Markdown)
		}
		rendering := answer.Markdown[block.From:block.To]
		opening, rest, cut := strings.Cut(rendering, "\n")
		closing := strings.LastIndex(rest, "\n")
		if !cut || !strings.HasPrefix(opening, ":::plan_task{") || closing < 0 || rest[closing+1:] != ":::" {
			t.Fatalf("block %s spans %q, want its opening line, its body and its closing fence", id, rendering)
		}
		if got := rest[:closing]; got != body {
			t.Fatalf("block %s's body = %q, want %q", id, got, body)
		}
		return
	}
	t.Fatalf("no block %s among %+v (markdown %q)", id, *answer.Blocks, answer.Markdown)
}

// GET /api/v2/artifacts/{id}/versions/{number} carries the blocks of that version's own text with
// include=blocks, the form the parent's R1.9 gives an object's other forms, as GET /api/v1's
// ?blocks=true carries them (dispatch://INFRA-4071/spec R10: a behaviour of a route holds on
// /api/v2 too). A read that names no include carries no blocks key, and /api/v2 refuses the
// /api/v1 spelling, blocks=true, as a query key it does not declare.
func TestAV2VersionReadCarriesThatVersionsBlocksWithIncludeBlocks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", ":::plan_task{#a steps=\"implementer reviewer\"}\nDo the change.\n:::\n")
	apitest.EditToVersionFrom(t, handler, plan.ID, 2, apitest.UploadBase(t, handler, plan.ID), map[string]any{
		"op": "replace", "find": "Do the change.", "with": ":::plan_task{#a steps=\"planner implementer\"}\nDo it again.\n:::",
	})
	v1 := apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+plan.ID+"/versions/1?include=blocks")
	v2 := apitest.ReadVersionBlocks(t, handler, "/api/v2/artifacts/"+plan.ID+"/versions/2?include=blocks")
	assertPlanTask(t, v1, "a", "implementer reviewer", "Do the change.")
	assertPlanTask(t, v2, "a", "planner implementer", "Do it again.")
	if v1.SHA256 == nil || v1.Size == nil || *v1.Size != len(v1.Markdown) {
		t.Fatalf("version 1 read with include=blocks answers sha256 %v and size %v for %d bytes of markdown", v1.SHA256, v1.Size, len(v1.Markdown))
	}
	plain := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"/versions/1", nil, "alice")
	if plain.Code != http.StatusOK || strings.Contains(plain.Body.String(), `"blocks"`) {
		t.Fatalf("GET /api/v2 version 1 with no include: status=%d body=%s, want the version with no blocks key", plain.Code, plain.Body.String())
	}
	spelledAsV1 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	if code := apitest.ResponseCode(t, spelledAsV1); spelledAsV1.Code != http.StatusBadRequest || code != "QUERY_KEY_UNKNOWN" {
		t.Fatalf("GET /api/v2 version 1?blocks=true: status=%d code=%s, want 400 QUERY_KEY_UNKNOWN", spelledAsV1.Code, code)
	}
}

func TestAPlanVersionWriteRecordsTaskRunStarts(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md",
		":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n")
	check := func(version int, want string) {
		t.Helper()
		var held string
		err := database.Pool.QueryRow(testwait.Context(t), `
			select coalesce(f.task_run_starts::text, 'SQL NULL')
			from artifact_versions v join artifact_version_forms f on f.version_id = v.id
			where v.artifact_id = $1 and v.number = $2`, plan.ID, version).Scan(&held)
		if err != nil {
			t.Fatalf("read the stored run starts of version %d: %v", version, err)
		}
		if held != want {
			t.Errorf("version %d stored task run starts %s, want %s", version, held, want)
		}
	}
	check(1, `{"review": 1}`)
	apitest.EditToVersion(t, handler, plan.ID, 2, map[string]any{
		"op": "replace", "find": "Review the change.", "with": "Review both changes.",
	})
	check(2, `{"review": 1}`)
	apitest.EditToVersionFrom(t, handler, plan.ID, 3, apitest.UploadBase(t, handler, plan.ID), map[string]any{"op": "delete", "block": "review"})
	check(3, `{}`)
	apitest.EditToVersion(t, handler, plan.ID, 4, map[string]any{
		"op": "insert", "after": "end", "markdown": ":::plan_task{#review steps=\"tester\"}\nReview the new change.\n:::\n",
	})
	check(4, `{"review": 4}`)
	apitest.EditToVersion(t, handler, plan.ID, 5, map[string]any{
		"op": "replace", "find": "Review the new change.", "with": "Review the previous publisher's draft.",
	})
	check(5, `{"review": 4}`)
	apitest.SeedExec(t, database, "leave version 5 with only the text available to the earlier publisher", `
		delete from artifact_version_forms f using artifact_versions v
		where v.artifact_id = $1 and v.number = 5 and f.version_id = v.id`, plan.ID)
	apitest.EditToVersion(t, handler, plan.ID, 6, map[string]any{
		"op": "replace", "find": "Review the previous publisher's draft.", "with": "Review the final draft.",
	})
	check(6, `SQL NULL`)
}

func TestSelectedPlanBlockIDsUseStoredHistory(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	const tasks = ":::plan_task{#steady steps=\"tester\"}\nReview this change.\n:::\n\n" +
		":::plan_task{#retyped steps=\"tester\"}\nTest this change.\n:::\n"
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", tasks)
	retyped := strings.Replace(tasks, `plan_task{#retyped steps="tester"}`, "requirement{#retyped}", 1)
	apitest.SeedExec(t, database, "unindexed plan history with a gap", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1, 2, $2), ($1, 3, $3), ($1, 4, $4), ($1, 6, $4)
	`, plan.ID, strings.Replace(tasks, "Review this change.", "Review the new diff.", 1), retyped, tasks)

	for _, test := range []struct {
		path, steady, retyped string
	}{
		{"/api/v2/artifacts/%s/versions/2?include=blocks&task-identities=true", "@1", "@1"},
		{"/api/v2/artifacts/%s/versions/3?include=blocks&task-identities=true", "@1", ""},
		{"/api/v2/artifacts/%s/versions/4?include=blocks&task-identities=true", "@1", "@4"},
		{"/api/v2/artifacts/%s/versions/6?include=blocks&task-identities=true", "@6", "@6"},
		{"/api/v2/artifacts/%s/versions/4?include=blocks", "", ""},
	} {
		target := fmt.Sprintf(test.path, plan.ID)
		answer := apitest.ReadVersionBlocks(t, handler, target)
		got := make(map[string]string, len(*answer.Blocks))
		for _, block := range *answer.Blocks {
			got[block.ID] = block.BlockID
		}
		want := map[string]string{"steady": "", "retyped": ""}
		if test.steady != "" {
			want["steady"] = plan.RefKey + "#steady" + test.steady
		}
		if test.retyped != "" {
			want["retyped"] = plan.RefKey + "#retyped" + test.retyped
		}
		if !maps.Equal(got, want) {
			t.Errorf("GET %s: block IDs %v, want %v", target, got, want)
		}
	}
}

const sizedPlanLists = " skills=\"[&#x22;developing-ci&#x22;]\" docs=\"[&#x22;README.md&#x22;]\""

func sizedPlanText(size string) string {
	return ":::plan_task{#task size=\"" + size + "\"" + sizedPlanLists + "}\nBody.\n:::\n"
}

// A plan a build of block schema version 16 to 18 stored, at that build's renderer version, 10,
// holds its task's size as the total minutes followed by one `m` (size="90m"), any whole count
// (pmdoc's parseStoredTypedAttributeValue). Each read of that version lists the size as the JSON
// number of the count it spells, a count outside 1 to contracts.MinutesAttributeMax among them: GET
// /api/v1/artifacts/{id}/versions/{n}?blocks=true and /api/v2's version read with include=blocks.
// The text read is no part of this: it answers the document's live room where one is open, which
// this test's write left holding the size it wrote, so what it spells depends on the room's life
// (docs' TestStoredTextReadRendersAStoredUnitFormSizeAsThePlainInteger holds the text read).
func TestAStoredUnitFormSizeReadsAsTheCountItSpells(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	stamp := 10
	for _, count := range []string{"90", "0", "12000"} {
		plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan-"+count+".md", sizedPlanText("90"))
		written := apitest.VersionText(t, database, plan.ID, 1)
		stored := strings.Replace(written, `size="90"`, `size="`+count+`m"`, 1)
		if stored == written {
			t.Fatalf("version 1 of the plan holds no size=\"90\" to store in the unit form:\n%s", written)
		}
		apitest.StoreVersionAs(t, database, plan.ID, 1, stored, &stamp)
		want := map[string]string{"size": count, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
		for _, target := range []string{
			"/api/v1/artifacts/" + plan.ID + "/versions/1?blocks=true",
			"/api/v2/artifacts/" + plan.ID + "/versions/1?include=blocks",
		} {
			if got := servedTaskAttributes(t, handler, target); !maps.Equal(got, want) {
				t.Errorf("GET %s of the version stored with size=\"%sm\" lists the task's attributes %v, want %v", target, count, got, want)
			}
		}
	}
}

// A stored version holds a task's size as the plain count this build's rendering writes
// (size="90"), or as the total minutes followed by one `m` that the version-16 build and
// legion-envoy-v37.0.0 wrote (size="90m"). A version read lists either spelling as the one JSON
// number of minutes it counts: GET /api/v2/artifacts/{id}/versions/{n}?include=blocks answers 90 for
// both. This build creates size, so it writes each plan itself.
func TestAStoredSizeInEitherSpellingReadsAsOneNumber(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	stamp := pmdoc.RendererVersion
	want := map[string]string{"size": `90`, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
	for _, spelling := range []string{"90", "90m"} {
		plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan-"+spelling+".md", sizedPlanText("90"))
		stored := strings.Replace(apitest.VersionText(t, database, plan.ID, 1), `size="90"`, `size="`+spelling+`"`, 1)
		if !strings.Contains(stored, ` size="`+spelling+`" `) {
			t.Fatalf("version 1 of the plan holds no size to store as %q:\n%s", spelling, stored)
		}
		apitest.StoreVersionAs(t, database, plan.ID, 1, stored, &stamp)
		target := "/api/v2/artifacts/" + plan.ID + "/versions/1?include=blocks"
		if got := servedTaskAttributes(t, handler, target); !maps.Equal(got, want) {
			t.Errorf("GET %s of the version stored with size=%q lists the task's attributes %v, want %v", target, spelling, got, want)
		}
	}
}

func servedTaskAttributes(t *testing.T, handler http.Handler, target string) map[string]string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	type servedBlock struct {
		Type       string `json:"type"`
		Attributes []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"attributes"`
	}
	body := response.Body.Bytes()
	var blocks []servedBlock
	if err := json.Unmarshal(body, &blocks); err != nil {
		var wrapped struct {
			Blocks *[]servedBlock `json:"blocks"`
		}
		if err := json.Unmarshal(body, &wrapped); err != nil || wrapped.Blocks == nil {
			t.Fatalf("GET %s answers %s, which lists no blocks: %v", target, body, err)
		}
		blocks = *wrapped.Blocks
	}
	attributes := map[string]string{}
	tasks := 0
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		tasks++
		for _, attribute := range block.Attributes {
			attributes[attribute.Name] = string(attribute.Value)
		}
	}
	if tasks != 1 {
		t.Fatalf("GET %s lists %d plan_task blocks, want one: %s", target, tasks, body)
	}
	return attributes
}
