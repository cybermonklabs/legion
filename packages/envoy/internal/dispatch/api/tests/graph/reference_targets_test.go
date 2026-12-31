//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func referenceTargetsRequest(t *testing.T, handler http.Handler, references []string, etag string) *httptest.ResponseRecorder {
	t.Helper()
	return testserver.ListRead(t, handler, apitest.ReferenceTargetsOf(references...), apitest.ListReadOptions{Etag: etag})
}

func referenceTargets(t *testing.T, handler http.Handler, references []string) ([]displaymodel.ReferenceTarget, string) {
	t.Helper()
	response := referenceTargetsRequest(t, handler, references, "")
	if response.Code != http.StatusOK {
		t.Fatalf("read %d references: status=%d body=%s", len(references), response.Code, response.Body.String())
	}
	etag := response.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("the read carries no ETag: %s", response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets, etag
}

func TestReferenceTargetsNamesPinnedDocumentVersions(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, ref := apitest.CreateShipItSpec(t, handler, "CORE")
	testserver.EditIssueDocumentAs(t, handler, issue.Key, "spec", "bob", []map[string]any{
		{"op": "replace", "find": "Ship it.", "with": "Ship it now."},
	})
	wanted := []string{ref, ref + "@v1", ref + "@v999"}
	response := testserver.ListRead(t, handler, apitest.ReferenceTargetsOf(wanted...), apitest.ListReadOptions{Trees: true})
	apitest.WantStatus(t, "read pin names", response, http.StatusOK)
	targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
	if len(targets) != len(wanted) || targets[0].Gone || !strings.Contains(targets[0].Name, "Ship it now.") || targets[0].Pin != nil ||
		targets[1].Gone || !strings.Contains(string(targets[1].TextTree), "Ship it now.") || targets[1].Pin == nil ||
		!strings.Contains(targets[1].Pin.Text, "Ship it.") || !strings.Contains(string(targets[1].Pin.TextTree), "Ship it.") ||
		targets[2].Pin != nil {
		t.Fatalf("want current text on the original fields, a historical text for @v1, and no historical text for a missing version; got %+v", targets)
	}
}

func TestReferenceTargetsResolveABatchInOneRequest(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "First paragraph.\n\nSecond paragraph.\n")
	other := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	ids := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)
	specRef := "dispatch://" + issue.Key + "/spec"
	held := specRef + "#b-" + text.EncodeBlockID(ids["First paragraph."])
	gone := specRef + "#b-" + text.EncodeBlockID(ids["Second paragraph."])
	if ids["First paragraph."] == "" || ids["Second paragraph."] == "" {
		t.Fatalf("the spec's blocks are %v, want both paragraphs", ids)
	}
	edited := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "find": "Second paragraph."}})

	padded := "  dispatch://" + other.Key + "  "
	targets, _ := referenceTargets(t, handler, []string{held, gone, "dispatch://" + other.Key, padded})
	if len(targets) != 4 {
		t.Fatalf("the read answered %#v, want one member per reference", targets)
	}
	if want := (displaymodel.ReferenceTarget{Ref: held, Kind: "block", Name: "First paragraph."}); !reflect.DeepEqual(targets[0], want) {
		t.Errorf("the block that exists answered %#v, want %#v", targets[0], want)
	}
	if want := (displaymodel.ReferenceTarget{Ref: gone, Kind: "block", Gone: true}); !reflect.DeepEqual(targets[1], want) {
		t.Errorf("the deleted block answered %#v, want it gone and unnamed", targets[1])
	}
	if want := (displaymodel.ReferenceTarget{Ref: "dispatch://" + other.Key, Kind: "issue", Name: other.Title, Status: other.Status}); !reflect.DeepEqual(targets[2], want) {
		t.Errorf("the other issue answered %#v, want %#v", targets[2], want)
	}
	if want := (displaymodel.ReferenceTarget{Ref: padded, Kind: "issue", Name: other.Title, Status: other.Status}); !reflect.DeepEqual(targets[3], want) {
		t.Errorf("the padded reference answered %#v, want it resolved and echoed as it was written: %#v", targets[3], want)
	}

	comment := apitest.CreateReferenceAPIComment(t, handler, other.Key, "A comment named short.")
	ask := apitest.CreateIssueAsk(t, handler, other.Key, "An ask named short?")
	asker := testserver.ReadPartAsk(t, handler, ask).Author
	message := apitest.CreateIssueMessage(t, handler, other.Key, map[string]any{"body": "A message named short."}, "alice")
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+other.Key, "notes.md", "A note.\n")
	shortBlock := specRef + "#b-" + text.EncodeBlockID(ids["First paragraph."][:8])
	wanted := []displaymodel.ReferenceTarget{
		{Ref: "dispatch://" + other.Key + "/comment/" + comment.ID[:8], Kind: "comment", Name: "A comment named short.", Author: &comment.Author},
		{Ref: shortBlock, Kind: "block", Name: "First paragraph."},
		{Ref: "dispatch://" + issue.Key + "/comment/" + comment.ID[:8], Kind: "comment", Gone: true},
		{Ref: "dispatch://" + other.Key + "/ask/" + ask[:8], Kind: "ask", Name: "An ask named short?", Author: &asker},
		{Ref: "dispatch://" + other.Key + "/message/" + message.ID[:8], Kind: "message", Name: "A message named short.", Author: &message.Author},
		{Ref: shortBlock + "@v" + strconv.Itoa(edited.Number), Kind: "block", Name: "First paragraph.", Pin: &displaymodel.ReferenceTargetPin{Text: "First paragraph."}},
		{Ref: "dispatch://" + other.Key + "/artifact/" + notes.Artifact.ID[:8], Kind: "artifact", Gone: true},
	}
	references := make([]string, len(wanted))
	for index, want := range wanted {
		references[index] = want.Ref
	}
	short, _ := referenceTargets(t, handler, references)
	if len(short) != len(wanted) {
		t.Fatalf("the read of short ids answered %#v, want one member per reference", short)
	}
	for index, want := range wanted {
		if !reflect.DeepEqual(short[index], want) {
			t.Errorf("%s answered %#v, want %#v", want.Ref, short[index], want)
		}
	}
}

