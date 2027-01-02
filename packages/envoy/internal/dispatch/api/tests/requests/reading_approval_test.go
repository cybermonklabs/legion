//go:build testhooks

package requests_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	readingProse       = "The service ships behind a flag."
	readingDecisionOne = "We chose REST."
	readingDecisionTwo = "We chose Postgres."
	readingReason      = "A client that needs streaming would change it."
	readingCertainty   = ` uncertainty="medium" uncertainty_reason="` + readingReason + `"`
	readingOfOne       = "The agent reads it as REST for every service."
	readingQuestion    = "Which transport do we expose?"
	readingOpenWords   = "Which region goes first?"
	readingAskWithout  = ":::ask{#a2 urgency=\"med\" multiple=\"false\"}\n" + readingOpenWords + "\n:::\n"
	readingStillOpen   = "Which store holds the queue?"
	readingOpenAsk     = ":::ask{#a3 urgency=\"low\" multiple=\"false\"}\n" + readingStillOpen + "\n\n- Postgres: The one we run\n- Redis: The faster one\n:::\n"
	readingDeclined    = "Who owns the rollout?"
	readingDeclinedAsk = ":::ask{#a4 urgency=\"high\" multiple=\"false\"}\n" + readingDeclined + "\n\n- Ops: The ops team\n- Dev: The service team\n:::\n"
	readingDeclineNote = "Not mine to choose: ask the design lead."
	readingSpec        = "# Plan\n\n" + readingProse + "\n\n" +
		"::::decision{#d1" + readingCertainty + "}\n" + readingDecisionOne + "\n\n:::reading{#r1}\n" + readingOfOne + "\n:::\n::::\n\n" +
		":::decision{#d2}\n" + readingDecisionTwo + "\n:::\n\n" +
		":::ask{#a1 urgency=\"med\" multiple=\"false\"}\n" + readingQuestion + "\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\n" +
		readingAskWithout + "\n" + readingOpenAsk + "\n" + readingDeclinedAsk
	readingOfTwo    = "The agent reads it as Postgres for every store."
	readingOfAnswer = "The agent reads the answer as the quiet region first."
)

func readingAndAttributeCarrySentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: the readings of its decisions and of its answered asks, which change no decision, and the server-owned attributes of its ask blocks, which hold no answer, were the whole change since it.", from)
}

func approvedReadingSpec(t *testing.T, handler http.Handler, database *store.Store, title string, asStored func(markdown string) string) apitest.ReadingFixture {
	t.Helper()
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": title, "spec": readingSpec, "force": true, "actor": apitest.SessionActor(),
	})
	apitest.RequireAgentWrite(t, "the agent's issue "+title, created, http.StatusCreated)
	issue := apitest.DecodeBody[model.Issue](t, created)
	asks := apitest.ReadingAsksOpened(t, handler, issue.Key, map[string]string{
		"a1": readingQuestion, "a2": readingOpenWords, "a3": readingStillOpen, "a4": readingDeclined,
	})
	apitest.AnswerDecisionBlock(t, handler, asks["a1"], "alice", []string{"REST"}, "", nil)
	apitest.AnswerDecisionBlock(t, handler, asks["a2"], "alice", []string{}, "The quiet one, East.", nil)
	if declined := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks["a4"]+"/decline",
		map[string]any{"note": readingDeclineNote}, "alice"); declined.Code != http.StatusOK {
		t.Fatalf("alice declines a4: status=%d body=%s", declined.Code, declined.Body.String())
	}
	spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	apitest.RequireDecidedByNode(t, database, "the agent's decision d1", spec.Address("d1"), graphstore.KindSession, apitest.DecidingSession)
	apitest.RequireValue(t, database, spec.Address("d1"), refs.ValueUncertainty, "medium")
	apitest.RequireValue(t, database, spec.Address("d1"), refs.ValueUncertaintyReason, readingReason)
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	if asStored != nil {
		apitest.StoreAsTheLatestVersion(t, database, issue.PrimaryArtifactID, asStored(testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)))
	}
	approval := apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	return apitest.ReadingFixture{IssueKey: issue.Key, ArtifactID: issue.PrimaryArtifactID, Approval: approval, Open: asks["a3"], Declined: asks["a4"]}
}

