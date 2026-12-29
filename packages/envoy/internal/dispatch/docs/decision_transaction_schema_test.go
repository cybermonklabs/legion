package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	issue := newRestoreIssue(t, "# Spec\n\nPlain spec.\n")
	decisions := issue.document("decisions-md", "decisions.md", false, "decisions", "# Decisions\n\n:::ask{#q-schema urgency=\"med\" multiple=\"false\"}\nKeep this question.\n:::\n")
	installed := false
	OnTransactionSchemaCheckForTest(func() {
		if !installed {
			installed = true
			if err := pmdoc.Install(waiting); err != nil {
				t.Errorf("install waiting asks: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { OnTransactionSchemaCheckForTest(nil) })
	step := NewDecisionStep(issue.database, catchUpCommit, nil)
	step.UseDocuments(issue.service)
	pass, err := step.RestoreAndConvert(context.Background(), "", true, false)
	if err != nil || len(pass.Failed) != 0 {
		t.Fatalf("restore=%+v error=%v", pass, err)
	}
	if !installed {
		t.Fatal("the no-edit migration reached no transaction schema check")
	}
	if readRetired(t, issue.database, decisions) {
		t.Fatal("a no-edit judgment under the old schema retired a document holding a waiting ask")
	}
}
