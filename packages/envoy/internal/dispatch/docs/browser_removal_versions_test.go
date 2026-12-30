package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAPersonsUnsettledBrowserDeletionOfAnAnsweredAskStaysThroughAnAgentsVersion(t *testing.T) {
	t.Parallel()
	const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	agent := model.Actor{Kind: "session", ID: "session-unsettled-removal"}
	for _, test := range []struct {
		name    string
		version func(t *testing.T, issue *specIssue)
	}{
		{"an agent's upload", func(t *testing.T, issue *specIssue) {
			issue.write(issue.spec, strings.Replace(head, "holds the corpus", "holds the whole corpus", 1), agent,
				func(ctx context.Context) context.Context { return ctx })
		}},
		{"a snapshot of the room in an agent's name", func(t *testing.T, issue *specIssue) {
			if err := joinedWrite(issue.service, func(ctx context.Context) error {
				written, err := issue.service.SnapshotVersion(ctx, issue.spec, agent)
				if err != nil {
					return err
				}
				tx, _ := txFromContext(ctx)
				return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
			}); err != nil {
				t.Fatalf("snapshot the spec: %v", err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := newSpecIssue(t, head+specAskBlock("q-own", "Which store holds the corpus?"))
			before := latestVersionNumber(t, issue.service, issue.spec)
			ask := issue.answer(issue.spec, "q-own", "The database we run.")
			alice := model.Actor{Kind: "user", ID: "alice"}
			browserReplaceText(t, issue.service, issue.spec, head, alice)
			test.version(t, issue)
			if written := latestVersionNumber(t, issue.service, issue.spec); written != before+1 {
				t.Fatalf("the spec stands at version %d after %d, want the agent's write the one version after it", written, before)
			}
			if spec := issue.latest(issue.spec); strings.Contains(spec, "#q-own ") {
				t.Fatalf("the agent's version holds q-own, which alice's browser deleted:\n%s", spec)
			}

			if held := heldRemovalsOf(t, issue.database, ask); len(held) != 1 || !held[0].Asserted || held[0].ToID != "alice" {
				t.Errorf("the ask %s holds the removals %+v, want one asserted to alice: her browser deleted its block", ask, held)
			}
		})
	}
}