func requireOpenAndDeclinedAsks(t *testing.T, handler http.Handler, fixture apitest.ReadingFixture, number int, markdown string) {
	t.Helper()
	if held := apitest.AskServerAttribute.FindString(markdown); held != "" {
		t.Fatalf("version %d reads\n%s\nwant no%s, as how a question ended is in its record alone", number, markdown, held)
	}
	for _, block := range []string{readingOpenAsk, readingDeclinedAsk} {
		if !strings.Contains(markdown, block) {
			t.Fatalf("version %d reads\n%s\nwant it holding the ask block\n%s\nas it was written", number, markdown, block)
		}
	}
	if open := testserver.ReadBlockAsk(t, handler, fixture.Open); open.State != "open" {
		t.Fatalf("a3 reads %q at version %d, want it still open", open.State, number)
	}
	declined := testserver.ReadBlockAsk(t, handler, fixture.Declined)
	if declined.State != "resolved" || declined.Resolution == nil || declined.Resolution.Kind != model.AskResolutionDeclined ||
		declined.Resolution.Reason != readingDeclineNote {
		t.Fatalf("a4 reads %q with the resolution %+v at version %d, want it declined with the note %q", declined.State, declined.Resolution, number, readingDeclineNote)
	}
}

func replacedOnce(t *testing.T, markdown, old, with string) string {
	t.Helper()
	if count := strings.Count(markdown, old); count != 1 {
		t.Fatalf("the spec holds %q %d times, want once:\n%s", old, count, markdown)
	}
	return strings.Replace(markdown, old, with, 1)
}

type readingWrite struct {
	name   string
	upload func(t *testing.T, markdown string) string
	edit   []map[string]string
	holds  string
	drops  string
}

var readingWrites = []readingWrite{
	{
		name: "a reading added under a decision",
		upload: func(t *testing.T, markdown string) string {
			return replacedOnce(t, markdown, ":::decision{#d2 replaced=\"false\"}\n"+readingDecisionTwo+"\n:::\n",
				"::::decision{#d2 replaced=\"false\"}\n"+readingDecisionTwo+"\n\n:::reading{#r2}\n"+readingOfTwo+"\n:::\n::::\n")
		},
		edit: []map[string]string{apitest.ReplaceOp(readingDecisionTwo,
			"::::decision{#d2}\n"+readingDecisionTwo+"\n\n:::reading{#r2}\n"+readingOfTwo+"\n:::\n::::")},
		holds: ":::reading{#r2}\n" + readingOfTwo + "\n:::\n",
	},
	{
		name: "a reading added inside an answered ask",
		upload: func(t *testing.T, markdown string) string {
			opened := replacedOnce(t, markdown, ":::ask{#a2 ", "::::ask{#a2 ")
			return replacedOnce(t, opened, readingOpenWords+"\n:::\n",
				readingOpenWords+"\n\n:::reading{#r3}\n"+readingOfAnswer+"\n:::\n::::\n")
		},
		edit: []map[string]string{apitest.ReplaceOp(readingOpenWords,
			"::::ask{#a2 urgency=\"med\" multiple=\"false\"}\n"+readingOpenWords+"\n\n:::reading{#r3}\n"+readingOfAnswer+"\n:::\n::::")},
		holds: ":::reading{#r3}\n" + readingOfAnswer + "\n:::\n",
	},
	{
		name: "a reading added inside the answered ask that offers options",
		upload: func(t *testing.T, markdown string) string {
			opened := replacedOnce(t, markdown, ":::ask{#a1 ", "::::ask{#a1 ")
			return replacedOnce(t, opened, "Streaming\n:::\n",
				"Streaming\n\n:::reading{#r4}\n"+readingOfAnswer+"\n:::\n::::\n")
		},
		holds: ":::reading{#r4}\n" + readingOfAnswer + "\n:::\n",
	},
	{
		name: "a reading's text edited",
		upload: func(t *testing.T, markdown string) string {
			return replacedOnce(t, markdown, "for every service.", "for every public service.")
		},
		edit:  []map[string]string{apitest.ReplaceOp("for every service.", "for every public service.")},
		holds: "The agent reads it as REST for every public service.",
		drops: readingOfOne,
	},
	{
		name: "a reading removed",
		upload: func(t *testing.T, markdown string) string {
			return replacedOnce(t, markdown, "::::decision{#d1"+readingCertainty+" replaced=\"false\"}\n"+readingDecisionOne+"\n\n:::reading{#r1}\n"+readingOfOne+"\n:::\n::::\n",
				":::decision{#d1"+readingCertainty+" replaced=\"false\"}\n"+readingDecisionOne+"\n:::\n")
		},
		edit:  []map[string]string{{"op": "delete", "block": "r1"}},
		holds: ":::decision{#d1" + readingCertainty + " replaced=\"false\"}\n" + readingDecisionOne + "\n:::\n",
		drops: readingOfOne,
	},
}

