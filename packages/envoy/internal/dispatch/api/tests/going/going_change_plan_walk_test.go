//go:build testhooks

package going_test

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var (
	routeWords = regexp.MustCompile("(?i)artifact|\\bids?\\b|\\bops\\b|anchored|\\bbatch\\b|\\bcaller\\b|\\bactor\\b|[`{}_]")
	headWords  = regexp.MustCompile("(?i)artifact|\\bops\\b|\\bbatch\\b|\\bcaller\\b|\\bactor\\b|\\bbearer\\b|[`{}_]")
)

func writesWalked(t *testing.T) []goingapi.Operation {
	t.Helper()
	catalogue := realCatalogue(t)
	var walked []goingapi.Operation
	for _, operation := range catalogue.Operations() {
		if operation.Writes() {
			walked = append(walked, operation)
		}
	}
	if len(walked) == 0 {
		t.Fatal("the walk read no write of the catalogue")
	}
	return walked
}

func argumentNames(asked []changeplan.AskedForTest) []string {
	var names []string
	for _, one := range asked {
		name := one.Argument
		for _, prefix := range []string{"path:", "value:", "query:"} {
			name = strings.TrimPrefix(name, prefix)
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func TestEveryQuestionOfEveryWriteAsksInAPersonsWords(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	for _, operation := range writesWalked(t) {
		if operation.Kept != "" {
			continue
		}
		says := strings.ToLower(operation.Says())
		walk := changeplan.QuestionsForTest(catalogue, operation)
		for _, asked := range walk {
			question := asked.Question
			switch {
			case routeWords.MatchString(question):
				t.Errorf("%s, missing %s, asks %q, which holds %q", operation.Name, asked.Argument, question, routeWords.FindString(question))
			case says != "" && strings.Contains(strings.ToLower(question), says):
				t.Errorf("%s, missing %s, asks %q, which holds its route's description", operation.Name, asked.Argument, question)
			case asked.Fillable && question == changeplan.CannotFillForTest:
				t.Errorf("%s, missing %s, cannot name it: its route gives it no word a person uses", operation.Name, asked.Argument)
			}
			bare := strings.ToLower(question)
			names := argumentNames(walk)
			for _, name := range names {
				if word := cmpOr(operation.Word(name), catalogue.Noun(operation.Pattern, name)); word != "" {
					bare = strings.ReplaceAll(bare, strings.ToLower(word), " ")
				}
			}
			for _, name := range names {
				if regexp.MustCompile(`\b` + regexp.QuoteMeta(strings.ToLower(name)) + `\b`).MatchString(bare) {
					t.Errorf("%s, missing %s, asks %q, which names the field %s", operation.Name, asked.Argument, question, name)
				}
			}
		}
	}
}

func TestEveryWriteOfTheCatalogueSaysWhatItDoesInAPersonsWords(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	for _, operation := range writesWalked(t) {
		head := operation.Head()
		switch {
		case operation.Row == "":
			t.Errorf("%s declares no words for its row, and its description opens %q", operation.Name, head)
		case headWords.MatchString(head):
			t.Errorf("%s says %q in its row, which holds %q", operation.Name, head, headWords.FindString(head))
		case strings.HasPrefix(operation.Pattern, "/api/v2/issues/{key}") && regexp.MustCompile(`(?i)\bissue\b`).MatchString(head):
			t.Errorf("%s says %q in its row, which names the issue that the row names after it", operation.Name, head)
		}
		for _, segment := range strings.Split(operation.Pattern, "/") {
			name, placeholder := strings.CutPrefix(segment, "{")
			if !placeholder {
				continue
			}
			name = strings.TrimSuffix(name, "}")
			if label := cmpOr(operation.Word(name), catalogue.Noun(operation.Pattern, name)); label == "" || routeWords.MatchString(label) {
				t.Errorf("%s labels its path value %s as %q; want what it names in a person's words", operation.Name, name, label)
			}
		}
	}
}

func TestEveryWriteOfTheCatalogueGivesAnExampleOfWordsThatAskForIt(t *testing.T) {
	t.Parallel()
	for _, operation := range writesWalked(t) {
		switch example := operation.Example; {
		case example == "":
			t.Errorf("%s gives no example of words that ask for it", operation.Name)
		case headWords.MatchString(example):
			t.Errorf("%s gives the example %q, which holds %q", operation.Name, example, headWords.FindString(example))
		}
	}
}

func TestEveryWriteThatNamesAnothersChangeNamesAWriteOfTheCatalogue(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	named := 0
	for _, operation := range writesWalked(t) {
		if operation.Same == "" {
			continue
		}
		named++
		if same, held := catalogue.Named(operation.Same); !held || !same.Writes() {
			t.Errorf("%s says %s makes its change, and the catalogue holds no such write", operation.Name, operation.Same)
		}
	}
	if named == 0 {
		t.Fatal("the walk read no write that names another's change, so it could not fail")
	}
}

func cmpOr(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func TestNoWriteIsPlannedAsATrialOfItsChange(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	walked := 0
	for _, operation := range writesWalked(t) {
		if !carries(catalogue, operation, goingapi.TrialMember) {
			continue
		}
		walked++
		if word := operation.Words[goingapi.TrialMember]; word != "" {
			t.Errorf("%s gives %s the words %q, so its row could offer a trial only", operation.Name, goingapi.TrialMember, word)
		}
		if slices.Contains(changeplan.FieldsForTest(catalogue, operation), goingapi.TrialMember) {
			t.Errorf("%s: the filler fills %s, so an approved row could write nothing", operation.Name, goingapi.TrialMember)
		}
		if slices.Contains(argumentNames(changeplan.QuestionsForTest(catalogue, operation)), goingapi.TrialMember) {
			t.Errorf("%s asks the person for %s", operation.Name, goingapi.TrialMember)
		}
	}
	if walked == 0 {
		t.Fatalf("the walk found no write that carries %s, so it checked nothing", goingapi.TrialMember)
	}
	t.Logf("%d writes that carry %s walked", walked, goingapi.TrialMember)
}

func carries(catalogue goingapi.Catalogue, operation goingapi.Operation, member string) bool {
	for _, parameter := range operation.Query {
		if parameter.Name == member {
			return true
		}
	}
	var schema map[string]any
	if len(operation.Body) == 0 || json.Unmarshal(operation.Body, &schema) != nil {
		return false
	}
	properties, _ := catalogue.Schema(schema)["properties"].(map[string]any)
	_, held := properties[member]
	return held
}
