package docs

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const crShipBlock = ":::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip on&#13;Monday?\n\n- Yes: Mon&#13;day.\n- Not&#13;yet: Later.\n:::\n"

func storeRawCRs(t *testing.T, service *Service, document string, ask asks.Ask) asks.Ask {
	t.Helper()
	question := "Ship on\rMonday?"
	options, err := json.Marshal([]model.AskOption{{Label: "Yes", Description: "Mon\rday."}, {Label: "Not\ryet", Description: "Later."}})
	if err != nil {
		t.Fatalf("encode the options with raw CRs: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `update asks set question = $2, options = $3 where id = $1`,
		ask.ID, question, options); err != nil {
		t.Fatalf("store the ask's row with raw CRs: %v", err)
	}
	stored := blockAskOn(t, service, document, "ship")
	if stored.Question != question || len(stored.Options) != 2 || stored.Options[0].Description != "Mon\rday." || stored.Options[1].Label != "Not\ryet" {
		t.Fatalf("the ask's row reads %q %#v, want the raw CRs it was given", stored.Question, stored.Options)
	}
	return stored
}

func versionAgreesWithItsRow(t *testing.T, service *Service, document string, row asks.Ask) bool {
	t.Helper()
	tree, err := pmdoc.Parse(latestVersionMarkdown(t, service, document))
	if err != nil {
		t.Fatalf("parse the latest version: %v", err)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin reading the ask's node: %v", err)
	}
	defer tx.Rollback(ctx)
	answers, err := askNodeAnswers(ctx, tx, []string{row.ID})
	if err != nil {
		t.Fatalf("read the ask's node: %v", err)
	}
	return askAgreesWithItsNode(firstAsk(tree), row, onItsNode(row, answers))
}

// If this test fails because it is brittle, delete it.
func TestAnAskRowHoldingARawCRStillAsksWhatItsBlockAsks(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	for _, closing := range []string{"open", "answered", "resolved"} {
		t.Run(closing, func(t *testing.T) {
			service, original := newTestServiceTo(t, logger)
			service.settle = time.Hour
			seedServiceText(t, service, original, "Context\n\n"+crShipBlock)
			settleCurrentGeneration(t, service, original)
			source := storeRawCRs(t, service, original, blockAskOn(t, service, original, "ship"))
			if closing != "open" {
				answer, _ := decidedShip(closing)
				if err := closeSource(context.Background(), service, original, "ship", source, answer, nil); err != nil {
					t.Fatal(err)
				}
			}
			settleCurrentGeneration(t, service, original)

			row := blockAskOn(t, service, original, "ship")
			if row.State != closing {
				t.Fatalf("the ask reads %s after its document's settlement, want %s", row.State, closing)
			}
			if edits := askEditsOf(t, service, source.ID); edits != 0 {
				t.Fatalf("the %s ask has %d ask.edited events after its document's settlement, want none", closing, edits)
			}
			if line := logs.Lines(source.ID); strings.Contains(line, "a decided ask's wording back") {
				t.Fatalf("the settlement logged %q, want no line writing the wording the block asks back into it", line)
			}
			if closing != "open" && !versionAgreesWithItsRow(t, service, original, row) {
				t.Fatalf("the %s ask's block in the latest version disagrees with its row:\n%s", closing, latestVersionMarkdown(t, service, original))
			}
		})
	}
}