var supersedingWrites = []readingWrite{
	{name: "the decision's own words changed", edit: []map[string]string{apitest.ReplaceOp(readingDecisionOne, "We chose gRPC.")}},
	{name: "prose outside any reading changed", edit: []map[string]string{apitest.ReplaceOp(readingProse, "The service ships behind a flag and a canary.")}},
	{name: "the decision's words and the prose changed at once, beside a reading", edit: []map[string]string{
		apitest.ReplaceOp(readingDecisionOne, "We chose gRPC."),
		apitest.ReplaceOp(readingProse, "The service ships behind a flag and a canary."),
		apitest.ReplaceOp("for every service.", "for every public service."),
	}},
	{name: "a reading retyped into a decision", edit: []map[string]string{{"op": "retype", "block": "r1", "type": "decision"}}},
}

func writeReadingSpec(t *testing.T, handler http.Handler, database *store.Store, fixture apitest.ReadingFixture, write readingWrite, upload bool) *testserver.TestWriteAdvice {
	t.Helper()
	version := fixture.Approval.Version + 1
	var advice *testserver.TestWriteAdvice
	if upload {
		uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.IssueKey+"/artifacts", map[string]any{
			"actor": apitest.SessionActor(), "name": "spec.md", "content": write.upload(t, testserver.DocumentMarkdown(t, handler, fixture.ArtifactID)),
			"precondition": apitest.UploadBase(t, handler, fixture.ArtifactID),
		})
		advice = testserver.AdviceFromResponse(t, uploaded.Code, uploaded.Body.String())
		apitest.WaitForArtifactVersion(t, handler, fixture.ArtifactID, version)
	} else {
		advice = testserver.AgentEditFrom(t, handler, fixture.ArtifactID, version, apitest.UploadBase(t, handler, fixture.ArtifactID), write.edit...)
	}
	testserver.AwaitSettled(t, database, fixture.ArtifactID)
	if stored := apitest.DocumentVersions(t, handler, fixture.ArtifactID); stored[len(stored)-1].Number != version {
		t.Fatalf("%s: once the spec owes no settlement its latest version is %d, want %d: the write stores one version past the approved version %d",
			write.name, stored[len(stored)-1].Number, version, fixture.Approval.Version)
	}
	stored := testserver.VersionMarkdown(t, handler, fixture.ArtifactID, version)
	if !strings.Contains(stored, write.holds) || write.drops != "" && strings.Contains(stored, write.drops) {
		t.Fatalf("%s: version %d reads back as\n%s\nwant it holding %q and not %q", write.name, version, stored, write.holds, write.drops)
	}
	requireOpenAndDeclinedAsks(t, handler, fixture, version, stored)
	return advice
}

