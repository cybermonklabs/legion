package docs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestAVersionWrittenBeforeTheCatchUpKeepsTheAnswerTheReleaseBeforeWroteIntoTheRow(t *testing.T) {
	t.Parallel()
	words := "Ship it on Monday."
	answer := model.AskAnswer{User: "bob", Selected: []string{"Yes"}, Text: &words, At: time.Date(2026, 11, 20, 9, 0, 0, 123456000, time.UTC)}
	changed := model.AskAnswer{User: "alice", Selected: []string{"No"}, At: time.Date(2026, 11, 20, 8, 30, 0, 0, time.UTC)}
	for name, test := range map[string]struct {
		behind func(t *testing.T, service *Service, askID string)
		node   *model.AskAnswer
	}{
		"the release before made it: its row names no node and no tuple states its answer": {behind: func(t *testing.T, service *Service, askID string) {
			ctx := context.Background()
			if _, err := service.store.Pool.Exec(ctx, `update asks set node_kind = null, node_address = null where id = $1`, askID); err != nil {
				t.Fatalf("leave the ask's row naming no node: %v", err)
			}
			if _, err := service.store.Pool.Exec(ctx, `delete from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = any($2)`, askID, askrows.AnswerKinds()); err != nil {
				t.Fatalf("take the answer's tuples off the ask's node: %v", err)
			}
		}},
		"this build opened it: its node holds no answer state": {behind: func(*testing.T, *Service, string) {}},
		"the backfill stated it open on its node": {behind: func(t *testing.T, service *Service, askID string) {
			change := asks.Recorded(asks.StateOpen, nil, nil)
			change.Who, change.At = model.Actor{Kind: "user", ID: "seed"}, time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
			settleAskOnItsNode(t, service, askID, change)
		}},
		"this build answered it, and the release before changed the answer in its row alone": {behind: func(t *testing.T, service *Service, askID string) {
			answerAskOnItsNode(t, service, askID, changed)
		}, node: &changed},
	} {
		t.Run(name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			ctx := context.Background()
			seedServiceText(t, service, artifactID, "Context\n\n"+shipBlock)
			settleCurrentGeneration(t, service, artifactID)
			ask := blockAskOn(t, service, artifactID, "ship")
			facts.LetRowsDiffer(t, service.store.Pool)
			test.behind(t, service, ask.ID)

			stored, err := json.Marshal(answer)
			if err != nil {
				t.Fatalf("encode the row's answer: %v", err)
			}
			if _, err := service.store.Pool.Exec(ctx, `update asks set state = 'answered', answer = $2 where id = $1`, ask.ID, stored); err != nil {
				t.Fatalf("answer the ask's row alone, as the release before writes it: %v", err)
			}
			answered := ask
			answered.State, answered.Answer = asks.StateAnswered, &answer
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				setEarlierReleasesAskAttributes(firstAsk(tree), answered)
				return tree
			})
			editLiveTree(t, service, artifactID, replaceRun("Context", "Context, revisited"))
			settleCurrentGeneration(t, service, artifactID)

			markdown := latestVersionMarkdown(t, service, artifactID)
			tree, err := pmdoc.ParseRendering(markdown)
			if err != nil {
				t.Fatalf("parse the latest version: %v\n%s", err, markdown)
			}
			if !strings.Contains(markdown, "Context, revisited") {
				t.Fatalf("the latest version does not hold the change of prose:\n%s", markdown)
			}
			ship, _ := askNodes(tree)
			want := pmdoc.BlockValues{"state": asks.StateAnswered, "answered_by": "bob", "answered_at": asks.AnsweredAtValue(answer.At)}
			for _, name := range pmdoc.ServerAttributesInMarkdown(ship["ship"].Type) {
				if got, held := ship["ship"].Attrs.Block[name]; got != want[name] || held != (want[name] != nil) {
					t.Errorf("the latest version's opener of ship holds %s=%v (held %t), want %v, the row's:\n%s", name, got, held, want[name], markdown)
				}
			}

			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the node's read: %v", err)
			}
			defer tx.Rollback(ctx)
			nodes, err := askNodeAnswers(ctx, tx, []string{ask.ID})
			if err != nil {
				t.Fatalf("read the ask's node: %v", err)
			}
			switch held, want := nodes[ask.ID], test.node; {
			case want == nil && held.State == asks.StateAnswered:
				t.Errorf("the ask's node holds it answered by %q after the write, want it as the window left it, for the catch-up to state", held.AnsweredBy)
			case want != nil && (held.State != asks.StateAnswered || held.AnsweredBy != want.User || held.AnsweredAt == nil || !held.AnsweredAt.Equal(want.At)):
				t.Errorf("the ask's node holds it %s by %q at %v after the write, want it as the window left it, answered by %q at %s, for the catch-up to state",
					held.State, held.AnsweredBy, held.AnsweredAt, want.User, want.At)
			}
		})
	}
}
