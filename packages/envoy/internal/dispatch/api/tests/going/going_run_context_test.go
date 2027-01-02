//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestACommandBarRunKeepsTheTickedIssuesTheSelectionAndTheAgentOnThePage(t *testing.T) {
	t.Parallel()
	mux, db, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, mux, "FERRY")
	ticked := func(count int) []string {
		keys := make([]string, count)
		for n := range keys {
			keys[n] = fmt.Sprintf("FERRY-%d", n+1)
		}
		return keys
	}
	blocks := func(count int) []string {
		refs := make([]string, count)
		for n := range refs {
			refs[n] = fmt.Sprintf("dispatch://FERRY-1/spec#b-c%d", n+1)
		}
		return refs
	}
	for name, tc := range map[string]struct {
		context apiMoveGoing.GoingContextInputForTest
		refusal string
	}{
		"51 ticked issues":       {apiMoveGoing.GoingContextInputForTest{Issues: ticked(51)}, "context.issues holds 51 issues, and one plan changes at most 50; select fewer"},
		"a ticked word":          {apiMoveGoing.GoingContextInputForTest{Issues: []string{"FERRY-1", "ferry"}}, "context.issues must hold issue keys only"},
		"a session with a space": {apiMoveGoing.GoingContextInputForTest{Session: "ses one"}, "context.session must be an agent session id or empty"},
		"a bare block id":        {apiMoveGoing.GoingContextInputForTest{Block: "c1"}, "context.block and context.blocks must hold references of blocks of documents"},
		"a bare block id among blocks": {apiMoveGoing.GoingContextInputForTest{Blocks: []string{"dispatch://FERRY-1/spec#b-c1", "c2"}},
			"context.block and context.blocks must hold references of blocks of documents"},
		"21 blocks":                  {apiMoveGoing.GoingContextInputForTest{Blocks: blocks(21)}, "context.blocks holds 21 blocks, and a selection touches at most 20; select less text"},
		"4001 selected characters":   {apiMoveGoing.GoingContextInputForTest{Blocks: blocks(1), Selection: strings.Repeat("a", 4001)}, "context.selection is longer than 4000 characters"},
		"2001 selected faces":        {apiMoveGoing.GoingContextInputForTest{Blocks: blocks(1), Selection: strings.Repeat("\U0001F600", 2001)}, "context.selection is longer than 4000 characters"},
		"a selection with no blocks": {apiMoveGoing.GoingContextInputForTest{Selection: "nightly"}, "context.selection needs context.blocks"},
		"a block that is not the first of blocks": {apiMoveGoing.GoingContextInputForTest{Block: blocks(2)[1], Blocks: blocks(2)},
			"context.block must be the first of context.blocks"},
	} {
		res := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "close these", Context: &tc.context}, "alice")
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), tc.refusal) {
			t.Errorf("%s: start a run = %d %s, want 400 %q", name, res.Code, res.Body, tc.refusal)
		}
	}
	for name, tc := range map[string]struct {
		context apiMoveGoing.GoingContextInputForTest
		want    goingrun.Context
	}{
		"50 ticked issues": {apiMoveGoing.GoingContextInputForTest{Issues: ticked(50)}, goingrun.Context{Issues: ticked(50)}},
		"the whole screen": {
			apiMoveGoing.GoingContextInputForTest{Project: "FERRY", Issues: []string{" FERRY-2", "FERRY-1", "FERRY-2"}, Block: "dispatch://FERRY-1/spec#b-c1", Session: "ses_01"},
			goingrun.Context{Project: "FERRY", Issues: []string{"FERRY-2", "FERRY-1"}, Block: "dispatch://FERRY-1/spec#b-c1",
				Blocks: []string{"dispatch://FERRY-1/spec#b-c1"}, Session: "ses_01"},
		},
		"20 blocks and 4000 selected characters": {
			apiMoveGoing.GoingContextInputForTest{Blocks: blocks(20), Selection: strings.Repeat("a", 4000)},
			goingrun.Context{Block: blocks(1)[0], Blocks: blocks(20), Selection: strings.Repeat("a", 4000)},
		},
		"blocks, a repeat and the first of them as block": {
			apiMoveGoing.GoingContextInputForTest{Block: blocks(1)[0], Blocks: append(blocks(2), blocks(1)...), Selection: " nightly at 02:00. It takes "},
			goingrun.Context{Block: blocks(1)[0], Blocks: blocks(2), Selection: "nightly at 02:00. It takes"},
		},
	} {
		res := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "close these", Context: &tc.context}, "alice")
		if res.Code != http.StatusCreated {
			t.Errorf("%s: start a run = %d %s, want 201", name, res.Code, res.Body)
			continue
		}
		var raw []byte
		if err := db.Pool.QueryRow(t.Context(), `select context from going_runs where id = $1::uuid`, apitest.DecodeBody[struct{ ID string }](t, res).ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var kept goingrun.Context
		if err := json.Unmarshal(raw, &kept); err != nil {
			t.Fatal(err)
		}
		if kept.Path != tc.want.Path || kept.Project != tc.want.Project || kept.Issue != tc.want.Issue || kept.Block != tc.want.Block ||
			kept.Session != tc.want.Session || !slices.Equal(kept.Issues, tc.want.Issues) || !slices.Equal(kept.Blocks, tc.want.Blocks) ||
			kept.Selection != tc.want.Selection {
			t.Errorf("%s: the run keeps %+v, want %+v", name, kept, tc.want)
		}
	}
}