func TestTheReferenceTargetsReadAnswersAnIssuesStatusAlone(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "First paragraph.\n")
	other := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	if issue.Status == "" || issue.Status == "in_progress" {
		t.Fatalf("a new issue's status is %q, want one that is neither empty nor the status the test moves the other issue to", issue.Status)
	}
	if started := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+other.Key,
		map[string]string{"status": "in_progress"}, "alice"); started.Code != http.StatusOK {
		t.Fatalf("start the other issue: status=%d body=%s", started.Code, started.Body.String())
	}
	ids := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)
	if ids["First paragraph."] == "" {
		t.Fatalf("the spec's blocks are %v, want the paragraph", ids)
	}
	block := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(ids["First paragraph."])
	comment := apitest.CreateReferenceAPIComment(t, handler, other.Key, "A comment on the started issue.")
	live := apitest.UploadDocument(t, handler, "/api/v1/issues/"+other.Key, "notes.md", "A note.\n")

	wanted := []displaymodel.ReferenceTarget{
		{Ref: "dispatch://" + other.Key, Kind: "issue", Name: other.Title, Status: "in_progress"},
		{Ref: "dispatch://" + issue.Key, Kind: "issue", Name: issue.Title, Status: issue.Status},
		{Ref: block, Kind: "block", Name: "First paragraph."},
		{Ref: "dispatch://" + other.Key + "/comment/" + comment.ID, Kind: "comment", Name: "A comment on the started issue.", Author: &comment.Author},
		{Ref: "dispatch://" + other.Key + "/artifact/" + live.Artifact.Slug, Kind: "artifact", Name: live.Artifact.Name},
		{Ref: "dispatch://CORE-999", Kind: "issue", Gone: true},
	}
	references := make([]string, len(wanted))
	for index, want := range wanted {
		references[index] = want.Ref
	}
	response := referenceTargetsRequest(t, handler, references, "")
	if response.Code != http.StatusOK {
		t.Fatalf("read %d references: status=%d body=%s", len(references), response.Code, response.Body.String())
	}
	members := apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
	if len(members) != len(wanted) {
		t.Fatalf("the read answered %#v, want one member per reference", members)
	}
	for index, want := range wanted {
		if !reflect.DeepEqual(members[index], want) {
			t.Errorf("%s answered %#v, want %#v", want.Ref, members[index], want)
		}
	}
	keys := apitest.DecodeBody[struct {
		Targets []map[string]any `json:"targets"`
	}](t, response).Targets
	for index, member := range keys {
		if _, carried := member["status"]; carried != (index < 2) {
			t.Errorf("%s answered %v, want the key status on a member naming an issue that is not gone alone", wanted[index].Ref, member)
		}
	}
}

