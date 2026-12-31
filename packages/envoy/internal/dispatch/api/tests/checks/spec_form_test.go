//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestParseSpecRoots(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string][]string{
		" ACME-1, ACME-7 ": {"ACME-1", "ACME-7"},
		"ACME-1,ACME-1":    {"ACME-1"},
		"":                 nil,
		"   ":              nil,
	} {
		got, err := apiMoveDocuments.ParseSpecRootsForTest(raw)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("parseSpecRoots(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"acme-1", "ACME-1,,ACME-2", "ACME-1,", "ACME"} {
		if got, err := apiMoveDocuments.ParseSpecRootsForTest(raw); err == nil {
			t.Errorf("parseSpecRoots(%q) = %q, %v; want a refusal", raw, got, err)
		}
	}
	documents := docs.New(docs.Deps{})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	if _, err := apiMoveDocuments.NewSpecForm("ACME-1,,ACME-2", text.Origins{}, documents); err == nil {
		t.Fatalf("NewSpecForm with an empty item = %v, want a refusal", err)
	}
	form, err := apiMoveDocuments.NewSpecForm(" ACME-1 , ACME-5", text.ServerOrigins("https://dispatch.example/", nil, nil), documents)
	if err != nil || !reflect.DeepEqual(form, *core.NewSpecFormForTest(core.SpecFormFieldsForTest{Roots: []string{"ACME-1", "ACME-5"}, Origins: apitest.TestOrigins})) {
		t.Fatalf("NewSpecForm(%q) = %+v, %v; want the roots [ACME-1 ACME-5] and the address with no trailing slash", " ACME-1 , ACME-5", form, err)
	}
	deps, err := api.NewDeps(api.DepsInput{SpecForm: &form, Docs: documents})
	if err != nil || !reflect.DeepEqual(deps.SpecForm, form) {
		t.Fatalf("NewDeps with the form = %+v, %v; want that form", deps.SpecForm, err)
	}
	if deps, err := api.NewDeps(api.DepsInput{Docs: documents}); err != nil || len(core.SpecFormRootsForTest(&deps.SpecForm)) != 0 {
		t.Fatalf("NewDeps with no form = %+v, %v; want a form that names no root", deps.SpecForm, err)
	}
}

const formFindingArtifactID = "ca24f538-8c7e-4185-9936-a92b52c92959"

func specFormResultOf(findings []core.SpecFormFindingForTest) core.SpecFormResultForTest {
	issue, root := "ACME-2", "ACME-1"
	return *core.NewSpecFormResultForTest(core.SpecFormResultFieldsForTest{Documents: []core.SpecFormDocumentForTest{*core.NewSpecFormDocumentForTest(core.SpecFormDocumentFieldsForTest{
		Artifact:  model.Artifact{ID: formFindingArtifactID, IssueKey: &issue, Name: "spec.md"},
		Version:   3,
		SpecScope: *core.NewSpecScopeForTest(core.SpecScopeFieldsForTest{Scope: core.SpecScopeCoveredForTest, Root: &root}),
		Findings:  findings,
	})}})
}

