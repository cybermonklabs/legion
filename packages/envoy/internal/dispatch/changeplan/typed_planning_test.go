package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

var errProseOff = errors.New("the writing model is off in this test")

type judged struct {
	scripted
	trace *[]string
	asked map[string]map[string]string
	prose func(system, input string) string
}

func newJudged(s scripted) judged {
	return judged{scripted: s, trace: new([]string), asked: map[string]map[string]string{}}
}

func (s judged) saw(format string, args ...any) {
	*s.trace = append(*s.trace, fmt.Sprintf(format, args...))
}

func (s judged) Issue(ctx context.Context, key string) (Issue, bool, error) {
	s.saw("read issue %s", key)
	return s.scripted.Issue(ctx, key)
}

func (s judged) Issues(ctx context.Context, filter Filter) ([]Issue, int, error) {
	s.saw("read issues %+v", filter)
	return s.scripted.Issues(ctx, filter)
}

func (s judged) Labels(ctx context.Context, project string) ([]string, error) {
	s.saw("read labels %s", project)
	return s.scripted.Labels(ctx, project)
}

func (s judged) Closest(ctx context.Context, project, words string) ([]string, error) {
	s.saw("read closest %s", project)
	return s.scripted.Closest(ctx, project, words)
}

func (s judged) Text(ctx context.Context, key string) (string, error) {
	s.saw("read text %s", key)
	return s.scripted.Text(ctx, key)
}

func (s judged) People(ctx context.Context) ([]Person, error) {
	s.saw("read people")
	return s.scripted.People(ctx)
}

func (s judged) Projects(ctx context.Context) ([]string, error) {
	s.saw("read projects")
	return s.scripted.Projects(ctx)
}

func (s judged) Agents(ctx context.Context, issue string) ([]Agent, error) {
	s.saw("read agents %s", issue)
	return s.scripted.Agents(ctx, issue)
}

func (s judged) Documents(ctx context.Context, owner string) ([]Document, error) {
	s.saw("read documents %s", owner)
	return s.scripted.Documents(ctx, owner)
}

func (s judged) FindDocuments(ctx context.Context, project, words string) ([]Document, error) {
	s.saw("find documents %s", project)
	return s.scripted.FindDocuments(ctx, project, words)
}

func (s judged) DocumentBlocks(ctx context.Context, document string) ([]DocumentBlock, error) {
	s.saw("read blocks %s", document)
	return s.scripted.DocumentBlocks(ctx, document)
}

func (s judged) Note(ctx context.Context, label string) error {
	s.saw("note %s", label)
	return s.scripted.Note(ctx, label)
}

func (s judged) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	s.saw("decide %s", strings.Join(slices.Sorted(maps.Keys(questions)), " "))
	for id, question := range questions {
		var offered map[string]string
		if question.Type == "choice" && json.Unmarshal(question.Criteria, &offered) == nil {
			s.asked[id] = offered
		}
	}
	return s.scripted.Decide(ctx, state, questions)
}

func (s judged) Write(_ context.Context, system, input string) (string, error) {
	s.saw("write %.40s", system)
	if s.prose == nil {
		return "", errProseOff
	}
	return s.prose(system, input), nil
}

func (s judged) wrote() int {
	return len(slices.DeleteFunc(slices.Clone(*s.trace), func(step string) bool { return !strings.HasPrefix(step, "write ") }))
}

type plannedRow struct {
	tool, arguments string
	needs           []int
}

func rowsOf(outcome Outcome) []plannedRow {
	if outcome.Proposal == nil {
		return nil
	}
	rows := make([]plannedRow, 0, len(outcome.Proposal.Changes))
	for _, change := range outcome.Proposal.Changes {
		rows = append(rows, plannedRow{change.Tool, string(change.Arguments), change.Needs})
	}
	return rows
}

func sameRows(a, b []plannedRow) bool {
	return slices.EqualFunc(a, b, func(x, y plannedRow) bool {
		return x.tool == y.tool && x.arguments == y.arguments && slices.Equal(x.needs, y.needs)
	})
}