func TestTheReferenceTargetsETagAnswers304UntilAMemberChanges(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "First paragraph.\n")
	other := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	ids := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)
	set := []string{
		"dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(ids["First paragraph."]),
		"dispatch://" + other.Key,
	}

	_, etag := referenceTargets(t, handler, set)
	unchanged := referenceTargetsRequest(t, handler, set, etag)
	if unchanged.Code != http.StatusNotModified || unchanged.Body.Len() != 0 || unchanged.Header().Get("ETag") != etag {
		t.Fatalf("the unchanged set answered status=%d etag=%q body=%q, want 304 under the same tag",
			unchanged.Code, unchanged.Header().Get("ETag"), unchanged.Body.String())
	}

	renamed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+other.Key, map[string]any{
		"title": "Reference issue, renamed",
	}, "alice")
	if renamed.Code != http.StatusOK {
		t.Fatalf("retitle the other issue: status=%d body=%s", renamed.Code, renamed.Body.String())
	}
	changed := referenceTargetsRequest(t, handler, set, etag)
	if changed.Code != http.StatusOK {
		t.Fatalf("the changed set answered status=%d body=%s, want the new answer", changed.Code, changed.Body.String())
	}
	if tag := changed.Header().Get("ETag"); tag == etag {
		t.Errorf("the changed set kept the ETag %s", tag)
	}
	targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, changed).Targets
	if len(targets) != 2 || targets[1].Name != "Reference issue, renamed" {
		t.Errorf("the changed set answered %#v, want the issue's new title", targets)
	}

	renamedTag := changed.Header().Get("ETag")
	if again := referenceTargetsRequest(t, handler, set, renamedTag); again.Code != http.StatusNotModified {
		t.Fatalf("the renamed set read again answered status=%d body=%s, want 304 under its tag", again.Code, again.Body.String())
	}
	started := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+other.Key, map[string]any{
		"status": "in_progress",
	}, "alice")
	if started.Code != http.StatusOK {
		t.Fatalf("start the other issue: status=%d body=%s", started.Code, started.Body.String())
	}
	moved := referenceTargetsRequest(t, handler, set, renamedTag)
	if moved.Code != http.StatusOK {
		t.Fatalf("the set whose issue moved status answered status=%d body=%s, want the new answer", moved.Code, moved.Body.String())
	}
	if tag := moved.Header().Get("ETag"); tag == renamedTag {
		t.Errorf("the set whose issue moved status kept the ETag %s", tag)
	}
	targets = apitest.DecodeBody[displaymodel.ReferenceTargets](t, moved).Targets
	if len(targets) != 2 || targets[1].Name != "Reference issue, renamed" || targets[1].Status != "in_progress" {
		t.Errorf("the set whose issue moved status answered %#v, want the same title under the status in_progress", targets)
	}
}

