package main

import (
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// formsRowTargets is the targets.json of the dry pass's rows: an issue of documents and a project
// of files, a document and a file.
var formsRowTargets = issueReadsTargets{
	Issues: map[string]seededIssue{"PRJA-1": {Project: "PRJA"}},
	Artifacts: map[string]seededArtifact{
		"doc-1":  {ID: "00000000-0000-4000-8000-000000000001", OwnerKind: "issue", Owner: "PRJA-1", Slug: "doc-1", Filename: "doc-1.md", Newest: 3, Kind: "doc"},
		"file-2": {ID: "00000000-0000-4000-8000-000000000002", OwnerKind: "project", Owner: "PRJA", Slug: "file-2", Filename: "file-2.pdf", Newest: 2, Kind: "file"},
	},
}

// formsVariant is the variant name of issueReadVariants as the rates build makes it, with the one
// target given.
func formsVariant(t *testing.T, name string, target readTarget) workloadVariant {
	t.Helper()
	for _, s := range issueReadVariants {
		if s.name == name {
			v := variantOf(s, map[readTarget]float64{target: 1}, 10, 86400)
			return v
		}
	}
	t.Fatalf("issueReadVariants holds no %s", name)
	return workloadVariant{}
}

// TestTheFormChoiceTakesTheSlowestMeasuredForm holds the dry pass's choice of P10 (the architect's
// decision dispatch://INFRA-7290/comment/07a8867a-c014-4511-bdea-c13e1398d7e7) to the committed
// fixture times of forms-lines.log, each candidate form of each target measured by the median of
// its five lines: a target whose documents make include=text,blocks at 20 the slowest takes it; a
// project of files whose plain page of 200 is the slowest takes that; a tie takes the first form
// in P10's order; a form refused in the dry pass (a status other than 200, or 400
// QUERY_KEY_UNKNOWN for a spelling the route does not take) is never chosen, though it measured
// slowest, and fails the pass. And each candidate is spelled for its route and version:
// include=blocks, never blocks=, on the v2 version read, and blocks=true, never include=, on the
// v1 version and text reads.
func TestTheFormChoiceTakesTheSlowestMeasuredForm(t *testing.T) {
	misspelled := formsVariant(t, "v2-artifact-version", readTarget{Artifact: "file-2", Number: 1})
	misspelled.Forms = []string{"", "blocks=true"}
	// forms-lines.log measured the lists' six page forms and the version read's three; the forms the
	// lists and the version read took after it was captured have no line there.
	issueList := formsVariant(t, "v2-issue-artifacts", readTarget{OwnerKind: "issue", Owner: "PRJA-1"})
	projectList := formsVariant(t, "v2-project-artifacts", readTarget{OwnerKind: "project", Owner: "PRJA"})
	version := formsVariant(t, "v2-artifact-version", readTarget{Artifact: "file-2", Number: 2})
	unmeasured := []string{"include_deleted=true", "include=blocks&task-identities=true"}
	for _, v := range []*workloadVariant{&issueList, &projectList, &version} {
		v.Forms = slices.DeleteFunc(slices.Clone(v.Forms), func(form string) bool { return slices.Contains(unmeasured, form) })
	}
	w := issueReadsWorkload{Variants: []workloadVariant{
		issueList,
		projectList,
		formsVariant(t, "v2-artifact", readTarget{Artifact: "doc-1"}),
		version,
		misspelled,
		// A variant whose query the log kept is no hidden query, and the pass measures none of it.
		formsVariant(t, "v1-issue-summary", readTarget{Issue: "PRJA-1"}),
	}}
	probes, err := planFormProbes(w, formsRowTargets, formsAgentPrefix, func(workloadVariant, readTarget) (string, error) {
		return "", errors.New("no form of these rows reads at a cut")
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(probes) != 21 {
		t.Fatalf("%d probes, want 21: 6, 6, 4, 3 and 2 forms", len(probes))
	}
	// The client's answer of the misspelled form names its code; the line names its status alone.
	probes[20].code = "QUERY_KEY_UNKNOWN"
	lines, err := readAccessLines(filepath.Join(issueReadsFixtures, "forms-lines.log"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := chooseForms(probes, lines)
	if err != nil {
		t.Fatal(err)
	}
	chosen := map[string]string{}
	for _, c := range result.Choices {
		chosen[c.Variant+" "+targetText(c.Target)] = c.Query
	}
	for _, row := range []struct {
		name, variant string
		target        readTarget
		want          string
		medians       []int
	}{
		{"documents make include=text,blocks at 20 the slowest", "v2-issue-artifacts", readTarget{OwnerKind: "issue", Owner: "PRJA-1"}, "include=text,blocks&limit=20", []int{3, 8, 7, 20, 15, 40}},
		{"files make the plain page of 200 the slowest", "v2-project-artifacts", readTarget{OwnerKind: "project", Owner: "PRJA"}, "limit=200", []int{3, 30, 4, 6, 6, 7}},
		{"a tie takes the first form in P10's order", "v2-artifact", readTarget{Artifact: "doc-1"}, "include=text", []int{5, 9, 9, 9}},
		{"a refused form is never chosen though it measured slowest", "v2-artifact-version", readTarget{Artifact: "file-2", Number: 2}, "download=true", []int{4, 50, 12}},
		{"a spelling the route does not take is never chosen", "v2-artifact-version", readTarget{Artifact: "file-2", Number: 1}, "", []int{4, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := row.variant + " " + targetText(row.target)
			got, ok := chosen[key]
			if !ok || got != row.want {
				t.Errorf("chosen %q (%t), want %q", got, ok, row.want)
			}
			for _, target := range result.Targets {
				if target.Variant != row.variant || target.Target != row.target {
					continue
				}
				var medians []int
				for _, m := range target.Forms {
					medians = append(medians, m.MedianMs)
				}
				if !slices.Equal(medians, row.medians) {
					t.Errorf("medians %v, want %v", medians, row.medians)
				}
			}
		})
	}
	t.Run("a refused form fails the pass", func(t *testing.T) {
		want := []string{
			`v2-artifact-version {"artifact":"file-2","number":2} ?include=blocks: answered 400`,
			`v2-artifact-version {"artifact":"file-2","number":1} ?blocks=true: answered 400 QUERY_KEY_UNKNOWN`,
		}
		if !slices.Equal(result.Refused, want) {
			t.Errorf("refused %q, want %q", result.Refused, want)
		}
	})
	t.Run("a form with fewer lines than its measured reads is refused", func(t *testing.T) {
		short, err := chooseForms(probes[:6], lines[:29])
		if err != nil {
			t.Fatal(err)
		}
		if len(short.Refused) != 1 || !strings.Contains(short.Refused[0], "4 access lines of 5 measured reads") {
			t.Fatalf("refused %q, want the sixth form's 4 lines named", short.Refused)
		}
		if len(short.Choices) != 1 || short.Choices[0].Query != "include=text&limit=20" {
			t.Errorf("choices %+v, want the slowest form of five lines, include=text&limit=20", short.Choices)
		}
	})
	t.Run("each candidate is spelled for its route and version", func(t *testing.T) {
		for _, s := range issueReadVariants {
			for _, form := range s.forms {
				values, err := url.ParseQuery(strings.ReplaceAll(form, cutPlaceholder, "cut"))
				if err != nil {
					t.Fatalf("%s: form %q: %v", s.name, form, err)
				}
				v2 := strings.HasPrefix(s.route, "/api/v2/")
				if v2 && values.Has("blocks") {
					t.Errorf("%s: form %q spells blocks=, which /api/v2 refuses (400 QUERY_KEY_UNKNOWN); its member is include=blocks", s.name, form)
				}
				if !v2 && values.Has("include") {
					t.Errorf("%s: form %q spells include=, which no /api/v1 route of R1 takes", s.name, form)
				}
			}
			switch {
			case s.route == "/api/v2/artifacts/{id}/versions/{number}":
				if !slices.Contains(s.forms, "include=blocks") {
					t.Errorf("%s: forms %q hold no include=blocks", s.name, s.forms)
				}
			case strings.HasPrefix(s.route, "/api/v1/") && (strings.HasSuffix(s.route, "/versions/{number}") || strings.HasSuffix(s.route, "/text")):
				if !slices.Contains(s.forms, "blocks=true") {
					t.Errorf("%s: forms %q hold no blocks=true", s.name, s.forms)
				}
			}
		}
	})
}
