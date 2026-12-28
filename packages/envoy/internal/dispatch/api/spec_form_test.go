package api

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
		got, err := parseSpecRoots(raw)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("parseSpecRoots(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"acme-1", "ACME-1,,ACME-2", "ACME-1,", "ACME"} {
		if got, err := parseSpecRoots(raw); err == nil {
			t.Errorf("parseSpecRoots(%q) = %q, %v; want a refusal", raw, got, err)
		}
	}
	documents := docs.New(docs.Deps{})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	if _, err := NewSpecForm("ACME-1,,ACME-2", text.Origins{}, documents); err == nil {
		t.Fatalf("NewSpecForm with an empty item = %v, want a refusal", err)
	}
	form, err := NewSpecForm(" ACME-1 , ACME-5", text.ServerOrigins("https://dispatch.example/", nil, nil), documents)
	if err != nil || !reflect.DeepEqual(form, SpecForm{roots: []string{"ACME-1", "ACME-5"}, origins: testOrigins}) {
		t.Fatalf("NewSpecForm(%q) = %+v, %v; want the roots [ACME-1 ACME-5] and the address with no trailing slash", " ACME-1 , ACME-5", form, err)
	}
	deps, err := NewDeps(DepsInput{Docs: documents, DocumentsDepsInput: DocumentsDepsInput{SpecForm: &form}})
	if err != nil || !reflect.DeepEqual(deps.SpecForm, form) {
		t.Fatalf("NewDeps with the form = %+v, %v; want that form", deps.SpecForm, err)
	}
	if deps, err := NewDeps(DepsInput{Docs: documents}); err != nil || len(deps.SpecForm.roots) != 0 {
		t.Fatalf("NewDeps with no form = %+v, %v; want a form that names no root", deps.SpecForm, err)
	}
}

func specFormOn(t testing.TB, specRoots string, origins text.Origins, documents docs.API) *SpecForm {
	t.Helper()
	form, err := NewSpecForm(specRoots, origins, documents)
	if err != nil {
		t.Fatalf("build the form of The Spec from %q: %v", specRoots, err)
	}
	return &form
}

const formFindingArtifactID = "ca24f538-8c7e-4185-9936-a92b52c92959"

func specFormResultOf(findings []specFormFinding) specFormResult {
	issue, root := "ACME-2", "ACME-1"
	return specFormResult{documents: []specFormDocument{{
		artifact:  model.Artifact{ID: formFindingArtifactID, IssueKey: &issue, Name: "spec.md"},
		version:   3,
		specScope: specScope{scope: specScopeCovered, root: &root},
		findings:  findings,
	}}}
}

func TestTheRefusalBodyHoldsAtMost500Findings(t *testing.T) {
	t.Parallel()
	findings := make([]specFormFinding, 501)
	for index := range findings {
		findings[index] = specFormFinding{
			Document: "spec.md", ArtifactID: formFindingArtifactID, Version: 3,
			Finding: specform.Finding{
				Node: fmt.Sprintf("s%d", index), Kind: specform.KindStatement, Where: "spec.md version 3",
				Rule: "sentences", Detail: "it has 3 sentences, and a statement has one or two",
			},
		}
	}
	refusal := specFormResultOf(findings).refusal(specform.ActRequest)
	body := refusal.body(apicode.SpecForm.Name())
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
	approval := specFormResultOf(findings[:1]).refusal(specform.ActApproval)
	approvalBody := approval.body(apicode.SpecForm.Name())
	if approvalBody.ChangesReason != "Dispatch refused my approval, because 1 text breaks the form of The Spec.\n"+
		"- statement s0 in spec.md version 3: it has 3 sentences, and a statement has one or two.\n"+
		"Fix each text, then request approval again." {
		t.Fatalf("approval body = changes_reason %q", approvalBody.ChangesReason)
	}
}

func TestAnArrivalIsReadFromTheParentsAsTheyWereAtEachMove(t *testing.T) {
	t.Parallel()
	base := parentHistory{
		"R": {{1, ""}}, "O": {{2, ""}}, "L1": {{3, "R"}}, "L2": {{4, "R"}}, "R2": {{5, "L1"}}, "P": {{6, "O"}},
	}
	with := func(changes parentHistory) parentHistory {
		history := parentHistory{}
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
		history parentHistory
		issue   string
		event   int64
		arrived bool
	}{
		{"made under the root", with(parentHistory{"I": {{10, "L1"}}}), "I", 0, false},
		{"moved in once", with(parentHistory{"I": {{10, "O"}, {20, "L1"}}}), "I", 20, true},
		{"moved inside the root after it moved in", with(parentHistory{"I": {{10, "O"}, {20, "L1"}, {30, "L2"}}}), "I", 20, true},
		{"moved out and in again", with(parentHistory{"I": {{10, "L1"}, {20, "O"}, {30, "L2"}}}), "I", 30, true},
		{"a parent moved in with it", with(parentHistory{"I": {{10, "P"}}, "P": {{6, "O"}, {20, "L1"}}}), "I", 20, true},
		{"a parent moved inside the root", with(parentHistory{"I": {{10, "P"}}, "P": {{6, "L1"}, {20, "L2"}}}), "I", 0, false},
		{"a parent moved in before the issue was made", with(parentHistory{"I": {{30, "P"}}, "P": {{6, "O"}, {20, "L1"}}}), "I", 20, true},
		{"the root itself moved", with(parentHistory{"I": {{10, "L1"}}, "R": {{1, ""}, {20, "O"}}}), "I", 0, false},
		{"moved from the root under it to a level of the root", with(parentHistory{"I": {{10, "R2"}, {20, "L2"}}}), "I", 20, true},
		{"the events put it under no root", with(parentHistory{"I": {{10, "O"}}}), "I", 0, false},
	} {
		if event, arrived := c.history.arrival(c.issue, "R", []string{"R", "R2"}); event != c.event || arrived != c.arrived {
			t.Errorf("%s: arrival = %d, %t; want %d, %t", c.name, event, arrived, c.event, c.arrived)
		}
	}
}