func TestTheReferenceTargetsV2ReadAnswersAnIssuesStatusUnderATagThatMovesWithIt(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "First paragraph.\n")
	other := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	if other.Status == "" || other.Status == "in_progress" {
		t.Fatalf("a new issue's status is %q, want one that is neither empty nor the status the test moves it to", other.Status)
	}
	ids := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)
	if ids["First paragraph."] == "" {
		t.Fatalf("the spec's blocks are %v, want the paragraph", ids)
	}
	block := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(ids["First paragraph."])
	comment := apitest.CreateReferenceAPIComment(t, handler, other.Key, "A comment on the other issue.")
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+other.Key, "notes.md", "A note.\n")

	wanted := []displaymodel.ReferenceTarget{
		{Ref: "dispatch://" + other.Key, Kind: "issue", Name: other.Title, Status: other.Status},
		{Ref: "dispatch://" + issue.Key, Kind: "issue", Name: issue.Title, Status: issue.Status},
		{Ref: block, Kind: "block", Name: "First paragraph."},
		{Ref: "dispatch://" + other.Key + "/comment/" + comment.ID, Kind: "comment", Name: "A comment on the other issue.", Author: &comment.Author},
		{Ref: "dispatch://" + other.Key + "/artifact/" + notes.Artifact.Slug, Kind: "artifact", Name: notes.Artifact.Name},
		{Ref: "dispatch://CORE-999", Kind: "issue", Gone: true},
	}
	references := make([]string, len(wanted))
	for index, want := range wanted {
		references[index] = want.Ref
	}
	target := "/api/v2/reference-targets?" + url.Values{"ref": references}.Encode()
	read := func(etag string) *httptest.ResponseRecorder {
		t.Helper()
		return testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: etag})
	}
	requireMembers := func(response *httptest.ResponseRecorder, what string) {
		t.Helper()
		members := apitest.DecodeBody[core.PageForTest[displaymodel.ReferenceTarget]](t, response)
		if members.Total != len(wanted) || len(members.Items) != len(wanted) {
			t.Fatalf("%s answered %#v, want one member per reference", what, members)
		}
		for index, want := range wanted {
			if !reflect.DeepEqual(members.Items[index], want) {
				t.Errorf("%s: %s answered %#v, want %#v", what, want.Ref, members.Items[index], want)
			}
		}
	}

	first := read("")
	etag := apitest.ListETagOf(t, first, "GET /api/v2/reference-targets")
	requireMembers(first, "the first read")
	for index, member := range apitest.DecodeBody[core.PageForTest[map[string]any]](t, first).Items {
		if _, carried := member["status"]; carried != (index < 2) {
			t.Errorf("%s answered %v, want the key status on a member naming an issue that is not gone alone", wanted[index].Ref, member)
		}
	}
	apitest.RequireNotModified(t, read(etag), etag, "the unchanged set read under its tag")

	started := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+other.Key, map[string]any{
		"status": "in_progress",
	}, "alice")
	if started.Code != http.StatusOK {
		t.Fatalf("start the other issue: status=%d body=%s", started.Code, started.Body.String())
	}
	moved := read(etag)
	if moved.Code != http.StatusOK {
		t.Fatalf("the set whose issue moved status, read under the tag before the move, answered status=%d body=%q, want the new answer under a new tag",
			moved.Code, moved.Body.String())
	}
	if tag := apitest.ListETagOf(t, moved, "the set whose issue moved status"); tag == etag {
		t.Errorf("the set whose issue moved status kept the ETag %s", tag)
	}
	wanted[0].Status = "in_progress"
	requireMembers(moved, "the set whose issue moved status")
}

