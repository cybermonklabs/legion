//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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
		got, err := api.ParseSpecRootsForTest(raw)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("parseSpecRoots(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"acme-1", "ACME-1,,ACME-2", "ACME-1,", "ACME"} {
		if got, err := api.ParseSpecRootsForTest(raw); err == nil {
			t.Errorf("parseSpecRoots(%q) = %q, %v; want a refusal", raw, got, err)
		}
	}
	documents := docs.New(docs.Deps{})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	if _, err := api.NewSpecForm("ACME-1,,ACME-2", text.Origins{}, documents); err == nil {
		t.Fatalf("NewSpecForm with an empty item = %v, want a refusal", err)
	}
	form, err := api.NewSpecForm(" ACME-1 , ACME-5", text.ServerOrigins("https://dispatch.example/", nil, nil), documents)
	if err != nil || !reflect.DeepEqual(form, *api.NewSpecFormForTest(api.SpecFormFieldsForTest{Roots: []string{"ACME-1", "ACME-5"}, Origins: apitest.TestOrigins})) {
		t.Fatalf("NewSpecForm(%q) = %+v, %v; want the roots [ACME-1 ACME-5] and the address with no trailing slash", " ACME-1 , ACME-5", form, err)
	}
	deps, err := api.NewDeps(api.DepsInput{SpecForm: &form, Docs: documents})
	if err != nil || !reflect.DeepEqual(deps.SpecForm, form) {
		t.Fatalf("NewDeps with the form = %+v, %v; want that form", deps.SpecForm, err)
	}
	if deps, err := api.NewDeps(api.DepsInput{Docs: documents}); err != nil || len(api.SpecFormRootsForTest(&deps.SpecForm)) != 0 {
		t.Fatalf("NewDeps with no form = %+v, %v; want a form that names no root", deps.SpecForm, err)
	}
}

func specFormResultOf(findings []api.SpecFormFindingForTest) api.SpecFormResultForTest {
	issue, root := "ACME-2", "ACME-1"
	return *api.NewSpecFormResultForTest(api.SpecFormResultFieldsForTest{Documents: []api.SpecFormDocumentForTest{*api.NewSpecFormDocumentForTest(api.SpecFormDocumentFieldsForTest{
		Artifact:  model.Artifact{ID: "a1", IssueKey: &issue, Name: "spec.md"},
		Version:   3,
		SpecScope: *api.NewSpecScopeForTest(api.SpecScopeFieldsForTest{Scope: api.SpecScopeCoveredForTest, Root: &root}),
		Findings:  findings,
	})}})
}

func TestTheRefusalBodyHoldsAtMost500Findings(t *testing.T) {
	t.Parallel()
	findings := make([]api.SpecFormFindingForTest, 501)
	for index := range findings {
		findings[index] = api.SpecFormFindingForTest{
			Document: "spec.md", ArtifactID: "a1", Version: 3,
			Finding: specform.Finding{
				Node: fmt.Sprintf("s%d", index), Kind: specform.KindStatement, Where: "spec.md version 3",
				Rule: "sentences", Detail: "it has 3 sentences, and a statement has one or two",
			},
		}
	}
	refusal := api.SpecFormResultRefusalForTest(specFormResultOf(findings), specform.ActRequest)
	body := api.SpecFormRefusalBodyForTest(refusal, apicode.SpecForm.Name())
	if body.Code != "SPEC_FORM" || len(body.Findings) != 500 || body.FindingsTotal != 501 || body.ChangesReason != "" {
		t.Fatalf("body = code %q, %d findings, total %d, changes_reason %q; want SPEC_FORM, 500, 501 and none",
			body.Code, len(body.Findings), body.FindingsTotal, body.ChangesReason)
	}
	if body.Findings[499].Node != "s499" {
		t.Fatalf("the last finding the body holds is %q, want s499, the 500th", body.Findings[499].Node)
	}
	approval := api.SpecFormResultRefusalForTest(specFormResultOf(findings[:1]), specform.ActApproval)
	approvalBody := api.SpecFormRefusalBodyForTest(approval, apicode.SpecForm.Name())
	if approvalBody.ChangesReason != "Dispatch refused my approval, because 1 text breaks the form of The Spec.\n"+
		"- statement s0 in spec.md version 3: it has 3 sentences, and a statement has one or two.\n"+
		"Fix each text, then request approval again." {
		t.Fatalf("approval body = changes_reason %q", approvalBody.ChangesReason)
	}
}

func TestAnArrivalIsReadFromTheParentsAsTheyWereAtEachMove(t *testing.T) {
	t.Parallel()
	base := api.ParentHistoryForTest{
		"R": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 1, Parent: ""})}, "O": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 2, Parent: ""})}, "L1": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 3, Parent: "R"})}, "L2": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 4, Parent: "R"})}, "R2": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 5, Parent: "L1"})}, "P": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 6, Parent: "O"})},
	}
	with := func(changes api.ParentHistoryForTest) api.ParentHistoryForTest {
		history := api.ParentHistoryForTest{}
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
		history api.ParentHistoryForTest
		issue   string
		event   int64
		arrived bool
	}{
		{"made under the root", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 10, Parent: "L1"})}}), "I", 0, false},
		{"moved in once", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 10, Parent: "O"}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 20, Parent: "L1"})}}), "I", 20, true},
		{"moved inside the root after it moved in", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 10, Parent: "O"}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 20, Parent: "L1"}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 30, Parent: "L2"})}}), "I", 20, true},
		{"moved out and in again", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 10, Parent: "L1"}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 20, Parent: "O"}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 30, Parent: "L2"})}}), "I", 30, true},
		{"a parent moved in with it", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 10, Parent: "P"})}, "P": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 6, Parent: "O"}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 20, Parent: "L1"})}}), "I", 20, true},
		{"a parent moved inside the root", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 10, Parent: "P"})}, "P": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 6, Parent: "L1"}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 20, Parent: "L2"})}}), "I", 0, false},
		{"a parent moved in before the issue was made", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 30, Parent: "P"})}, "P": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 6, Parent: "O"}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 20, Parent: "L1"})}}), "I", 20, true},
		{"the root itself moved", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 10, Parent: "L1"})}, "R": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 1, Parent: ""}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 20, Parent: "O"})}}), "I", 0, false},
		{"moved from the root under it to a level of the root", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 10, Parent: "R2"}), *api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 20, Parent: "L2"})}}), "I", 20, true},
		{"the events put it under no root", with(api.ParentHistoryForTest{"I": {*api.NewParentChangeForTest(api.ParentChangeFieldsForTest{Event: 10, Parent: "O"})}}), "I", 0, false},
	} {
		if event, arrived := api.ParentHistoryArrivalForTest(c.history, c.issue, "R", []string{"R", "R2"}); event != c.event || arrived != c.arrived {
			t.Errorf("%s: arrival = %d, %t; want %d, %t", c.name, event, arrived, c.event, c.arrived)
		}
	}
}