func TestThePlannerReadsTheTickedIssuesAndTheSelectedTextAsThePerson(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	second := apitest.DecodeBody[model.Issue](t, apitest.CreateIssueRequest(t, w.Alice, map[string]any{"project": apitest.CommandWitnessProject, "title": "Pier work"})).Key
	blockOf := func(issue model.Issue) string {
		t.Helper()
		ids := testserver.BlockIDsByText(t, w.Alice, issue.PrimaryArtifactID)
		if len(ids) != 1 {
			t.Fatalf("the spec of %s holds the blocks %v, want one", issue.Key, ids)
		}
		for _, id := range ids {
			return "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(id)
		}
		return ""
	}
	shown := apitest.CreateSpecIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry leaves at noon.\n")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	vault := apitest.CreateSpecIssue(t, w.Alice, "VAULT", "The vault opens at dawn.\n")
	shownBlock, vaultBlock := blockOf(shown), blockOf(vault)
	apitest.SeedExec(t, w.Db, "make VAULT bob's private project", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessBob)
	apitest.RequireCommandStatus(t, "control: alice cannot read "+vault.Key, apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+vault.Key, nil, ""), http.StatusNotFound)
	heard := &apitest.ShownStates{}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status", "selected"},
		Picks: map[string]string{"status:" + first: "done", "status:" + second: "done"}, Shown: heard}, "")
	events := func(path string) string {
		t.Helper()
		var told string
		if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data::text, ' | ' order by sequence), '') from going_run_events where run_id = $1::uuid`,
			strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&told); err != nil {
			t.Fatal(err)
		}
		return told
	}

	path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close these", Line: "do", Context: &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Issues: []string{first, vault.Key, second}, Block: shownBlock, Selection: "The ferry leaves at noon."}})
	w.Reaches(t, path, "waiting")
	var planned []string
	for _, row := range w.ReadPlan(t, path).Rows {
		planned = append(planned, row.Issue)
	}
	if want := []string{first, second}; !slices.Equal(planned, want) {
		t.Errorf("the plan changes %v, want the readable ticked issues %v", planned, want)
	}
	told := events(path)
	for _, want := range []string{"Left out: " + vault.Key + ", which you selected and I cannot find", "Read the selected text"} {
		if !strings.Contains(told, want) {
			t.Errorf("the run's events do not say %q:\n%s", want, told)
		}
	}
	if strings.Contains(told, "vault opens") {
		t.Errorf("the run's events tell of %s, which alice cannot read:\n%s", vault.Key, told)
	}
	if states := heard.All(); !strings.Contains(states, "The ferry leaves at noon.") || strings.Contains(states, vault.Key) {
		t.Errorf("the planner was shown %s, want the selected text of %s and nothing of %s", states, shown.Key, vault.Key)
	}
	w.Stop(t, path)
	if streamed, want := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/events", nil, "").Body.String(),
		"Left out: "+vault.Key+", which you selected and I cannot find"; !strings.Contains(streamed, want) {
		t.Errorf("alice's stream of the run does not say %q:\n%s", want, streamed)
	}

	hidden := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close these", Line: "do", Context: &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
		Issues: []string{first}, Block: vaultBlock, Selection: "The vault opens at dawn."}})
	w.Reaches(t, hidden, "waiting")
	if told := events(hidden); strings.Contains(told, "Read the selected text") || strings.Contains(heard.All(), "vault opens") {
		t.Errorf("the planner read a block of %s, which alice cannot read:\n%s\n%s", vault.Key, told, heard.All())
	}
}

func TestThePlannerKeepsTheSelectedTextOnlyWhereThePersonMayReadBlocksThatHoldIt(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	refsOf := func(issue model.Issue, words ...string) []string {
		t.Helper()
		ids := testserver.BlockIDsByText(t, w.Alice, issue.PrimaryArtifactID)
		refs := make([]string, len(words))
		for n, word := range words {
			for shown, id := range ids {
				if strings.Contains(shown, word) {
					refs[n] = "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(id)
				}
			}
			if refs[n] == "" {
				t.Fatalf("the spec of %s holds no block with %q: %v", issue.Key, word, ids)
			}
		}
		return refs
	}
	shown := apitest.CreateSpecIssue(t, w.Alice, apitest.CommandWitnessProject, "Past the pier, the ferry leaves at noon.\n\nIt returns at [dusk](https://example.com/dusk). Gulls follow it.\n")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	vault := apitest.CreateSpecIssue(t, w.Alice, "VAULT", "The vault opens at dawn.\n")
	ferry, hidden := refsOf(shown, "ferry leaves", "returns"), refsOf(vault, "vault opens")[0]
	apitest.SeedExec(t, w.Db, "make VAULT bob's private project", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessBob)
	apitest.RequireCommandStatus(t, "control: alice cannot read "+vault.Key, apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+vault.Key, nil, ""), http.StatusNotFound)
	script := testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "")
	unselected := []string{"pier", "Gulls", "vault opens", "example.com"}
	for name, tc := range map[string]struct {
		blocks    []string
		block     string
		selection string
		kept      string
	}{
		"two blocks that hold the text":   {blocks: ferry, selection: "leaves at noon.\n\nIt returns at dusk", kept: "leaves at noon.\n\nIt returns at dusk"},
		"a text the blocks do not hold":   {blocks: ferry, selection: "leaves at midnight"},
		"the letters of the text alone":   {blocks: ferry, selection: "leaves-at-noon"},
		"a block the person may not read": {blocks: []string{ferry[1], hidden}, selection: "It returns at dusk. Gulls follow it.\n\nThe vault opens"},
		"block alone, from an older page": {block: ferry[0]},
	} {
		heard := &apitest.ShownStates{}
		script.Store(&apitest.ScriptedDecisions{Yes: []string{"op:status", "selected"}, Picks: map[string]string{"status:" + first: "done"}, Shown: heard})
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close these: " + name, Line: "do", Context: &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
			Issues: []string{first}, Block: tc.block, Blocks: tc.blocks, Selection: tc.selection}})
		w.Reaches(t, path, "waiting")
		heard.Lock()
		states := slices.Clone(heard.States)
		heard.Unlock()
		if len(states) == 0 {
			t.Fatalf("%s: the planner asked the model nothing", name)
		}
		told := false
		for _, state := range states {
			var given struct {
				Text *string `json:"selected_text"`
			}
			if err := json.Unmarshal([]byte(state), &given); err != nil {
				t.Fatal(err)
			}
			if given.Text != nil && *given.Text != tc.kept {
				t.Errorf("%s: the planner was shown the selected text %q, want %q", name, *given.Text, tc.kept)
			}
			told = told || given.Text != nil
			for _, word := range unselected {
				if strings.Contains(state, word) {
					t.Errorf("%s: the planner was shown %q, which the person did not select:\n%s", name, word, state)
				}
			}
		}
		if tc.kept != "" && !told {
			t.Errorf("%s: no judgment showed the selected text %q:\n%s", name, tc.kept, strings.Join(states, "\n"))
		}
	}
}

func TestARunMadeFromSelectedTextIsWithheldOnceItsReaderLosesTheDocument(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	reader := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest, Proven: true}
	script := testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "")
	for _, tc := range []struct {
		name, project, words string
		lose                 func(spec model.Issue)
	}{
		{"its document is deleted", apitest.CommandWitnessProject, "The ferry leaves at noon.", func(spec model.Issue) {
			apitest.MarkDeleted(t, w.Db, spec.PrimaryArtifactID, 1)
		}},
		{"its project becomes another person's", "VAULT", "The vault opens at dawn.", func(model.Issue) {
			apitest.SeedExec(t, w.Db, "make VAULT bob's private project", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessBob)
		}},
	} {
		spec := apitest.CreateSpecIssue(t, w.Alice, tc.project, tc.words+"\n")
		var block string
		for _, id := range testserver.BlockIDsByText(t, w.Alice, spec.PrimaryArtifactID) {
			block = "dispatch://" + spec.Key + "/spec#b-" + text.EncodeBlockID(id)
		}
		script.Store(&apitest.ScriptedDecisions{Yes: []string{"op:status", "selected"}, Picks: map[string]string{"status:" + first: "done"}})
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close these", Line: "do", Context: &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
			Issues: []string{first}, Block: block, Selection: tc.words}})
		w.Reaches(t, path, "waiting")
		run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
		var said, saved string
		if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce((select string_agg(data::text, ' | ' order by sequence) from going_run_events where run_id = $1::uuid), ''),
			coalesce((select string_agg(body::text, ' | ' order by step) from going_run_steps where run_id = $1::uuid and body ? 'made_from'), '')`,
			run).Scan(&said, &saved); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(said, "Read the selected text") {
			t.Fatalf("%s: control: the run did not read the selected text, so it can say nothing of its document:\n%s", tc.name, said)
		}
		if !strings.Contains(saved, spec.PrimaryArtifactID) {
			t.Errorf("%s: the run saved %s as what it is made from, want the document %s that holds the selected text", tc.name, saved, spec.PrimaryArtifactID)
		}
		hidden, err := api.ServerHidesRunWordsForTest(w.Server, t.Context(), reader, run)
		if err != nil {
			t.Fatal(err)
		}
		if hidden {
			t.Fatalf("%s: control: alice may not read the words of the run before she loses anything", tc.name)
		}
		tc.lose(spec)
		if hidden, err = api.ServerHidesRunWordsForTest(w.Server, t.Context(), reader, run); err != nil {
			t.Fatal(err)
		}
		if !hidden {
			t.Errorf("%s: alice still reads the words of a run made from text of %s, which she can no longer read", tc.name, spec.Key)
		}
	}
}