func TestReferenceTargetsRefuseASetPastTheCapAndAReferenceItCannotRead(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	reference := "dispatch://" + issue.Key

	atCap := make([]string, core.ReferenceTargetsMaxForTest)
	for index := range atCap {
		atCap[index] = reference
	}
	targets, _ := referenceTargets(t, handler, atCap)
	if len(targets) != core.ReferenceTargetsMaxForTest || targets[core.ReferenceTargetsMaxForTest-1].Name != issue.Title {
		t.Fatalf("a set of %d references answered %d members, want one per reference, each the issue",
			core.ReferenceTargetsMaxForTest, len(targets))
	}

	past := referenceTargetsRequest(t, handler, append(atCap, reference), "")
	if past.Code != http.StatusBadRequest ||
		!strings.Contains(past.Body.String(), `"code":"CAP_EXCEEDED"`) {
		t.Fatalf("a set one past the cap answered status=%d body=%s, want 400 CAP_EXCEEDED naming the cap",
			past.Code, past.Body.String())
	}

	unreadable := referenceTargetsRequest(t, handler, []string{reference, "https://example.com/notes"}, "")
	if unreadable.Code != http.StatusBadRequest ||
		!strings.Contains(unreadable.Body.String(), `"code":"INVALID_REFERENCE"`) ||
		!strings.Contains(unreadable.Body.String(), "https://example.com/notes") {
		t.Fatalf("a reference the grammar cannot read answered status=%d body=%s, want 400 INVALID_REFERENCE naming it",
			unreadable.Code, unreadable.Body.String())
	}

	const person = "dispatch://person/alice@example.com"
	personal := referenceTargetsRequest(t, handler, []string{reference, person}, "")
	if personal.Code != http.StatusBadRequest ||
		!strings.Contains(personal.Body.String(), `"code":"INVALID_REFERENCE"`) ||
		!strings.Contains(personal.Body.String(), person) {
		t.Fatalf("a reference to a person answered status=%d body=%s, want 400 INVALID_REFERENCE naming it",
			personal.Code, personal.Body.String())
	}

	none := referenceTargetsRequest(t, handler, nil, "")
	if none.Code != http.StatusBadRequest || !strings.Contains(none.Body.String(), `"code":"INVALID_REFERENCE"`) {
		t.Fatalf("a read naming no reference answered status=%d body=%s, want 400 INVALID_REFERENCE",
			none.Code, none.Body.String())
	}

	shared := apitest.CreateSpecIssue(t, handler, "CORE", ":::requirement{#deadbeef-one}\nThe first requirement.\n:::\n\n"+
		":::requirement{#deadbeef-two}\nThe second requirement.\n:::\n")
	short := "dispatch://" + shared.Key + "/spec#b-deadbeef"
	answered := referenceTargetsRequest(t, handler, []string{short, reference}, "")
	if answered.Code != http.StatusOK {
		t.Fatalf("a set that holds a block prefix two blocks carry answered status=%d body=%s, want 200",
			answered.Code, answered.Body.String())
	}
	members := apitest.DecodeBody[displaymodel.ReferenceTargets](t, answered).Targets
	wanted := []displaymodel.ReferenceTarget{
		{Ref: short, Kind: "block", Name: "", Gone: true, Ambiguous: true},
		{Ref: reference, Kind: "issue", Name: issue.Title, Status: issue.Status},
	}
	if !reflect.DeepEqual(members, wanted) {
		t.Fatalf("a set that holds a block prefix two blocks carry answered %#v, want %#v", members, wanted)
	}
	keys := apitest.DecodeBody[struct {
		Targets []map[string]any `json:"targets"`
	}](t, answered).Targets
	if keys[0]["ambiguous"] != true {
		t.Errorf("the ambiguous member is %v, want the key ambiguous true", keys[0])
	}
	if _, carried := keys[1]["ambiguous"]; carried {
		t.Errorf("the other member is %v, want no key ambiguous", keys[1])
	}

	ambiguousTag := answered.Header().Get("ETag")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+shared.Key, "spec.md", ":::requirement{#cafe-one}\nThe only requirement.\n:::\n")
	cleared := referenceTargetsRequest(t, handler, []string{short, reference}, ambiguousTag)
	if cleared.Code != http.StatusOK || cleared.Header().Get("ETag") == ambiguousTag {
		t.Fatalf("once no block carries the prefix, the ambiguous answer's tag answered status=%d etag=%q (was %q), want the new answer under a new tag",
			cleared.Code, cleared.Header().Get("ETag"), ambiguousTag)
	}
	wanted[0].Ambiguous = false
	if members := apitest.DecodeBody[displaymodel.ReferenceTargets](t, cleared).Targets; !reflect.DeepEqual(members, wanted) {
		t.Fatalf("once no block carries the prefix, the set answered %#v, want %#v", members, wanted)
	}
}