func requireApprovedAtTheCurrentVersion(t *testing.T, handler http.Handler, fixture apitest.ReadingFixture, advice *testserver.TestWriteAdvice, reason, what string) {
	t.Helper()
	approved, written := fixture.Approval.Version, fixture.Approval.Version+1
	reviews := apitest.DocumentReviews(t, handler, fixture.ArtifactID)
	reached := 0
	for _, review := range reviews {
		if review.State == "approved" {
			reached = review.Version
			break
		}
	}
	got := apitest.ReadApproval(t, handler, fixture.ArtifactID)
	if got.Approval == nil || got.Approval.State != "approved" || got.Approval.Version == nil || *got.Approval.Version != got.Approval.LatestVersion {
		state, at, latest := "none", 0, 0
		if got.Approval != nil {
			state, latest = got.Approval.State, got.Approval.LatestVersion
			if got.Approval.Version != nil {
				at = *got.Approval.Version
			}
		}
		t.Fatalf("%s: GET /api/v2/artifacts/%s answers the approval %s at version %d with the latest version %d, so the current version is not approved: the carry reached version %d, and the person must approve version %d again",
			what, fixture.ArtifactID, state, at, latest, reached, latest)
	}
	if got.Approval.LatestVersion != written {
		t.Fatalf("%s: the latest version is %d, want %d, the one version the write stored", what, got.Approval.LatestVersion, written)
	}
	var person *apitest.ServedReview
	for index := range reviews {
		if reviews[index].ID == fixture.Approval.ID {
			person = &reviews[index]
		}
	}
	if person == nil || person.Version != approved || person.State != "approved" || len(reviews) != 2 {
		t.Fatalf("%s: the reviews are %+v, want the person's approval %s still standing at version %d and one carry, for the version the write stored",
			what, reviews, fixture.Approval.ID, approved)
	}
	carried := reviews[0]
	if carried.ID == fixture.Approval.ID || carried.Version != written || carried.State != "approved" || string(carried.Actor) != string(person.Actor) ||
		carried.Reason == nil || *carried.Reason != reason {
		recorded := "<none>"
		if carried.Reason != nil {
			recorded = *carried.Reason
		}
		t.Fatalf("%s: the review of version %d is %+v (reason %q), want the carry approving it as %s with the reason %q",
			what, written, carried, recorded, person.Actor, reason)
	}
	if advice.SupersededApproval != nil {
		t.Fatalf("%s: the write's advice reports the superseded approval %+v, want none: its version carries the approval", what, advice.SupersededApproval)
	}
}

// If this test fails because it is brittle, delete it.
func TestAReadingKeepsAPersonsApprovalOfTheCurrentSpec(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "TEST project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issues := 0
	fixture := func(t *testing.T, asStored func(markdown string) string) apitest.ReadingFixture {
		t.Helper()
		issues++
		return approvedReadingSpec(t, handler, database, fmt.Sprintf("Reading fixture %d", issues), asStored)
	}
	for _, write := range readingWrites {
		for _, upload := range []bool{true, false} {
			if !upload && write.edit == nil {
				continue
			}
			how := "an edit of the document"
			if upload {
				how = "an upload of the whole document"
			}
			t.Run(write.name+", by "+how, func(t *testing.T) {
				spec := fixture(t, nil)
				advice := writeReadingSpec(t, handler, database, spec, write, upload)
				requireApprovedAtTheCurrentVersion(t, handler, spec, advice, apitest.ReadingCarrySentence(spec.Approval.Version), write.name+", by "+how)
				t.Logf("%s, by %s: version %d reads approved, carried from the person's approval of version %d",
					write.name, how, spec.Approval.Version+1, spec.Approval.Version)
			})
			t.Run(write.name+", by "+how+", over an approved version that holds the answers", func(t *testing.T) {
				spec := fixture(t, func(markdown string) string {
					for _, opener := range []string{":::ask{#a1 urgency=\"med\" multiple=\"false\"", ":::ask{#a2 urgency=\"med\" multiple=\"false\""} {
						markdown = replacedOnce(t, markdown, opener, opener+` state="answered" answered_by="alice" answered_at="2026-12-31T09:00:00Z"`)
					}
					return markdown
				})
				advice := writeReadingSpec(t, handler, database, spec, write, upload)
				requireApprovedAtTheCurrentVersion(t, handler, spec, advice, readingAndAttributeCarrySentence(spec.Approval.Version), write.name+", by "+how)
			})
		}
	}
	for _, write := range supersedingWrites {
		t.Run(write.name, func(t *testing.T) {
			spec := fixture(t, nil)
			advice := testserver.AgentEditFrom(t, handler, spec.ArtifactID, spec.Approval.Version+1, apitest.UploadBase(t, handler, spec.ArtifactID), write.edit...)
			testserver.RequireSupersededByTheWrite(t, handler, spec, advice, write.name)
			t.Logf("%s: version %d supersedes the person's approval of version %d", write.name, spec.Approval.Version+1, spec.Approval.Version)
		})
	}
}