func TestTheRefusalBodyHoldsAtMost500Findings(t *testing.T) {
	t.Parallel()
	findings := make([]core.SpecFormFindingForTest, 501)
	for index := range findings {
		findings[index] = core.SpecFormFindingForTest{
			Document: "spec.md", ArtifactID: formFindingArtifactID, Version: 3,
			Finding: specform.Finding{
				Node: fmt.Sprintf("s%d", index), Kind: specform.KindStatement, Where: "spec.md version 3",
				Rule: "sentences", Detail: "it has 3 sentences, and a statement has one or two",
			},
		}
	}
	refusal := core.SpecFormResultRefusalForTest(specFormResultOf(findings), specform.ActRequest)
	body := core.SpecFormRefusalBodyForTest(refusal, apicode.SpecForm.Name())
	if body.Code != "SPEC_FORM" || len(body.Findings) != 500 || body.FindingsTotal != 501 || body.ChangesReason != "" {
		t.Fatalf("body = code %q, %d findings, total %d, changes_reason %q; want SPEC_FORM, 500, 501 and none",
			body.Code, len(body.Findings), body.FindingsTotal, body.ChangesReason)
	}
	const command = "dispatch spec-form --issue ACME-2 --artifact ca24f538-8c7e-4185-9936-a92b52c92959 --version 3"
	if !strings.Contains(body.Error, command+" lists the first 500 of them.") {
		t.Fatalf("refusal does not point to %q: %s", command, body.Error)
	}
	if body.Findings[499].Node != "s499" {
		t.Fatalf("the last finding the body holds is %q, want s499, the 500th", body.Findings[499].Node)
	}
	approval := core.SpecFormResultRefusalForTest(specFormResultOf(findings[:1]), specform.ActApproval)
	approvalBody := core.SpecFormRefusalBodyForTest(approval, apicode.SpecForm.Name())
	if approvalBody.ChangesReason != "Dispatch refused my approval, because 1 text breaks the form of The Spec.\n"+
		"- statement s0 in spec.md version 3: it has 3 sentences, and a statement has one or two.\n"+
		"Fix each text, then request approval again." {
		t.Fatalf("approval body = changes_reason %q", approvalBody.ChangesReason)
	}
}

func TestAnArrivalIsReadFromTheParentsAsTheyWereAtEachMove(t *testing.T) {
	t.Parallel()
	base := core.ParentHistoryForTest{
		"R": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 1, Parent: ""})}, "O": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 2, Parent: ""})}, "L1": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 3, Parent: "R"})}, "L2": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 4, Parent: "R"})}, "R2": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 5, Parent: "L1"})}, "P": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 6, Parent: "O"})},
	}
	with := func(changes core.ParentHistoryForTest) core.ParentHistoryForTest {
		history := core.ParentHistoryForTest{}
		for key, list := range base {
			history[key] = list
		}
		for key, list := range changes {
			history[key] = list
		}
		return history
	}
	for _, c := range []struct {
		name    string
		history core.ParentHistoryForTest
		issue   string
		event   int64
		arrived bool
	}{
		{"made under the root", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "L1"})}}), "I", 0, false},
		{"moved in once", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "O"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 20, Parent: "L1"})}}), "I", 20, true},
		{"moved inside the root after it moved in", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "O"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 20, Parent: "L1"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 30, Parent: "L2"})}}), "I", 20, true},
		{"moved out and in again", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "L1"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 20, Parent: "O"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 30, Parent: "L2"})}}), "I", 30, true},
		{"a parent moved in with it", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "P"})}, "P": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 6, Parent: "O"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 20, Parent: "L1"})}}), "I", 20, true},
		{"a parent moved inside the root", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "P"})}, "P": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 6, Parent: "L1"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 20, Parent: "L2"})}}), "I", 0, false},
		{"a parent moved in before the issue was made", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 30, Parent: "P"})}, "P": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 6, Parent: "O"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 20, Parent: "L1"})}}), "I", 20, true},
		{"the root itself moved", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "L1"})}, "R": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 1, Parent: ""}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 20, Parent: "O"})}}), "I", 0, false},
		{"moved from the root under it to a level of the root", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "R2"}), *core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 20, Parent: "L2"})}}), "I", 20, true},
		{"the events put it under no root", with(core.ParentHistoryForTest{"I": {*core.NewParentChangeForTest(core.ParentChangeFieldsForTest{Event: 10, Parent: "O"})}}), "I", 0, false},
	} {
		if event, arrived := core.ParentHistoryArrivalForTest(c.history, c.issue, "R", []string{"R", "R2"}); event != c.event || arrived != c.arrived {
			t.Errorf("%s: arrival = %d, %t; want %d, %t", c.name, event, arrived, c.event, c.arrived)
		}
	}
}
