package changeplan

import "testing"

func TestAFiledIssueGoesUnderThePagesIssueUnlessTheAnswerIsClear(t *testing.T) {
	t.Parallel()
	const written = `{"title":"Write down the rota","spec":""}`
	for name, tc := range map[string]struct {
		words   string
		choices map[string]string
		unsure  map[string]bool
		leans   map[string]bool
		want    string
	}{
		"an unsure none keeps the page's issue": {"the rota is nowhere written down",
			map[string]string{"parent:$0": none}, map[string]bool{"parent:$0": true}, nil,
			`{"parent":"DEMO-24","project":"DEMO","title":"Write down the rota"}`},
		"a clear none files it on its own": {"the rota is nowhere written down, as its own issue",
			map[string]string{"parent:$0": none}, nil, map[string]bool{"parent:$0": true},
			`{"project":"DEMO","title":"Write down the rota"}`},
		"an unsure other issue keeps the page's issue": {"the rota is nowhere written down, under DEMO-16",
			map[string]string{"parent:$0": "DEMO-16"}, map[string]bool{"parent:$0": true}, nil,
			`{"parent":"DEMO-24","project":"DEMO","title":"Write down the rota"}`},
		"a clear other issue holds it": {"the rota is nowhere written down, under DEMO-16",
			map[string]string{"parent:$0": "DEMO-16"}, nil, map[string]bool{"parent:$0": true},
			`{"parent":"DEMO-16","project":"DEMO","title":"Write down the rota"}`},
		"an unsure priority is left unset": {"P1: the rota is nowhere written down",
			map[string]string{"priority:$0": "1"}, map[string]bool{"priority:$0": true}, nil,
			`{"project":"DEMO","title":"Write down the rota"}`},
		"a clear priority is set": {"P1: the rota is nowhere written down",
			map[string]string{"priority:$0": "1"}, nil, map[string]bool{"priority:$0": true},
			`{"priority":1,"project":"DEMO","title":"Write down the rota"}`},
	} {
		source := scripted{issues: board(demo("DEMO-24", nil), demo("DEMO-16", nil)), titles: written,
			choices: tc.choices, unsure: tc.unsure, leans: tc.leans}
		outcome, spec, err := File(t.Context(), source, Request{Words: tc.words, Issue: "DEMO-24", Project: "DEMO"})
		if err != nil || outcome.Proposal == nil || len(outcome.Proposal.Changes) != 1 {
			t.Fatalf("%s: outcome = %+v, %v; want one create", name, outcome, err)
		}
		if got := string(outcome.Proposal.Changes[0].Arguments); got != tc.want {
			t.Errorf("%s: create = %s, want %s", name, got, tc.want)
		}
		if spec != "" {
			t.Errorf("%s: spec = %q, want none", name, spec)
		}
	}
}
