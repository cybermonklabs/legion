package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const actAnswerSpec = "Context\n\n" +
	":::ask{#region urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n\n" +
	":::ask{#wave urgency=\"low\" multiple=\"false\"}\nHow many regions take the first wave?\n\n- One: One region.\n- Two: Two regions.\n:::\n"

func seededActDocument(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, actAnswerSpec)
	service := New(Deps{Store: database, Events: events.NewBroker(), Clock: clocktest.Held()})
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, actAnswerSpec)
	armSettlement(service, artifactID)
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "settlement to index both blocks", func() (readOrError[int], bool) {
		var rows readOrError[int]
		rows.Err = database.Pool.QueryRow(reading, `
			select count(*) from asks where block_artifact_id = $1 and block_id = any($2::text[])
		`, artifactID, []string{"region", "wave"}).Scan(&rows.Read)
		return rows, rows.Err == nil && rows.Read == 2
	})
	return database, service, artifactID
}

func answerWithAct(login string, selected []string, act *model.ActorAct) model.AskAnswer {
	return model.AskAnswer{User: login, Selected: selected, At: time.Now().UTC(), Act: act}
}

// If this test fails because it is brittle, delete it.
func TestNoActDecidesTheCarryOfTheVersionAnAnswerWrites(t *testing.T) {
	t.Parallel()
	narrow := &model.ActorAct{Session: "session-agent", TokenID: "token-1", TokenName: "planner", Scopes: []string{model.ScopePerson}}
	approving := &model.ActorAct{Session: "session-agent", TokenID: "token-1", TokenName: "architect", Scopes: []string{model.ScopePerson, model.ScopeApprove}}
	for _, test := range []struct {
		name         string
		region, wave *model.ActorAct
	}{
		{name: "an act holding person alone", region: narrow, wave: narrow},
		{name: "an act holding approve", region: approving, wave: approving},
		{name: "a narrow agent's answer beside the person's own", region: narrow, wave: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			database, service, artifactID := seededActDocument(t)
			approved := latestVersionNumber(t, service, artifactID)
			approveStoredVersion(t, database, artifactID, approved, "alice")
			before, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}

			answerActAsk(t, service, artifactID, "region", answerWithAct("alice", []string{"East"}, test.region))
			answerActAsk(t, service, artifactID, "wave", answerWithAct("alice", []string{"One"}, test.wave))
			settleCurrentGeneration(t, service, artifactID)

			after, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if same, err := renderedWithoutAskServerAttributes(before, after); err != nil || !same {
				t.Fatalf("the answers left the document reading %q (%v), want it as it was but for its ask blocks' server-owned attributes:\n%s", after, err, before)
			}
			if strings.Count(after, ` state="answered" answered_by="alice" answered_at="`) != 2 || strings.Contains(after, "selected=") {
				t.Fatalf("the answers left the document reading %q, want each block holding its state, answerer and time and no answer's words", after)
			}
			if latest := latestVersionNumber(t, service, artifactID); latest != approved+1 {
				t.Fatalf("the answers left the document at version %d, want version %d, the one version they wrote", latest, approved+1)
			}
			if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 2 || approvals != 1 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version %d carried to version %d",
					reviews, approvals, approved, approved+1)
			}
			if reason := approvedReasonAt(t, service, artifactID, approved+1); reason != attributeRemovalReason(approved) {
				t.Fatalf("the review carried to version %d reads %q, want %q", approved+1, reason, attributeRemovalReason(approved))
			}
			for _, block := range []string{"region", "wave"} {
				if ask := blockAskOn(t, service, artifactID, block); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" {
					t.Fatalf("the ask of %s reads %s with answer %+v, want it answered for alice", block, ask.State, ask.Answer)
				}
			}
		})
	}
}

func renderedWithoutAskServerAttributes(a, b string) (bool, error) {
	trees := make([]*pmdoc.Node, 2)
	for index, markdown := range []string{a, b} {
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			return false, err
		}
		trees[index], _ = withoutAskServerAttributes(tree)
	}
	return renderSame(trees[0], trees[1])
}

func answerActAsk(t *testing.T, service *Service, artifactID, blockID string, answer model.AskAnswer) {
	t.Helper()
	person := model.Actor{Kind: "user", ID: answer.User, Act: answer.Act}
	change := asks.Answered(answer)
	change.Who, change.At = person, answer.At
	settleAskAs(t, service, artifactID, blockID, blockAskOn(t, service, artifactID, blockID).ID, person, change)
}