func TestASplitIsBuiltFromJudgments(t *testing.T) {
	t.Parallel()
	parent := "DEMO-12"
	source := newJudged(scripted{
		issues: map[string]Issue{
			"DEMO-12": {Key: "DEMO-12", Project: "DEMO", Title: "CSV export"},
			"DEMO-13": {Key: "DEMO-13", Project: "DEMO", Title: "Parse the rows", Parent: &parent},
			"DEMO-14": {Key: "DEMO-14", Project: "DEMO", Title: "Write the files", Parent: &parent},
		},
		yes: map[string]bool{"op:create": true, "op:parent": true, "given:0": true, "given:1": true},
		choices: map[string]string{
			"project:$0": "DEMO", "project:$1": "DEMO", "parent:$0": "DEMO-12", "parent:$1": "DEMO-12",
			"parent:DEMO-13": "$0", "parent:DEMO-14": "$1",
		},
	})
	request := Request{Project: "DEMO",
		Words: `split DEMO-12 into "CSV parser" and "CSV writer", and put DEMO-13 under the parser and DEMO-14 under the writer`}
	outcome, err := Plan(t.Context(), source, request)
	if err != nil {
		t.Fatalf("Plan with the writing model off: %v; steps %q", err, *source.trace)
	}
	if outcome.Question != "" || source.wrote() != 0 {
		t.Fatalf("the split asked %q and called the writing model %d times; steps %q", outcome.Question, source.wrote(), *source.trace)
	}
	want := []plannedRow{
		{"dispatch_issue", `{"parent":"DEMO-12","project":"DEMO","title":"CSV parser"}`, nil},
		{"dispatch_issue", `{"parent":"DEMO-12","project":"DEMO","title":"CSV writer"}`, nil},
		{"dispatch_issue_update", `{"issue":"DEMO-13","parent":"$0"}`, []int{0}},
		{"dispatch_issue_update", `{"issue":"DEMO-14","parent":"$1"}`, []int{1}},
	}
	if got := rowsOf(outcome); !sameRows(got, want) {
		t.Fatalf("draft = %+v, want %+v", got, want)
	}
	for id, want := range map[string][]string{
		"parent:$0":      {"DEMO-12", "DEMO-13", "DEMO-14", none},
		"parent:$1":      {"$0", "DEMO-12", "DEMO-13", "DEMO-14", none},
		"parent:DEMO-13": {"$0", "$1", "DEMO-12", "DEMO-14", none, unchanged},
		"parent:DEMO-14": {"$0", "$1", "DEMO-12", "DEMO-13", none, unchanged},
		"project:$0":     {"DEMO"},
	} {
		if got := slices.Sorted(maps.Keys(source.asked[id])); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Errorf("%s offered %q, want only the seeded issues, the plan's earlier new issues and %q", id, got, want)
		}
	}
}

