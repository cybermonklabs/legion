//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestADecisionWorkCountDoesNotKeepZeroAcrossAnEffectiveSchemaChange(t *testing.T) {
	issue := newRestoreIssue(t, "# Spec\n\n:::ask{#q-schema urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n")
	issue.answer(issue.spec, "q-schema", "The base release.")
	step := NewDecisionStep(issue.database, catchUpCommit, nil)
	if err := step.recountOwed(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if owed := step.Owed(); owed == nil || owed.Total != 0 {
		t.Fatalf("before install owed=%+v, want zero", owed)
	}
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	if err := step.recountOwed(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if owed := step.Owed(); owed == nil || owed.AnswersLeftSpec != 1 {
		t.Fatalf("after install owed=%+v, want the newly missing answered ask", owed)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestADecisionsDocumentIsNotRetiredFromANoEditJudgmentAnInstallOvertakes(t *testing.T) {
	for _, install := range []bool{false, true} {
		name := "unchanged schema"
		if install {
			name = "install after judgment"
		}
		t.Run(name, func(t *testing.T) {
			waiting := pmdoctest.BothWaitingSchema("poll")
			pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
			issue := newRestoreIssue(t, "# Spec\n\nPlain spec.\n")
			decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\nA plain introduction.\n")
			const pending = "# Decisions\n\n:::ask{#q-schema urgency=\"med\" multiple=\"false\"}\nKeep this question.\n:::\n"
			base := liveDocumentToken(t, issue.service, decisions)
			if err := joinedWrite(issue.service, func(ctx context.Context) error {
				_, err := issue.service.ReplaceText(ctx, decisions, pending, model.Actor{Kind: "user", ID: "alice"}, base)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var indexed, versionsBefore int
			if err := issue.database.Pool.QueryRow(context.Background(), `select
				(select count(*) from document_blocks where artifact_id = $1 and block_id = 'q-schema'),
				(select count(*) from artifact_versions where artifact_id = $1)`, decisions).Scan(&indexed, &versionsBefore); err != nil || indexed != 0 {
				t.Fatalf("the pending ask is indexed %d times (%v), want none", indexed, err)
			}
			installed := false
			if install {
				OnTransactionSchemaCheckForTest(func() {
					if !installed {
						installed = true
						if err := pmdoc.Install(waiting); err != nil {
							t.Errorf("install waiting asks: %v", err)
						}
					}
				})
				testcleanup.Add(t, func() { OnTransactionSchemaCheckForTest(nil) })
			}
			step := NewDecisionStep(issue.database, catchUpCommit, nil)
			step.UseDocuments(issue.service)
			pass, err := step.RestoreAndConvert(context.Background(), "", true, false)
			if err != nil || len(pass.Failed) != 0 || len(pass.Done) != 1 {
				t.Fatalf("restore=%+v error=%v", pass, err)
			}
			if install && !installed {
				t.Fatal("the no-edit migration reached no transaction schema check")
			}
			if retired := readRetired(t, issue.database, decisions); retired == install || pass.Done[0].Retired != retired {
				t.Fatalf("retired=%t result=%+v, want retired only without the install", retired, pass.Done[0])
			}
			var retired, versions, events int
			if err := issue.database.Pool.QueryRow(context.Background(), `select
				(select count(*) from artifact_retirements where artifact_id = $1),
				(select count(*) from artifact_versions where artifact_id = $1),
				(select count(*) from events where type = $2 and payload ->> 'artifact_id' = $1::text)`,
				decisions, model.DocumentRetiredEventType).Scan(&retired, &versions, &events); err != nil {
				t.Fatal(err)
			}
			wantRetired := 1
			if install {
				wantRetired = 0
			}
			if retired != wantRetired || events != wantRetired || versions != versionsBefore {
				t.Fatalf("migration stored retirements=%d events=%d versions=%d, want %d/%d/%d",
					retired, events, versions, wantRetired, wantRetired, versionsBefore)
			}
			if install {
				text, err := issue.service.Text(context.Background(), decisions)
				if err != nil || !strings.Contains(text, "Keep this question.") {
					t.Fatalf("the unretired decisions text=%q error=%v", text, err)
				}
			}
			OnTransactionSchemaCheckForTest(nil)
		})
	}
}