func TestACarriedApprovalNamesDispatchAsTheOneThatActed(t *testing.T) {
	t.Parallel()
	const person = `{"kind":"user","id":"alice","act":{"session":"session-proxy","session_proven":true,"token_id":"token-1","token_name":"approver","scopes":["person","approve"]},"proven":true}`
	const architect = `{"kind":"session","id":"session-architect","owner":"alice","project":"TEST","act":{"session":"session-architect","session_proven":true},"proven":true}`
	for _, row := range []struct {
		name, actor, want string
	}{
		{"an approval that the person gave at a browser", `{"kind":"user","id":"alice"}`, `{"kind":"user","id":"alice","act":{"agent":"dispatch"}}`},
		{"an approval that an agent gave with the person's token", person, `{"kind":"user","id":"alice","act":{"agent":"dispatch"},"proven":true}`},
		{"an approval of a proven session", architect, `{"kind":"session","id":"session-architect","owner":"alice","project":"TEST","act":{"agent":"dispatch"},"proven":true}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, service, artifactID := seededChecksDocument(t, runsDocument(queueNote+"\n", firstCheck, firstWords, secondCheck, ""))
			if _, err := database.Pool.Exec(ctx, `insert into artifact_reviews (artifact_id, version, state, actor) values ($1, 1, 'approved', $2)`, artifactID, row.actor); err != nil {
				t.Fatalf("approve version 1: %v", err)
			}

			moved, err := pmdoc.Parse(runsDocument("", firstCheck, firstWords, secondCheck, "\n"+queueNote))
			if err != nil {
				t.Fatalf("parse the version's text: %v", err)
			}
			editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return moved })
			if named := namedVersionByTheAgent(t, service, artifactID, "Named by the agent"); named != 2 {
				t.Fatalf("the latest version is %d after the named version, want 2", named)
			}
			requireCarriesVersion(t, database, artifactID, 2, 1)

			for place, query := range map[string]string{
				"the review":          `select actor = $2::jsonb, actor::text from artifact_reviews where artifact_id = $1::uuid and version = 2`,
				"the event":           `select actor = $2::jsonb, actor::text from events where type = 'artifact.approved' and payload->>'artifact_id' = $1::text`,
				"the event's payload": `select payload->'actor' = $2::jsonb, payload->>'actor' from events where type = 'artifact.approved' and payload->>'artifact_id' = $1::text`,
			} {
				var same bool
				var actor string
				if err := database.Pool.QueryRow(ctx, query, artifactID, row.want).Scan(&same, &actor); err != nil {
					t.Fatalf("read the actor of %s: %v", place, err)
				}
				if !same {
					t.Errorf("%s of the carried approval names %s, want %s", place, actor, row.want)
				}
			}
		})
	}
}

const waveBlock = ":::ask{#wave urgency=\"low\" multiple=\"false\"}\nHow many regions take the first wave?\n\n- One: One region.\n- Two: Two regions.\n:::\n"

// If this test fails because it is brittle, delete it.
func TestAnAnswerToABlockAddedSinceTheApprovalCarriesIt(t *testing.T) {
	t.Parallel()
	narrow := &model.ActorAct{Session: "session-agent", TokenID: "token-1", TokenName: "planner", Scopes: []string{model.ScopePerson}}
	approving := &model.ActorAct{Session: "session-agent", TokenID: "token-1", TokenName: "architect", Scopes: []string{model.ScopePerson, model.ScopeApprove}}
	for _, test := range []struct {
		name    string
		by      string
		act     *model.ActorAct
		carries bool
	}{
		{name: "the person's own answer at a browser", by: "alice", carries: true},
		{name: "an agent's answer under an act holding approve", by: "alice", act: approving, carries: true},
		{name: "an agent's answer under an act holding the person scope alone", by: "alice", act: narrow},
		{name: "another person's answer", by: "bob"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			service, artifactID := seedIndexedShipAsk(t, "ship")
			database := service.store
			approved := latestVersionNumber(t, service, artifactID)
			approveStoredVersion(t, database, artifactID, approved, "alice")
			var approvedAt time.Time
			if err := database.Pool.QueryRow(ctx, `select created_at from artifact_reviews where artifact_id = $1`, artifactID).Scan(&approvedAt); err != nil {
				t.Fatalf("read when alice approved: %v", err)
			}

			text, err := service.Text(ctx, artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := joinedReplaceText(service, artifactID, text+"\n"+waveBlock, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}); err != nil {
				t.Fatalf("the agent's addition of the block: %v", err)
			}
			settleCurrentGeneration(t, service, artifactID)
			added := latestVersionNumber(t, service, artifactID)
			if ask := blockAskOn(t, service, artifactID, "wave"); added <= approved || ask.State != asks.StateOpen {
				t.Fatalf("the agent's addition left the document at version %d with the block's ask %s, want a version past %d and the ask open", added, ask.State, approved)
			}
			if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 1 || approvals != 0 {
				t.Fatalf("the agent's addition left reviews = %d, artifact.approved events = %d; want alice's approval alone, carried nowhere", reviews, approvals)
			}

			answerActAsk(t, service, artifactID, "wave", model.AskAnswer{User: test.by, Selected: []string{"One"}, At: approvedAt.Add(time.Second), Act: test.act})
			settleCurrentGeneration(t, service, artifactID)
			answered := latestVersionNumber(t, service, artifactID)
			if answered <= added {
				t.Fatalf("the answer left the document at version %d, want a version past %d", answered, added)
			}
			reviews, approvals := carriedReviews(t, database, artifactID)
			if !test.carries {
				if reviews != 1 || approvals != 0 {
					t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version %d carried nowhere", reviews, approvals, approved)
				}
				return
			}
			if reviews != 2 || approvals != 1 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version %d carried to version %d", reviews, approvals, approved, answered)
			}
			if reason, want := approvedReasonAt(t, service, artifactID, answered), fmt.Sprintf(carriedReasonPrefix, approved)+answerCase.change+carriedReasonEnd; reason != want {
				t.Fatalf("the review carried to version %d reads %q, want %q", answered, reason, want)
			}
		})
	}
}