func TestAnIssueAndABlockThePersonMayNotReadReachNeitherModelInARequestOfTheirOwn(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	blockOf := func(issue model.Issue) string {
		t.Helper()
		ids := testserver.BlockIDsByText(t, w.Alice, issue.PrimaryArtifactID)
		if len(ids) != 1 {
			t.Fatalf("the spec of %s holds the blocks %v, want one", issue.Key, ids)
		}
		for _, id := range ids {
			return "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(id)
		}
		return ""
	}
	shown := apitest.CreateSpecIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry leaves at noon.\n")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
	vault := apitest.CreateSpecIssue(t, w.Alice, "VAULT", "The vault opens at dawn.\n")
	shownBlock, vaultBlock := blockOf(shown), blockOf(vault)
	apitest.SeedExec(t, w.Db, "make VAULT bob's private project", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessBob)
	apitest.RequireCommandStatus(t, "control: alice cannot read "+vault.Key, apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+vault.Key, nil, ""), http.StatusNotFound)
	decided := &apitest.ShownStates{}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Shown: decided}, "")
	prose := &apitest.HeardTitles{ScriptedTitles: `{"issues":[{"title":"Check the pier","spec":""}]}`}
	api.ServerDepsForTest(w.Server).ChangeWriter = prose
	ask := func(issues []string, block, selection string) string {
		t.Helper()
		path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "make an issue from this", Line: "do", Context: &apiMoveGoing.GoingContextInputForTest{
			Project: apitest.CommandWitnessProject, Issues: issues, Block: block, Selection: selection}})
		w.Reaches(t, path, "waiting")
		return path
	}
	shownSince := func(from int) (string, int) {
		decided.Lock()
		defer decided.Unlock()
		return strings.Join(decided.States[from:], "\n"), len(decided.States)
	}

	read := ask([]string{first}, shownBlock, "The ferry leaves at noon.")
	if heard := strings.Join(prose.Heard(), "\n"); !strings.Contains(heard, "The ferry leaves at noon.") {
		t.Fatalf("control: the prose model was not given the readable selection of the first request:\n%s", heard)
	}
	states, seen := shownSince(0)
	if !strings.Contains(states, "Ferry work") {
		t.Fatalf("control: the decision model was not shown %s, the readable issue of the first request:\n%s", first, states)
	}
	readable := len(prose.Heard())
	w.Stop(t, read)

	hidden := ask([]string{vault.Key}, vaultBlock, "The vault opens at dawn.")
	after := prose.Heard()
	states, _ = shownSince(seen)
	if len(after) == readable || states == "" {
		t.Fatalf("UNKNOWN: for the request that named the unreadable issue the prose model was given %d inputs and the decision model %q, so what they were given could not be judged",
			len(after)-readable, states)
	}
	var told string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data::text, ' | ' order by sequence), '') from going_run_events where run_id = $1::uuid`,
		strings.TrimPrefix(hidden, apitest.CommandBarRuns+"/")).Scan(&told); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(told, "Read the selected text") {
		t.Errorf("the run read the selected text of %s, which alice cannot read:\n%s", vault.Key, told)
	}
	for _, said := range after[readable:] {
		if strings.Contains(said, "vault opens") || strings.Contains(said, "Vault work") {
			t.Errorf("the prose model was given words of %s, which alice cannot read:\n%s", vault.Key, said)
		}
	}
	if strings.Contains(states, "vault opens") || strings.Contains(states, "Vault work") {
		t.Errorf("the decision model was shown words of %s, which alice cannot read:\n%s", vault.Key, states)
	}
}

// TestAConversationShowsNoSelectedTextOfADocumentItsReaderLost: a run asked with text selected in
// a document keeps the selected text and the document's block in its context. Once its person
// loses the document, because it is deleted or its project becomes another person's, no read of
// the conversation gives the selected text or the block. A stored block of a kind that the store
// cannot tie to a document its person reads, such as a finding of a lens, counts as lost.
func TestAConversationShowsNoSelectedTextOfADocumentItsReaderLost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, words string
		projectLost          bool
		lose                 func(t *testing.T, w testserver.CommandWitness, spec model.Issue)
	}{
		{"its document is deleted", apitest.CommandWitnessProject, "The ferry leaves at noon.", false, func(t *testing.T, w testserver.CommandWitness, spec model.Issue) {
			apitest.MarkDeleted(t, w.Db, spec.PrimaryArtifactID, 1)
		}},
		{"its project becomes another person's", "VAULT", "The vault opens at dawn.", true, func(t *testing.T, w testserver.CommandWitness, _ model.Issue) {
			apitest.SeedExec(t, w.Db, "make VAULT bob's private project", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessBob)
		}},
		{"its block is a finding of a lens", apitest.CommandWitnessProject, "The lens finds the leak.", false, func(t *testing.T, w testserver.CommandWitness, _ model.Issue) {
			finding := "dispatch://lens/80720000-0000-4000-8000-000000000501#b-finding"
			changed, err := w.Db.Pool.Exec(t.Context(), `update going_runs set context = context || jsonb_build_object('block', $1::text, 'blocks', jsonb_build_array($1::text)) where context ? 'selection'`, finding)
			if err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("control: store a finding of a lens as the run's block: %v, %d rows", err, changed.RowsAffected())
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Vault work")
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:status", "selected"}, Picks: map[string]string{"status:" + first: "done"}}, "")
			spec := apitest.CreateSpecIssue(t, w.Alice, tc.project, tc.words+"\n")
			var block string
			for _, id := range testserver.BlockIDsByText(t, w.Alice, spec.PrimaryArtifactID) {
				block = "dispatch://" + spec.Key + "/spec#b-" + text.EncodeBlockID(id)
			}
			path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "close these", Line: "do", Context: &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject,
				Issues: []string{first}, Block: block, Selection: tc.words}})
			w.Reaches(t, path, "waiting")
			conversation := apitest.DecodeBody[struct{ Conversation string }](t, apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")).Conversation
			reads := []string{apitest.GoingConversations, apitest.GoingConversations + "/" + conversation}
			for _, read := range reads {
				res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, read, nil, "")
				apitest.RequireCommandStatus(t, "control: read "+read, res, http.StatusOK)
				if said := res.Body.String(); !strings.Contains(said, tc.words) || !strings.Contains(said, block) {
					t.Fatalf("control: before alice loses anything, GET %s gives %s, want the selected text %q and the block %s", read, said, tc.words, block)
				}
			}
			tc.lose(t, w, spec)
			for _, read := range reads {
				res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, read, nil, "")
				if tc.projectLost && read != apitest.GoingConversations {
					requireRunNotFoundWithout(t, "alice lost "+tc.project+", which the conversation was given text of, so GET "+read, res, tc.words, block)
					continue
				}
				apitest.RequireCommandStatus(t, "read "+read, res, http.StatusOK)
				if said := res.Body.String(); strings.Contains(said, tc.words) || strings.Contains(said, block) {
					t.Errorf("alice lost %s, and GET %s still gives its selected text or its block: %s", spec.Key, read, said)
				}
			}
		})
	}
}