func TestReferenceTargetsMarkAnEditedPostAndGiveNoWordOfADeletedOne(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	const commentWords, messageWords = "zarquoncommentwords", "zarquonmessagewords"
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, commentWords+" first block.\n\nSecond block.")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": messageWords + " first block.\n\nSecond block."}, "alice")
	commentRef := "dispatch://" + issue.Key + "/comment/" + comment.ID
	messageRef := "dispatch://" + issue.Key + "/message/" + message.ID
	set := []string{commentRef, commentRef + "#b-b1", messageRef, messageRef + "#b-b1"}
	words := []string{commentWords, commentWords, messageWords, messageWords}
	blocks := []string{set[1], set[3]}

	read := func(trees bool) ([]displaymodel.ReferenceTarget, string) {
		t.Helper()
		response := testserver.ListRead(t, handler, apitest.ReferenceTargetsOf(set...), apitest.ListReadOptions{Trees: trees})
		if response.Code != http.StatusOK {
			t.Fatalf("read the set (trees %t): status=%d body=%s", trees, response.Code, response.Body.String())
		}
		members := apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets
		if len(members) != len(set) {
			t.Fatalf("the set (trees %t) answered %#v, want one member per reference", trees, members)
		}
		return members, response.Body.String()
	}
	changedBlocks := func(what, etag string) ([]displaymodel.ReferenceTarget, string) {
		t.Helper()
		response := referenceTargetsRequest(t, handler, blocks, etag)
		if response.Code != http.StatusOK || response.Header().Get("ETag") == etag {
			t.Fatalf("the blocks %s, read holding the tag before it, answered status=%d etag=%q (was %q), want the new answer under a new tag",
				what, response.Code, response.Header().Get("ETag"), etag)
		}
		return apitest.DecodeBody[displaymodel.ReferenceTargets](t, response).Targets, response.Header().Get("ETag")
	}

	standingTrees := make([]string, len(set))
	for _, trees := range []bool{false, true} {
		members, _ := read(trees)
		for index, member := range members {
			if member.Gone || !strings.Contains(member.Name, words[index]) {
				t.Errorf("before any correction (trees %t) %s answered %#v, want its post's words", trees, set[index], member)
			}
			if member.EditedAt != nil || member.DeletedAt != nil || member.DeletedBy != nil {
				t.Errorf("before any correction (trees %t) %s carries a mark: %#v", trees, set[index], member)
			}
			if block := member.Kind == "block"; trees && block != strings.Contains(string(member.TextTree), words[index]) {
				t.Errorf("before any correction (trees %t) %s answered the tree %s, want its block's words in a block's tree alone", trees, set[index], member.TextTree)
			}
			if trees {
				standingTrees[index] = string(member.TextTree)
			}
		}
	}
	standingBlocks, standingTag := referenceTargets(t, handler, blocks)

	commentEdited := apitest.EditThreadComment(t, handler, comment.ID, commentWords+" first block.\n\nSecond block, corrected.", "alice")
	messageEdited := apitest.EditIssueMessage(t, handler, message.ID, messageWords+" first block.\n\nSecond block, corrected.", "alice").EditedAt
	if messageEdited == nil {
		t.Fatalf("the edit of the message answered no edited_at")
	}
	editedAt := []time.Time{commentEdited, commentEdited, *messageEdited, *messageEdited}
	for _, trees := range []bool{false, true} {
		members, _ := read(trees)
		for index, member := range members {
			if member.Gone || !strings.Contains(member.Name, words[index]) || member.DeletedAt != nil || member.DeletedBy != nil {
				t.Errorf("after the edit (trees %t) %s answered %#v, want its post's words and no delete mark", trees, set[index], member)
			}
			if member.EditedAt == nil || !member.EditedAt.Equal(editedAt[index]) {
				t.Errorf("after the edit (trees %t) %s carries edited_at %v, want the edit's time %s", trees, set[index], member.EditedAt, editedAt[index])
			}
			if trees && member.Kind == "block" && string(member.TextTree) != standingTrees[index] {
				t.Errorf("after the edit (trees %t) %s answered the tree %s, want the tree the edit left as it was, %s", trees, set[index], member.TextTree, standingTrees[index])
			}
		}
	}
	editedBlocks, editedTag := changedBlocks("after the edit", standingTag)
	for index, member := range editedBlocks {
		if member.Name != standingBlocks[index].Name {
			t.Errorf("after the edit %s is named %q, want the name the edit left as it was, %q", blocks[index], member.Name, standingBlocks[index].Name)
		}
	}

	commentDeleted := apitest.DeleteThreadComment(t, handler, comment.ID, "alice").DeletedAt
	messageDeleted := apitest.DeleteIssueMessage(t, handler, message.ID, "alice").DeletedAt
	if commentDeleted == nil || messageDeleted == nil {
		t.Fatalf("the deletes answered no mark: comment %v, message %v", commentDeleted, messageDeleted)
	}
	deletedAt := []time.Time{*commentDeleted, *commentDeleted, *messageDeleted, *messageDeleted}
	deleteMarked := func(what, ref string, member displaymodel.ReferenceTarget, edited, deleted time.Time) {
		t.Helper()
		if member.EditedAt == nil || !member.EditedAt.Equal(edited) {
			t.Errorf("after the delete (%s) %s carries edited_at %v, want the edit's time %s", what, ref, member.EditedAt, edited)
		}
		if member.DeletedAt == nil || !member.DeletedAt.Equal(deleted) ||
			member.DeletedBy == nil || member.DeletedBy.Kind != "user" || member.DeletedBy.ID != "alice" {
			t.Errorf("after the delete (%s) %s carries the mark %v by %#v, want alice's delete at %s", what, ref, member.DeletedAt, member.DeletedBy, deleted)
		}
	}
	for _, trees := range []bool{false, true} {
		members, body := read(trees)
		for _, word := range []string{commentWords, messageWords} {
			if strings.Contains(body, word) {
				t.Errorf("after the delete (trees %t) the read gives the deleted words %q: %s", trees, word, body)
			}
		}
		for index, member := range members {
			if block := member.Kind == "block"; member.Gone != block || member.Name != "" || len(member.TextTree) != 0 {
				t.Errorf("after the delete (trees %t) %s answered %#v, want no name and no tree, the post in its place and its block gone", trees, set[index], member)
			}
			deleteMarked("the post and its block, trees "+strconv.FormatBool(trees), set[index], member, editedAt[index], deletedAt[index])
		}
	}
	deletedBlocks, _ := changedBlocks("after the delete", editedTag)
	if len(deletedBlocks) != len(blocks) {
		t.Fatalf("after the delete the blocks alone answered %#v, want one member per block", deletedBlocks)
	}
	for index, member := range deletedBlocks {
		if !member.Gone || member.Name != "" {
			t.Errorf("after the delete (the blocks alone) %s answered %#v, want it gone with no name", blocks[index], member)
		}
		deleteMarked("the blocks alone", blocks[index], member, editedAt[2*index+1], deletedAt[2*index+1])
	}
}