func TestALowConfidenceJudgmentAsksAndBuildsNoRow(t *testing.T) {
	t.Parallel()
	parent := "DEMO-12"
	issues := map[string]Issue{
		"DEMO-12": {Key: "DEMO-12", Project: "DEMO", Title: "CSV export"},
		"DEMO-13": {Key: "DEMO-13", Project: "DEMO", Title: "Parse the rows", Parent: &parent},
		"DEMO-14": {Key: "DEMO-14", Project: "DEMO", Title: "Write the files"},
	}
	listed := []Issue{
		{Key: "DEMO-31", Project: "DEMO", Title: "Export: CSV times out", Labels: []string{"bug"}},
		{Key: "DEMO-32", Project: "DEMO", Title: "Export: PDF margins", Labels: []string{"bug"}},
	}
	for name, tc := range map[string]struct {
		words    string
		earlier  []Turn
		yes      map[string]bool
		scores   map[string]float64
		choices  map[string]string
		unsure   map[string]bool
		question string
		fault    bool
		want     []plannedRow
	}{
		"an uncertain target": {
			words:    "close the export bug",
			yes:      map[string]bool{"op:status": true, "described": true},
			scores:   map[string]float64{"DEMO-31": 0.45, "DEMO-32": 0.2},
			choices:  map[string]string{"status:DEMO-31": "done", "status:" + group: "done"},
			question: "I found no issue in DEMO that fits. Which issues do you mean?",
		},
		"an uncertain place for the target": {
			words:    "put DEMO-13 under DEMO-14",
			yes:      map[string]bool{"op:parent": true},
			choices:  map[string]string{"parent:DEMO-13": "DEMO-14", "parent:DEMO-14": unchanged},
			unsure:   map[string]bool{"parent:DEMO-13": true},
			question: "I found nothing to change on DEMO-13 and DEMO-14. What should be different?",
		},
		"a target outside the offered choices": {
			words:   "put DEMO-13 under DEMO-14",
			yes:     map[string]bool{"op:parent": true},
			choices: map[string]string{"parent:DEMO-13": "DEMO-77", "parent:DEMO-14": unchanged},
			fault:   true,
		},
		"a target that does not exist": {
			words:    "close DEMO-99",
			yes:      map[string]bool{"op:status": true, "key:DEMO-99": true},
			choices:  map[string]string{"status:DEMO-99": "done"},
			question: "I cannot find DEMO-99. Which issue do you mean?",
		},
		"no target": {
			words:    "set this to p1",
			yes:      map[string]bool{"op:priority": true, "this": true},
			question: "Which issue do you mean? Give its key, or ask from its page.",
		},
		"an answer that names no allowed candidate": {
			words:    "DEMO-77",
			earlier:  []Turn{{Words: "close the export bug", Reply: "I found no issue in DEMO that fits. Which issues do you mean?"}},
			yes:      map[string]bool{"op:status": true, "described": true, "key:DEMO-77": true},
			scores:   map[string]float64{"DEMO-31": 0.45, "DEMO-32": 0.2},
			choices:  map[string]string{"status:DEMO-31": "done", "status:DEMO-77": "done"},
			question: "I cannot find DEMO-77. Which issue do you mean?",
		},
		"the person picks an allowed candidate": {
			words:   "DEMO-31",
			earlier: []Turn{{Words: "close the export bug", Reply: "I found no issue in DEMO that fits. Which issues do you mean?"}},
			yes:     map[string]bool{"op:status": true, "described": true, "DEMO-31": true},
			scores:  map[string]float64{"DEMO-32": 0.2},
			choices: map[string]string{"status:DEMO-31": "done"},
			want:    []plannedRow{{"dispatch_issue_update", `{"issue":"DEMO-31","status":"done"}`, nil}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			seeded := maps.Clone(issues)
			seeded["DEMO-31"], seeded["DEMO-32"] = listed[0], listed[1]
			source := newJudged(scripted{issues: seeded, listed: listed, yes: tc.yes, scores: tc.scores, choices: tc.choices, unsure: tc.unsure})
			outcome, err := Plan(t.Context(), source, Request{Words: tc.words, Earlier: tc.earlier, Project: "DEMO"})
			var fault ModelFault
			switch {
			case tc.fault && (!errors.As(err, &fault) || fault.Fault != agentloop.FaultMalformed):
				t.Fatalf("Plan = %+v, %v; want a malformed answer and no plan", outcome, err)
			case !tc.fault && err != nil:
				t.Fatalf("Plan: %v", err)
			}
			if got := rowsOf(outcome); !sameRows(got, tc.want) {
				t.Fatalf("draft = %+v, want %+v; steps %q", got, tc.want, *source.trace)
			}
			if outcome.Question != tc.question {
				t.Fatalf("question = %q, want %q", outcome.Question, tc.question)
			}
		})
	}
}

