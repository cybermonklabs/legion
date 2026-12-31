package changeplan_test

import (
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

var leavingTheCatalogue = []string{
	"POST /api/v2/delivery-rank", "POST /api/v2/projects/{key}/delivery-rank", "POST /api/v2/projects/{key}/related-searches",
	"POST /api/v2/markdown-round-trips", "POST /api/v2/markdown-file-round-trips", "POST /api/v2/issues/{key}/results/dry-run",
	"POST /api/v2/issues/{key}/result-carries/dry-run", "POST /api/v2/me/capability-checks", "POST /api/v2/search-records/{id}/opened-hits",
}

func writesWalked(t *testing.T) []goingapi.Operation {
	t.Helper()
	catalogue := realCatalogue(t)
	var walked []goingapi.Operation
	for _, operation := range catalogue.Operations() {
		switch {
		case !operation.Writes():
		case slices.Contains(leavingTheCatalogue, operation.Name):
			t.Logf("%s reads and writes nothing a person asked for; it leaves the catalogue with a reason, and this walk skips it until then", operation.Name)
		default:
			walked = append(walked, operation)
		}
	}
	for _, name := range leavingTheCatalogue {
		if operation, held := catalogue.Named(name); !held || !operation.Writes() {
			t.Errorf("%s is no longer an offered write: drop it from leavingTheCatalogue", name)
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

func cmpOr(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