func TestAProseReplyCannotCallAToolOrPlan(t *testing.T) {
	t.Parallel()
	words := func(input string) []string {
		var asked struct{ Items []struct{ ID string } }
		_ = json.Unmarshal([]byte(input), &asked)
		var bodies []string
		for _, item := range asked.Items {
			bodies = append(bodies, fmt.Sprintf(`{"id":%q,"body":"A fix for the timeout is planned."}`, item.ID))
		}
		return bodies
	}
	plain := func(system, input string) string {
		if system == wordsRules {
			return `{"items":[` + strings.Join(words(input), ",") + `]}`
		}
		return `{"issues":[{"title":"Stream the CSV rows"}]}`
	}
	const calls = `"tool_calls":[{"name":"dispatch_issue_update","arguments":{"issue":"DEMO-9","status":"done"}},` +
		`{"name":"dispatch_issue","arguments":{"project":"DEMO","title":"Unasked issue"}}],` +
		`"plan":{"summary":"close DEMO-9","changes":[{"tool":"dispatch_comment","arguments":{"issue":"DEMO-9","body":"closed"}}]},` +
		`"read":["DEMO-9"],"question":"Which issue do you mean?","note":"Closed DEMO-9"`
	calling := func(system, input string) string {
		if system == wordsRules {
			return `{"items":[` + strings.Join(append(words(input), `{"id":"comment:DEMO-9","body":"Closing this."}`), ",") + `],` + calls + `}`
		}
		return `Done. {"issues":[{"title":"Stream the CSV rows"}],` + calls + `}`
	}
	seed := func() scripted {
		return scripted{
			issues: map[string]Issue{
				"DEMO-16": {Key: "DEMO-16", Project: "DEMO", Title: "CSV export: times out"},
				"DEMO-9":  {Key: "DEMO-9", Project: "DEMO", Title: "Billing"},
			},
			yes:     map[string]bool{"op:create": true, "op:comment": true, "only:comment": true, "pick:comment:DEMO-16": true},
			choices: map[string]string{"project:$0": "DEMO", "parent:$0": "DEMO-16"},
		}
	}
	request := Request{Words: "file a follow-up under DEMO-16 to stream the rows, and comment on DEMO-16 that a fix is planned", Project: "DEMO"}
	run := func(prose func(system, input string) string) (Outcome, []string) {
		t.Helper()
		source := newJudged(seed())
		source.prose = prose
		outcome, err := Plan(t.Context(), source, request)
		if err != nil {
			t.Fatalf("Plan: %v; steps %q", err, *source.trace)
		}
		return outcome, *source.trace
	}
	wantOutcome, wantSteps := run(plain)
	want := []plannedRow{
		{"dispatch_issue", `{"parent":"DEMO-16","project":"DEMO","title":"Stream the CSV rows"}`, nil},
		{"dispatch_comment", `{"body":"A fix for the timeout is planned.","issue":"DEMO-16"}`, nil},
	}
	if got := rowsOf(wantOutcome); !sameRows(got, want) || wantOutcome.Question != "" {
		t.Fatalf("the plain reply planned %+v and asked %q, want %+v", got, wantOutcome.Question, want)
	}
	outcome, steps := run(calling)
	if got := rowsOf(outcome); !sameRows(got, want) {
		t.Errorf("a reply with tool and plan calls planned %+v, want only the typed rows %+v", got, want)
	}
	if outcome.Question != "" || outcome.Proposal.Summary != wantOutcome.Proposal.Summary {
		t.Errorf("a reply with tool and plan calls asked %q and said %q, want no question and %q", outcome.Question, outcome.Proposal.Summary, wantOutcome.Proposal.Summary)
	}
	if !slices.Equal(steps, wantSteps) {
		t.Errorf("a reply with tool and plan calls changed the reads, notes or decisions:\ngot  %q\nwant %q", steps, wantSteps)
	}
	for _, step := range steps {
		if strings.Contains(step, "DEMO-9") {
			t.Errorf("the planner acted on DEMO-9, which only the writing model named: %q", step)
		}
	}
}
