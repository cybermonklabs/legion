//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type markRead struct {
	ID       string      `json:"id"`
	Revision string      `json:"revision"`
	State    string      `json:"state"`
	By       model.Actor `json:"by"`
	At       time.Time   `json:"at"`
	Of       string      `json:"of"`
}

type supersededAnswerRead struct {
	By            model.Actor       `json:"by"`
	At            time.Time         `json:"at"`
	FirstAt       time.Time         `json:"first_at"`
	ReplacedAt    *time.Time        `json:"replaced_at"`
	Selected      []string          `json:"selected"`
	Text          *string           `json:"text"`
	Supersession  markRead          `json:"supersession"`
	TextTree      json.RawMessage   `json:"text_tree"`
	SelectedTrees []json.RawMessage `json:"selected_trees"`
}

type markedNode struct {
	Kind         string    `json:"kind"`
	ID           string    `json:"id"`
	State        string    `json:"state"`
	Supersession *markRead `json:"supersession"`
	Superseded   *struct {
		By    string `json:"by"`
		State string `json:"state"`
	} `json:"superseded"`
	Answer *struct {
		At      time.Time `json:"at"`
		FirstAt time.Time `json:"first_at"`
		Text    *string   `json:"text"`
	} `json:"answer"`
	SupersededAnswers []supersededAnswerRead `json:"superseded_answers"`
}

type markedTree struct {
	raw   string
	order []string
	nodes map[string]markedNode
}

type supersessionRig struct {
	nodeOperationsRig
	top string
}

func newSupersessionRig(t *testing.T) supersessionRig {
	t.Helper()
	rig := newNodeOperationsRig(t)
	return supersessionRig{nodeOperationsRig: rig, top: "dispatch://" + rig.issue}
}

func (r supersessionRig) post(login, body, under, respondsTo string) string {
	r.t.Helper()
	return r.comment(login, r.placed(map[string]any{"body": body}, under, respondsTo))
}

func (r supersessionRig) placed(body map[string]any, under, respondsTo string) map[string]any {
	if under != "" {
		body["under"] = under
	}
	if respondsTo != "" {
		body["responds_to"] = respondsTo
	}
	return body
}

func (r supersessionRig) ask(question, under, respondsTo string) string {
	r.t.Helper()
	return r.top + "/ask/" + r.item("ask", "/api/v1/issues/"+r.issue+"/asks",
		r.placed(map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, under, respondsTo),
		nodeOperationsAgent)
}

func (r supersessionRig) answer(ask, words string, replaces *time.Time) time.Time {
	r.t.Helper()
	body := map[string]any{"selected": []string{"Yes"}, "text": words}
	if replaces != nil {
		body["expected_answer_at"] = replaces.UTC().Format(time.RFC3339Nano)
	}
	answered := apitest.WantStatus(r.t, "answer "+words, apitest.DispatchRequest(r.t, r.handler, http.MethodPost,
		"/api/v1/asks/"+idOf(ask)+"/answer", body, "alice"), http.StatusOK)
	return apitest.DecodeBody[model.Ask](r.t, answered).Answer.At
}

func (r supersessionRig) mark(name, login, head string, extra ...any) nodeOperationAnswer {
	r.t.Helper()
	return r.create(name, login, markOp(head, extra...))
}

func markOp(head string, extra ...any) map[string]any {
	op := map[string]any{"op": "create", "kind": "supersession", "under": head}
	for index := 0; index+1 < len(extra); index += 2 {
		op[extra[index].(string)] = extra[index+1]
	}
	return op
}

func (r supersessionRig) read(login string) markedTree {
	r.t.Helper()
	response := apitest.WantStatus(r.t, "read the conversation as "+login, apitest.DispatchRequest(r.t, r.handler, http.MethodGet,
		"/api/v2/issues/"+r.issue+"/tree?view=conversation", nil, login), http.StatusOK)
	tree := markedTree{raw: response.Body.String(), nodes: map[string]markedNode{}}
	for _, node := range apitest.DecodeBody[struct {
		Nodes []markedNode `json:"nodes"`
	}](r.t, response).Nodes {
		address := r.top + "/" + node.Kind + "/" + node.ID
		if node.Kind == graphstore.KindRequirement || node.Kind == graphstore.KindCheck {
			address = "dispatch://" + node.Kind + "/" + node.ID
		}
		tree.order = append(tree.order, address)
		tree.nodes[address] = node
	}
	return tree
}

func (r supersessionRig) superseded(when, mark, state string, rows ...string) {
	r.t.Helper()
	tree := r.read("bob")
	for _, row := range rows {
		node, listed := tree.nodes[row]
		if !listed {
			r.t.Fatalf("%s: the read lists no %s", when, row)
		}
		if node.Superseded == nil || node.Superseded.By != idOf(mark) || node.Superseded.State != state {
			r.t.Errorf("%s: %s reads superseded %+v, want %s by %s", when, row, node.Superseded, state, idOf(mark))
		}
	}
	for address, node := range tree.nodes {
		if !slices.Contains(rows, address) && node.Superseded != nil {
			r.t.Errorf("%s: %s, outside the branch, reads superseded %+v", when, address, *node.Superseded)
		}
	}
}

func idOf(address string) string { return address[len(address)-36:] }

func TestAMarkOnAFactWaitsForThePersonAndThenTakesItsWholeBranch(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	before := rig.post(nodeOperationsAgent, "The export runs at night.", rig.top, "")
	fact := rig.post(nodeOperationsAgent, "The table holds a million rows.", rig.top, "")
	after := rig.post(nodeOperationsAgent, "The files are UTF-8.", rig.top, "")
	wish := rig.post("alice", "Then export it in parts.", fact, "")
	question := rig.ask("Do you want one file for each part?", wish, "")
	rig.answer(question, "Yes.", nil)
	requirement := rig.requirement("alice", question)
	if requirement.State != graphstore.StateSettled {
		t.Fatalf("the requirement alice wrote is %s, want settled", requirement.State)
	}
	branch := []string{fact, wish, question, requirement.Address}

	mark := rig.mark("the agent marks the fact", nodeOperationsAgent, fact)
	if mark.State != graphstore.StateProposed || !strings.HasPrefix(mark.Address, "dispatch://supersession/") {
		t.Fatalf("the agent's mark answers %+v, want a proposed supersession", mark)
	}
	rig.superseded("while the mark waits", mark.Address, graphstore.StateProposed, branch...)
	waiting := rig.read("alice")
	if state := waiting.nodes[requirement.Address].State; state != graphstore.StateSettled {
		t.Errorf("under the waiting mark the requirement's own state reads %s, want settled as before", state)
	}
	head := waiting.nodes[fact].Supersession
	if head == nil || head.ID != idOf(mark.Address) || head.Revision != mark.Revision || head.State != graphstore.StateProposed ||
		head.By.Kind != "session" || head.At.IsZero() || head.Of != "" {
		t.Errorf("the head reads the mark %+v, want the agent's, proposed, at revision %s", head, mark.Revision)
	}
	for address, node := range waiting.nodes {
		if address != fact && node.Supersession != nil {
			t.Errorf("%s, which is no head, reads the mark %+v", address, *node.Supersession)
		}
		if node.Kind == "supersession" {
			t.Errorf("the read lists the mark as a row of its own")
		}
	}

	settled := rig.write("alice agrees", "alice", nodeOp("settle", mark))[0]
	if settled.State != graphstore.StateSettled {
		t.Fatalf("the mark alice agreed to is %s, want settled", settled.State)
	}
	rig.superseded("after alice agreed", mark.Address, graphstore.StateSettled, branch...)
	if head := rig.read("alice").nodes[fact].Supersession; head == nil || head.By.Kind != "session" || head.State != graphstore.StateSettled {
		t.Errorf("after alice agreed the head reads the mark %+v, want it settled and still the agent's", head)
	}

	corrected := rig.comment(nodeOperationsAgent, map[string]any{"body": "The table holds a thousand rows.", "under": rig.top, "after": before})
	rig.superseded("after the corrected post", mark.Address, graphstore.StateSettled, branch...)
	var roots []string
	for _, address := range rig.read("bob").order {
		if slices.Contains([]string{before, corrected, fact, after}, address) {
			roots = append(roots, address)
		}
	}
	if want := []string{before, corrected, fact, after}; !slices.Equal(roots, want) {
		t.Errorf("the top of the tree reads\n%s\nwant the corrected post at the fact's place\n%s", strings.Join(roots, "\n"), strings.Join(want, "\n"))
	}
}

func TestOnlyARequirementStillThereMakesAMarkWait(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	served := rig.requirement("alice", rig.source())
	for _, row := range []struct {
		name  string
		under func(post string)
		want  string
	}{
		{"nothing", func(string) {}, graphstore.StateSettled},
		{"an accepted requirement", func(post string) { rig.requirement("alice", post) }, graphstore.StateProposed},
		{"a waiting requirement", func(post string) { rig.requirement(nodeOperationsAgent, post) }, graphstore.StateProposed},
		{"a rejected requirement", func(post string) {
			rig.write("alice rejects it", "alice", nodeOp("delete", rig.requirement(nodeOperationsAgent, post)))
		}, graphstore.StateSettled},
		{"a check alone, which serves a requirement elsewhere", func(post string) {
			rig.create("a check under the post", "alice", map[string]any{
				"kind": "check", "text": "Two writes read back in order.", "under": post, "serves": []string{served.Address},
				"fields": map[string]string{"when": "after_merge"},
			})
		}, graphstore.StateSettled},
	} {
		for _, login := range []string{nodeOperationsAgent, "alice"} {
			post := rig.post("alice", "A post over "+row.name+".", rig.top, "")
			row.under(post)
			mark := rig.mark("mark a branch that holds "+row.name, login, post)
			if mark.State != graphstore.StateProposed {
				t.Errorf("%q marks a branch that holds %s: the write answers %s, want proposed: a mark is no agreement", login, row.name, mark.State)
			}
			tree := rig.read("bob")
			node := tree.nodes[post]
			if node.Supersession == nil || node.Supersession.State != row.want || node.Superseded == nil || node.Superseded.State != row.want {
				t.Errorf("%q marks a branch that holds %s: the head reads the mark %+v and superseded %+v, want both %s",
					login, row.name, node.Supersession, node.Superseded, row.want)
			}
		}
	}
	if node := rig.read("bob").nodes[served.Address]; node.Superseded != nil {
		t.Errorf("the requirement a superseded check serves reads superseded %+v, want none: it stands elsewhere", *node.Superseded)
	}
}

func TestAMarkNobodyAgreedToWaitsAgainForARequirementThatComesUnderIt(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)

	post := rig.post("alice", "Keep the order.", rig.top, "")
	mark := rig.mark("the agent marks a post with nothing under it", nodeOperationsAgent, post)
	rig.superseded("with no requirement", mark.Address, graphstore.StateSettled, post)
	later := rig.requirement(nodeOperationsAgent, post)
	rig.superseded("after an agent writes a requirement under it", mark.Address, graphstore.StateProposed, post, later.Address)
	rig.write("alice agrees", "alice", nodeOp("settle", mark))
	rig.superseded("after alice agreed", mark.Address, graphstore.StateSettled, post, later.Address)
	latest := rig.requirement(nodeOperationsAgent, post)
	rig.superseded("after one more requirement under the agreed mark", mark.Address, graphstore.StateSettled, post, later.Address, latest.Address)

	moved := newSupersessionRig(t)
	home, away := moved.post("alice", "Keep the order.", moved.top, ""), moved.post("alice", "Another post.", moved.top, "")
	accepted := moved.requirement("alice", home)
	out := moved.write("the agent moves the accepted requirement out", nodeOperationsAgent, nodeOp("move", accepted, "under", away))[0]
	trick := moved.mark("the agent marks the emptied branch", nodeOperationsAgent, home)
	moved.superseded("while the requirement is out", trick.Address, graphstore.StateSettled, home)
	moved.write("the agent moves the requirement back", nodeOperationsAgent, nodeOp("move", out, "under", home))
	moved.superseded("after the requirement is back", trick.Address, graphstore.StateProposed, home, accepted.Address)
}

func TestAMarkTakesTheLaterRowsThatAnswerItsHeadAndNoOther(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	fact := rig.post(nodeOperationsAgent, "The table holds a million rows.", rig.top, "")
	other := rig.post(nodeOperationsAgent, "The files are UTF-8.", rig.top, "")
	wish := rig.post("alice", "Then export it in parts.", "", fact)
	question := rig.ask("One file for each part?", "", wish)
	rig.answer(question, "Yes.", nil)
	below := rig.post("alice", "At most ten files.", question, "")
	toOther := rig.post("alice", "With a BOM.", "", other)
	loose := rig.post("alice", "A post of its own.", rig.top, "")

	mark := rig.mark("the agent marks the fact", nodeOperationsAgent, fact)
	rig.superseded("over the links", mark.Address, graphstore.StateSettled, fact, wish, question, below)
	for _, address := range []string{other, toOther, loose} {
		if node := rig.read("alice").nodes[address]; node.Superseded != nil {
			t.Errorf("%s answers another post and reads superseded", address)
		}
	}

	requirement := rig.requirement("alice", question)
	rig.superseded("with a requirement under a linked question", mark.Address, graphstore.StateProposed, fact, wish, question, below, requirement.Address)

	apitest.SeedExec(t, rig.database, "retract the question's link", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('ask', $1, 'responds_to', 'comment', $2, now(), '{"kind":"user","id":"alice"}', 0, false)`, idOf(question), idOf(wish))
	rig.superseded("after the question's link is retracted", mark.Address, graphstore.StateSettled, fact, wish)
}

func TestACorrectedAnswerKeepsItsBranchAndAMarkedOneStartsANewBranch(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	question := rig.ask("One file for each part?", rig.top, "")
	early := rig.post("alice", "Which parts?", question, "")
	first := rig.answer(question, "Yes, one for each part.", nil)
	kept := rig.requirement("alice", question)
	corrected := rig.answer(question, "Yes, one file for each part.", &first)

	rig.superseded("after a correction", "", "")
	node := rig.read("bob").nodes[question]
	if node.Answer == nil || *node.Answer.Text != "Yes, one file for each part." || !node.Answer.FirstAt.Equal(first) || len(node.SupersededAnswers) != 0 || node.Supersession != nil {
		t.Fatalf("after a correction the question reads %+v, want its corrected answer, first given at %s, and no superseded answer", node, first)
	}

	made := rig.write("alice marks the answer and agrees", "alice", markOp(question, "of", "answer"),
		map[string]any{"op": "settle", "node": "op:1"})[1]
	rig.superseded("before the new answer", made.Address, graphstore.StateSettled, kept.Address)
	node = rig.read("bob").nodes[question]
	if node.Supersession == nil || node.Supersession.Of != "answer" || node.Supersession.ID != idOf(made.Address) || node.Supersession.State != graphstore.StateSettled {
		t.Errorf("the question whose answer is marked reads the mark %+v, want the one of its answer", node.Supersession)
	}
	if len(node.SupersededAnswers) != 1 || node.SupersededAnswers[0].ReplacedAt != nil || !node.SupersededAnswers[0].At.Equal(corrected) {
		t.Errorf("the question whose current answer is marked reads the superseded answers %+v, want that answer, replaced by none", node.SupersededAnswers)
	}
	late := rig.requirement("alice", question)
	rig.superseded("a requirement written under the marked answer", made.Address, graphstore.StateSettled, kept.Address, late.Address)

	second := rig.answer(question, "No, one file.", &corrected)
	fresh := rig.requirement("alice", question)
	rig.superseded("under the new answer", made.Address, graphstore.StateSettled, kept.Address, late.Address)
	node = rig.read("bob").nodes[question]
	if node.Supersession != nil {
		t.Errorf("the question with a new answer reads the mark %+v on it, want none", *node.Supersession)
	}
	if node.Answer == nil || *node.Answer.Text != "No, one file." || !node.Answer.At.Equal(second) {
		t.Errorf("the question reads the answer %+v, want the new one", node.Answer)
	}
	if len(node.SupersededAnswers) != 1 {
		t.Fatalf("the question reads %d superseded answers, want 1: %+v", len(node.SupersededAnswers), node.SupersededAnswers)
	}
	old := node.SupersededAnswers[0]
	if old.Text == nil || *old.Text != "Yes, one file for each part." || !old.FirstAt.Equal(first) || !old.At.Equal(corrected) ||
		old.ReplacedAt == nil || !old.ReplacedAt.Equal(second) ||
		old.By.Kind != "user" || old.By.ID != "alice" || !slices.Equal(old.Selected, []string{"Yes"}) ||
		old.Supersession.ID != idOf(made.Address) || old.Supersession.State != graphstore.StateSettled {
		t.Errorf("the superseded answer reads %+v, want alice's corrected words, first given at %s and replaced at %s, with the mark %s", old, first, second, made.Address)
	}

	for _, trees := range []bool{false, true} {
		response := apitest.TreesRequest(t, rig.handler, "/api/v2/issues/"+rig.issue+"/tree?view=conversation", trees)
		for _, node := range apitest.DecodeBody[struct {
			Nodes []markedNode `json:"nodes"`
		}](t, response).Nodes {
			for _, answer := range node.SupersededAnswers {
				if !trees && (len(answer.TextTree) != 0 || answer.SelectedTrees != nil) {
					t.Errorf("the superseded answer carries the trees %s and %s, and the read asked for none", answer.TextTree, answer.SelectedTrees)
				}
				if trees {
					apitest.RequireTreeOf(t, "the superseded answer", answer.TextTree, *answer.Text, pmdoc.DisplayLatest)
					if len(answer.SelectedTrees) != len(answer.Selected) {
						t.Fatalf("the superseded answer carries %d selected_trees for the labels %q, want one for each", len(answer.SelectedTrees), answer.Selected)
					}
					for index, label := range answer.Selected {
						apitest.RequireTreeOf(t, "a label of the superseded answer", answer.SelectedTrees[index], label, pmdoc.DisplayLatest)
					}
				}
			}
		}
	}

	waiting := rig.mark("the agent marks the second answer", nodeOperationsAgent, question, "of", "answer")
	third := rig.answer(question, "One file for each day.", &second)
	tree := rig.read("bob")
	node = tree.nodes[question]
	if len(node.SupersededAnswers) != 2 || *node.SupersededAnswers[0].Text != "Yes, one file for each part." || *node.SupersededAnswers[1].Text != "No, one file." ||
		!node.SupersededAnswers[1].FirstAt.Equal(second) || node.SupersededAnswers[1].Supersession.State != graphstore.StateProposed || !node.Answer.At.Equal(third) {
		t.Errorf("after a third answer the question reads %+v, want both superseded answers, oldest first", node)
	}
	for address, want := range map[string]string{kept.Address: made.Address, fresh.Address: waiting.Address} {
		if got := tree.nodes[address].Superseded; got == nil || got.By != idOf(want) {
			t.Errorf("%s reads superseded %+v, want by the mark of its own answer %s", address, got, want)
		}
	}
	if tree.nodes[early].Superseded != nil || node.Superseded != nil {
		t.Errorf("the question and what stood under it before its first answer read superseded, want the marks to take only the answers")
	}
}

func TestASupersededAnswerNamesTheAgentThatPassedItOnWhereItsEventAloneHoldsTheWriter(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	question := rig.ask("One file for each part?", rig.top, "")
	apitest.WantStatus(t, "an agent passes alice's answer on", apitest.AgentRequest(t, rig.handler, http.MethodPost,
		"/api/v1/asks/"+idOf(question)+"/answer", map[string]any{
			"selected": []string{"Yes"}, "expected_edited_at": nil,
			"actor": map[string]any{"kind": "session", "id": apitest.ActingSession},
		}, testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson, model.ScopeApprove)), http.StatusOK)
	rig.write("alice marks the answer and agrees", "alice", markOp(question, "of", "answer"), map[string]any{"op": "settle", "node": "op:1"})
	storetest.LeaveWritersToEvents(t, rig.database, graphstore.TupleAnsweredBy)

	answers := rig.read("bob").nodes[question].SupersededAnswers
	if len(answers) != 1 {
		t.Fatalf("the question reads %d superseded answers, want 1: %+v", len(answers), answers)
	}
	if by := answers[0].By; by.Kind != "user" || by.ID != "alice" || by.Act == nil || by.Act.Session != apitest.ActingSession {
		t.Errorf("the superseded answer is given by %s %s, acting %+v, want alice through the session %s", by.Kind, by.ID, by.Act, apitest.ActingSession)
	}
}

func TestAnAnswerGivenAfterItsAskOpenedAgainHasABranchOfItsOwn(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	question := rig.ask("One file for each part?", rig.top, "")
	rig.answer(question, "Yes, one for each part.", nil)
	early := rig.requirement("alice", question)
	reopen := asks.Reopened()
	reopen.Who, reopen.At = model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC()
	apitest.SettleAskAsRecorded(t, rig.database, idOf(question), reopen)
	rig.refused("a mark on the answer of an ask that is open again", rig.send("alice", markOp(question, "of", "answer")), http.StatusBadRequest, "NODE_NEEDS_SOURCE")

	anew := rig.answer(question, "One for each day.", nil)
	late := rig.requirement("alice", question)
	mark := rig.mark("the agent marks the answer", nodeOperationsAgent, question, "of", "answer")
	rig.superseded("after the ask opened again", mark.Address, graphstore.StateProposed, late.Address)
	node := rig.read("bob").nodes[question]
	if len(node.SupersededAnswers) != 1 || !node.SupersededAnswers[0].FirstAt.Equal(anew) || *node.SupersededAnswers[0].Text != "One for each day." {
		t.Errorf("the question reads the superseded answers %+v, want the one given at %s after the ask opened again, and %s outside its branch", node.SupersededAnswers, anew, early.Address)
	}
}

// A mark on an answer takes the rows from the first answer given after the mark before it, a mark
// that is gone counted: taking back the first of two marks makes its answer's rows current again,
// and the second keeps the rows it had. A mark taken back with no answer after it bounds nothing,
// so the answer marked again has its rows back.
func TestTakingBackAnAnswersMarkLeavesEveryOtherMarkItsOwnRows(t *testing.T) {
	t.Parallel()
	for _, takenBack := range []int{0, 1} {
		t.Run(fmt.Sprintf("mark %d of 2 taken back", takenBack+1), func(t *testing.T) {
			rig := newSupersessionRig(t)
			question := rig.ask("One file for each part?", rig.top, "")
			first := rig.answer(question, "Yes, one for each part.", nil)
			underFirst := rig.requirement("alice", question)
			marks := []nodeOperationAnswer{rig.mark("alice marks the first answer", "alice", question, "of", "answer")}
			second := rig.answer(question, "No, one file.", &first)
			underSecond := rig.requirement("alice", question)
			marks = append(marks, rig.mark("alice marks the second answer", "alice", question, "of", "answer"))
			want := map[string]string{underFirst.Address: marks[0].Address, underSecond.Address: marks[1].Address}
			rig.supersededBy("with both marks", want)

			rig.write("alice takes a mark back", "alice", nodeOp("delete", marks[takenBack]))
			for row, mark := range want {
				if mark == marks[takenBack].Address {
					delete(want, row)
				}
			}
			rig.supersededBy("with one mark taken back", want)
			kept, given := marks[1-takenBack], []time.Time{first, second}[1-takenBack]
			answers := rig.read("bob").nodes[question].SupersededAnswers
			if len(answers) != 1 || answers[0].Supersession.ID != idOf(kept.Address) || !answers[0].FirstAt.Equal(given) {
				t.Errorf("with one mark taken back the question reads the superseded answers %+v, want one, of %s, first given at %s", answers, kept.Address, given)
			}
		})
	}
	t.Run("an answer marked, taken back and marked again", func(t *testing.T) {
		rig := newSupersessionRig(t)
		question := rig.ask("One file for each part?", rig.top, "")
		first := rig.answer(question, "Yes, one for each part.", nil)
		underFirst := rig.requirement("alice", question)
		taken := rig.mark("alice marks the answer", "alice", question, "of", "answer")
		rig.write("alice takes the mark back", "alice", nodeOp("delete", taken))
		again := rig.mark("alice marks the answer again", "alice", question, "of", "answer")
		rig.supersededBy("with the answer marked again", map[string]string{underFirst.Address: again.Address})

		rig.answer(question, "No, one file.", &first)
		rig.requirement("alice", question)
		rig.supersededBy("after a new answer", map[string]string{underFirst.Address: again.Address})
	})
}

// supersededBy holds each row of want to its mark, and every other row of the read to none.
func (r supersessionRig) supersededBy(when string, want map[string]string) {
	r.t.Helper()
	nodes := r.read("bob").nodes
	for row := range want {
		if _, listed := nodes[row]; !listed {
			r.t.Fatalf("%s: the read lists no %s", when, row)
		}
	}
	for address, node := range nodes {
		mark, marked := want[address]
		switch {
		case marked && (node.Superseded == nil || node.Superseded.By != idOf(mark)):
			r.t.Errorf("%s: %s reads superseded %+v, want by %s", when, address, node.Superseded, idOf(mark))
		case !marked && node.Superseded != nil:
			r.t.Errorf("%s: %s reads superseded %+v, want none", when, address, *node.Superseded)
		}
	}
}

func TestTheStoreSaysWhoMarkedAndWhoAgreed(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	post := rig.post("alice", "Keep the order.", rig.top, "")
	rig.requirement("alice", post)
	alone := rig.mark("alice marks and does not agree yet", "alice", post)
	rig.superseded("after alice's mark alone", alone.Address, graphstore.StateProposed, rig.branchOf(post)...)
	rig.write("alice takes it back", "alice", nodeOp("delete", alone))

	both := rig.write("alice marks and agrees in one call", "alice", markOp(post), map[string]any{"op": "settle", "node": "op:1"})
	if both[0].Address != both[1].Address || both[1].State != graphstore.StateSettled {
		t.Fatalf("the call answers %+v, want one settled mark", both)
	}
	acts := func(mark string) []string {
		t.Helper()
		rows, err := rig.database.Pool.Query(context.Background(), `select to_id || ' by ' || (who->>'id') from graph_tuples
			where from_kind = 'supersession' and from_id = $1 and kind = 'state' order by seq`, idOf(mark))
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var read []string
		for rows.Next() {
			var act string
			if err := rows.Scan(&act); err != nil {
				t.Fatal(err)
			}
			read = append(read, act)
		}
		return read
	}
	if got, want := acts(both[1].Address), []string{"proposed by alice", "settled by alice"}; !slices.Equal(got, want) {
		t.Errorf("the store holds the acts %q, want %q", got, want)
	}

	second := rig.post("alice", "Another post.", rig.top, "")
	byAgent := rig.mark("the agent marks", nodeOperationsAgent, second)
	rig.write("bob agrees", "bob", nodeOp("settle", byAgent))
	if got, want := acts(byAgent.Address), []string{"proposed by session-0123456789abcdef", "settled by bob"}; !slices.Equal(got, want) {
		t.Errorf("the store holds the acts %q, want %q", got, want)
	}

	rig.refused("a settle of a later op", rig.send("alice", map[string]any{"op": "settle", "node": "op:2"}, markOp(rig.post("alice", "A third post.", rig.top, ""))),
		http.StatusBadRequest, "NODE_OPERATION_INPUT")
	rig.refused("a delete of op:1", rig.send("alice", markOp(rig.post("alice", "A fourth post.", rig.top, "")), map[string]any{"op": "delete", "node": "op:1"}),
		http.StatusBadRequest, "NODE_OPERATION_INPUT")
}

func (r supersessionRig) branchOf(head string) []string {
	r.t.Helper()
	var rows []string
	for address, node := range r.read("bob").nodes {
		if address == head || node.Superseded != nil {
			rows = append(rows, address)
		}
	}
	return rows
}

func TestAHeadHoldsOneMarkThatIsNotGone(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	question := rig.ask("One file for each part?", rig.top, "")
	given := rig.answer(question, "Yes.", nil)
	mark := rig.mark("the agent marks the question", nodeOperationsAgent, question)
	again := rig.send("alice", markOp(question))
	rig.refused("a second mark on the question", again, http.StatusConflict, "SUPERSESSION_EXISTS")
	if !strings.Contains(again.Body.String(), mark.Address) {
		t.Errorf("the refusal %s does not name the mark that stands, %s", again.Body.String(), mark.Address)
	}

	ofAnswer := rig.mark("the answer is another head", nodeOperationsAgent, question, "of", "answer")
	rig.refused("a second mark on the answer", rig.send("alice", markOp(question, "of", "answer")), http.StatusConflict, "SUPERSESSION_EXISTS")
	given = rig.answer(question, "No.", &given)
	newer := rig.mark("the new answer is a head of its own", "alice", question, "of", "answer")
	node := rig.read("bob").nodes[question]
	if node.Supersession == nil || node.Supersession.ID != idOf(mark.Address) || len(node.SupersededAnswers) != 2 ||
		node.SupersededAnswers[0].Supersession.ID != idOf(ofAnswer.Address) || node.SupersededAnswers[1].Supersession.ID != idOf(newer.Address) {
		t.Errorf("the question with a mark on it and on both answers reads %+v, want all three", node)
	}

	gone := rig.write("alice rejects the mark on the question", "alice", nodeOp("delete", mark))[0]
	next := rig.mark("the question takes a mark again", nodeOperationsAgent, question)
	rig.refused("a restore beside the mark that stands", rig.send("alice", nodeOp("restore", gone)), http.StatusConflict, "SUPERSESSION_EXISTS")
	rig.write("alice rejects that one too", "alice", nodeOp("delete", next))
	rig.write("alice restores the first", "alice", nodeOp("restore", gone))

	goneAnswer := rig.write("alice rejects the mark on the new answer", "alice", nodeOp("delete", newer))[0]
	replaced := rig.mark("the new answer takes a mark again", nodeOperationsAgent, question, "of", "answer")
	rig.refused("a restore beside the mark on the same answer", rig.send("alice", nodeOp("restore", goneAnswer)), http.StatusConflict, "SUPERSESSION_EXISTS")
	rig.write("alice rejects it", "alice", nodeOp("delete", replaced))
	rig.write("alice restores the mark on the new answer beside the older answer's", "alice", nodeOp("restore", goneAnswer))
}

// A mark of an older build can name its head as a message, and the head is stored as a comment of the
// same id. The mark still takes its branch, still keeps a second one out, and still comes back.
func TestAMarkWhoseHeadIsNamedAMessageStandsOnTheCommentOfThatID(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	post := rig.post("alice", "Keep the order.", rig.top, "")
	reply := rig.post("alice", "Keep the day too.", post, "")
	mark := rig.mark("alice marks", "alice", post)
	apitest.SeedExec(t, rig.database, "name the head as an older build does", `
		update graph_tuples set to_kind = 'message'
		where from_kind = 'supersession' and from_id = $1 and kind = 'part_of' and to_kind = 'comment'`, idOf(mark.Address))

	rig.superseded("the head named a message", mark.Address, graphstore.StateSettled, post, reply)
	rig.refused("a second mark on the head", rig.send("alice", markOp(post)), http.StatusConflict, "SUPERSESSION_EXISTS")
	gone := rig.write("alice deletes the mark", "alice", nodeOp("delete", mark))[0]
	rig.superseded("the mark deleted", mark.Address, graphstore.StateSettled)
	rig.write("alice restores the mark", "alice", nodeOp("restore", gone))
	rig.superseded("the mark restored", mark.Address, graphstore.StateSettled, post, reply)
}

func TestAMarkFollowsTheStateRulesOfARequirement(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	agent := testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	post := rig.post("alice", "Keep the order.", rig.top, "")
	requirement := rig.requirement("alice", post)
	branch := []string{post, requirement.Address}

	own := rig.mark("an agent marks", agent, post)
	rig.refused("the agent agrees to its own mark", rig.send(agent, nodeOp("settle", own)), http.StatusForbidden, "SETTLE_NOT_PERMITTED")
	rig.refused("another agent withdraws it", rig.send(nodeOperationsAgent, nodeOp("delete", own)), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	rig.write("the agent withdraws its own mark", agent, nodeOp("delete", own))
	rig.superseded("after the withdrawal", "", "")

	mark := rig.mark("the agent marks again", agent, post)
	rejected := rig.write("bob rejects it", "bob", nodeOp("delete", mark))[0]
	rig.superseded("after bob rejected the mark", "", "")
	rig.refused("the agent restores what bob rejected", rig.send(agent, nodeOp("restore", rejected)), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	restored := rig.write("bob restores it", "bob", nodeOp("restore", rejected))[0]
	rig.superseded("after bob restored it", mark.Address, graphstore.StateProposed, branch...)
	settled := rig.write("alice agrees", "alice", nodeOp("settle", restored))[0]
	rig.superseded("after alice agreed", mark.Address, graphstore.StateSettled, branch...)
	rig.refused("the agent takes back the agreement", rig.send(agent, nodeOp("unsettle", settled)), http.StatusForbidden, "SETTLE_NOT_PERMITTED")
	rig.refused("the agent withdraws a mark a person agreed to", rig.send(agent, nodeOp("delete", settled)), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	waits := rig.write("alice takes back her agreement", "alice", nodeOp("unsettle", settled))[0]
	rig.superseded("after alice took back her agreement", mark.Address, graphstore.StateProposed, branch...)
	rig.refused("the agent withdraws a mark that was once agreed to", rig.send(agent, nodeOp("delete", waits)), http.StatusForbidden, "DELETE_NOT_PERMITTED")

	for name, op := range map[string]map[string]any{
		"text": nodeOp("text", waits, "text", "Words."),
		"set":  nodeOp("set", waits, "informed_by", []string{}),
		"move": nodeOp("move", waits, "under", rig.post("alice", "Another post.", rig.top, "")),
	} {
		rig.refused(name+" on a mark", rig.send("alice", op), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	}
	for name, extra := range map[string][]any{
		"text": {"text", "Words."}, "after": {"after", post}, "serves": {"serves", []string{requirement.Address}},
		"informed_by": {"informed_by", []string{post}}, "fields": {"fields", map[string]string{"when": "after_merge"}}, "an unknown of": {"of", "question"},
	} {
		rig.refused("a mark with "+name, rig.send("alice", markOp(rig.post("alice", "A post.", rig.top, ""), extra...)), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	}
	rig.refused("a requirement with of", rig.send("alice", map[string]any{
		"op": "create", "kind": "requirement", "text": "A rule.", "under": post, "of": "answer",
	}), http.StatusBadRequest, "NODE_OPERATION_INPUT")

	rig.refused("a requirement under a mark", rig.send("alice", map[string]any{
		"op": "create", "kind": "requirement", "text": "A rule.", "under": waits.Address,
	}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	rig.refused("a requirement after a mark", rig.send("alice", map[string]any{
		"op": "create", "kind": "requirement", "text": "A rule.", "under": post, "after": waits.Address,
	}), http.StatusBadRequest, "UNDER_INPUT")
	under := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/comments", map[string]any{"body": "Why?", "under": waits.Address}, "alice")
	rig.refused("a comment under a mark", under, http.StatusBadRequest, "UNDER_INPUT")
	rig.refused("a comment moved under a mark", rig.send("alice", map[string]any{
		"op": "move", "node": rig.post("alice", "A post.", rig.top, ""), "under": waits.Address,
	}), http.StatusBadRequest, "UNDER_INPUT")

	apitest.WantStatus(t, "close the issue", apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue,
		map[string]any{"status": "done"}, "alice"), http.StatusOK)
	rig.refused("a mark on a closed issue", rig.send("alice", markOp(requirementFree(rig))), http.StatusConflict, "ISSUE_CLOSED")
	rig.refused("an agreement on a closed issue", rig.send("alice", nodeOp("settle", waits)), http.StatusConflict, "ISSUE_CLOSED")
}

func requirementFree(rig supersessionRig) string {
	rig.t.Helper()
	for address, node := range rig.read("alice").nodes {
		if node.Kind == graphstore.KindComment && node.Superseded == nil {
			return address
		}
	}
	rig.t.Fatal("the tree holds no comment outside a branch")
	return ""
}

func TestAHeadTheWriterMayNotReadIsRefusedAsAnUnknownAddress(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	post := rig.post("alice", "Keep the order.", rig.top, "")
	requirement := rig.requirement("alice", post)
	question := rig.ask("One file for each part?", rig.top, "")
	deleted := rig.post("alice", "A thought taken back.", rig.top, "")
	apitest.WantStatus(t, "delete the comment", apitest.DispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/comments/"+idOf(deleted), nil, "alice"), http.StatusOK)
	hidden := rig.top + "/comment/" + testserver.SeedAuthorOnlyComment(t, rig.database, rig.issue, model.Actor{Kind: "user", ID: "alice"}, "A remark alice keeps.")
	other := testserver.CreateTestIssue(t, rig.handler, "ELSE", "Another issue")
	elsewhere := "dispatch://" + other + "/message/" + rig.item("message", "/api/v1/issues/"+other+"/messages", map[string]any{"body": "Elsewhere."}, "alice")
	refusal := func(head, login string, extra ...any) string {
		t.Helper()
		response := rig.send(login, markOp(head, extra...))
		rig.refused("a mark on "+head, response, http.StatusBadRequest, "NODE_NEEDS_SOURCE")
		return strings.ReplaceAll(apitest.DecodeBody[apitest.RefusalAnswer](t, response).Error, head, "HEAD")
	}
	unknown := refusal(rig.top+"/comment/"+uuid.NewString(), "bob")
	for _, head := range []string{hidden, deleted, elsewhere, requirement.Address, rig.top, "not an address"} {
		if got := refusal(head, "bob"); got != unknown {
			t.Errorf("a mark on %s is refused with\n%s\nand one on an unknown comment with\n%s\nwant the same words", head, got, unknown)
		}
	}
	if got := refusal(hidden, "alice"); got != unknown {
		t.Errorf("alice's mark on the comment she keeps is refused with\n%s\nwant\n%s", got, unknown)
	}
	refusal(question, "alice", "of", "answer")
	rig.refused("of: answer on a comment", rig.send("alice", markOp(post, "of", "answer")), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	rig.refused("a mark with no head", rig.send("alice", map[string]any{"op": "create", "kind": "supersession"}), http.StatusBadRequest, "NODE_OPERATION_INPUT")
}

func TestARowTheReaderMayNotSeeIsNotHintedAtByAMark(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	post := rig.post("alice", "Keep the order.", rig.top, "")
	hidden := testserver.SeedAuthorOnlyComment(t, rig.database, rig.issue, model.Actor{Kind: "user", ID: "alice"}, "A remark alice keeps.")
	apitest.SeedExec(t, rig.database, "stand the kept remark under the post", `update comments set reply_to = $2::uuid where id = $1::uuid`, hidden, idOf(post))
	mark := rig.mark("the agent marks the post", nodeOperationsAgent, post)

	alice, bob := rig.read("alice"), rig.read("bob")
	if node, listed := alice.nodes[rig.top+"/comment/"+hidden]; !listed || node.Superseded == nil || node.Superseded.By != idOf(mark.Address) {
		t.Errorf("alice reads her own remark %+v (listed %t), want it superseded with the post", node, listed)
	}
	if strings.Contains(bob.raw, hidden) || strings.Contains(bob.raw, "A remark alice keeps.") {
		t.Errorf("bob's read names the remark alice keeps: %s", bob.raw)
	}
	var members map[string]json.RawMessage
	for _, node := range decodeNodes(t, bob.raw) {
		if string(node["id"]) == `"`+idOf(post)+`"` {
			members = node
		}
	}
	for field, keys := range map[string][]string{"supersession": {"at", "by", "id", "revision", "state"}, "superseded": {"by", "state"}} {
		var held map[string]json.RawMessage
		if err := json.Unmarshal(members[field], &held); err != nil {
			t.Fatalf("decode %s %s: %v", field, members[field], err)
		}
		var got []string
		for key := range held {
			got = append(got, key)
		}
		if slices.Sort(got); !slices.Equal(got, keys) {
			t.Errorf("bob's head reads %s with the members %q, want %q and no count of the branch", field, got, keys)
		}
	}
}

func decodeNodes(t *testing.T, raw string) []map[string]json.RawMessage {
	t.Helper()
	var read struct {
		Nodes []map[string]json.RawMessage `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(raw), &read); err != nil {
		t.Fatalf("decode the conversation: %v", err)
	}
	return read.Nodes
}

func TestACycleOrADeletedRowInTheLinksEndsTheBranch(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	first := rig.post("alice", "One.", rig.top, "")
	second := rig.post("alice", "Two.", "", first)
	third := rig.post("alice", "Three.", "", second)
	below := rig.post("alice", "Below three.", third, "")
	loose := rig.post("alice", "Loose.", rig.top, "")
	link := func(what, kind, from, to string) {
		t.Helper()
		apitest.SeedExec(t, rig.database, what, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('comment', $1, $2, 'comment', $3, now(), '{"kind":"user","id":"alice"}', 0, true)`, idOf(from), kind, idOf(to))
	}
	link("the first row answers the third", "responds_to", first, third)
	link("the loose row answers a row that is not stored", "responds_to", loose, rig.top+"/comment/"+uuid.NewString())

	mark := rig.mark("mark the second row", nodeOperationsAgent, second)
	rig.superseded("around the cycle", mark.Address, graphstore.StateSettled, first, second, third, below)
	for _, row := range []string{third, second} {
		apitest.WantStatus(t, "delete "+row, apitest.DispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/comments/"+idOf(row), nil, "alice"), http.StatusOK)
	}
	rig.superseded("with a deleted head and a deleted row in the links", mark.Address, graphstore.StateSettled, first, third, below)
	gone := rig.write("alice rejects the mark of the deleted head", "alice", nodeOp("delete", mark))[0]
	rig.refused("a restore under a deleted head", rig.send("alice", nodeOp("restore", gone)), http.StatusBadRequest, "NODE_NEEDS_SOURCE")

	inner := rig.requirement("alice", below)
	outer := rig.requirement("alice", loose)
	for from, to := range map[string]string{inner.Address: outer.Address, outer.Address: inner.Address} {
		apitest.SeedExec(t, rig.database, "stand two requirements under each other", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('requirement', $1, 'part_of', 'requirement', $2, now(), '{"kind":"user","id":"alice"}', 0, true)`, idOf(from), idOf(to))
	}
	rig.read("bob")
	rig.mark("mark a row beside the loop", nodeOperationsAgent, loose)
	rig.read("bob")
}

func TestARowInSeveralBranchesNamesTheNearestMarkThatHoldsElseTheNearestThatWaits(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	outerPost := rig.post("alice", "Outer.", rig.top, "")
	innerPost := rig.post("alice", "Inner.", outerPost, "")
	requirement := rig.requirement("alice", innerPost)
	by := func(when, address, mark, state string) {
		t.Helper()
		if got := rig.read("bob").nodes[address].Superseded; got == nil || got.By != idOf(mark) || got.State != state {
			t.Errorf("%s: %s reads superseded %+v, want %s by %s", when, address, got, state, mark)
		}
	}
	thirdPost := rig.post("alice", "Outermost.", rig.top, "")
	rig.write("alice puts the outer post under another", "alice", map[string]any{"op": "move", "node": outerPost, "under": thirdPost})
	inner := rig.mark("mark the inner post", nodeOperationsAgent, innerPost)
	outer := rig.mark("mark the outer post", nodeOperationsAgent, outerPost)
	outermost := rig.mark("mark the outermost post", nodeOperationsAgent, thirdPost)
	by("all wait", requirement.Address, inner.Address, graphstore.StateProposed)
	by("all wait", outerPost, outer.Address, graphstore.StateProposed)
	by("all wait", thirdPost, outermost.Address, graphstore.StateProposed)
	settled := rig.write("alice agrees to the outer", "alice", nodeOp("settle", outer))[0]
	by("the outer holds", requirement.Address, outer.Address, graphstore.StateSettled)
	if head := rig.read("bob").nodes[innerPost].Supersession; head == nil || head.ID != idOf(inner.Address) || head.State != graphstore.StateProposed {
		t.Errorf("the inner head reads its mark %+v, want its own, still waiting", head)
	}
	rig.write("alice agrees to the inner", "alice", nodeOp("settle", inner))
	by("both hold", requirement.Address, inner.Address, graphstore.StateSettled)
	rig.write("alice takes back the outer", "alice", nodeOp("unsettle", settled))
	by("the inner holds", requirement.Address, inner.Address, graphstore.StateSettled)
	by("the inner holds", outerPost, outer.Address, graphstore.StateProposed)
}

func TestAMarkNotifiesLikeARequirementsStateAndGoesIntoNoThread(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	post := rig.post("alice", "Keep the order.", rig.top, "")
	rig.requirement("alice", post)
	events := func() int64 {
		return apitest.CountRows(t, rig.database, `select count(*) from events where issue_key = $1`, rig.issue)
	}
	last := func(when string) nodeChangedRow {
		t.Helper()
		logged := nodeChangedEvents(t, rig.database, rig.issue)
		return logged[len(logged)-1]
	}
	before := events()
	mark := rig.mark("the agent marks", nodeOperationsAgent, post)
	byAgent := last("the agent's mark")
	if got, want := describeAll(byAgent.payload.Nodes), []string{"proposed supersession none->proposed under " + post}; !slices.Equal(got, want) || !byAgent.quiet || byAgent.notify {
		t.Errorf("the agent's mark: event %q, notify %t, quiet %t; want %q, quiet", got, byAgent.notify, byAgent.quiet, want)
	}
	rig.write("alice agrees", "alice", nodeOp("settle", mark))
	byPerson := last("alice's agreement")
	if got, want := describeAll(byPerson.payload.Nodes), []string{"accepted supersession proposed->settled under " + post}; !slices.Equal(got, want) || byPerson.quiet || !byPerson.notify {
		t.Errorf("alice's agreement: event %q, notify %t, quiet %t; want %q, notifying", got, byPerson.notify, byPerson.quiet, want)
	}
	if got := events() - before; got != 2 {
		t.Errorf("a mark and its agreement appended %d events, want 2: each its node.changed and no more", got)
	}
}

func TestAnEventOfAMarkNamesTheAnswerItSupersedesAndAnAgentAnswersUnderItsHead(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	question, answered := rig.ask("Shall it wait?", rig.top, ""), rig.ask("Shall it order?", rig.top, "")
	rig.answer(answered, "Yes.", nil)
	comment, message := rig.post("alice", "Keep the order.", rig.top, ""), rig.source()
	for _, head := range []struct {
		name, address string
		extra         []any
		fields        map[string]string
	}{
		{"an ask", question, nil, nil},
		{"an answer", answered, []any{"of", "answer"}, map[string]string{"of": "answer"}},
		{"a comment", comment, nil, nil},
		{"a message", message, nil, nil},
	} {
		told := func(act string) {
			t.Helper()
			logged := nodeChangedEvents(t, rig.database, rig.issue)
			nodes := logged[len(logged)-1].payload.Nodes
			under := strings.Replace(head.address, "/message/", "/comment/", 1)
			if len(nodes) != 1 || nodes[0].Act != act || nodes[0].Under != under || !maps.Equal(nodes[0].Fields, head.fields) {
				t.Errorf("a mark on %s: event %+v, want one node: %s under %s with the fields %v", head.name, nodes, act, under, head.fields)
			}
			body := map[string]any{"body": "What of " + act + "?"}
			if head.address == message {
				body["in_reply_to"] = idOf(message)
				rig.message(nodeOperationsAgent, body)
				return
			}
			body["under"] = head.address
			rig.comment(nodeOperationsAgent, body)
		}
		mark := rig.mark("the agent marks "+head.name, nodeOperationsAgent, head.address, head.extra...)
		told(model.NodeActProposed)
		mark = rig.write("alice agrees", "alice", nodeOp("settle", mark))[0]
		told(model.NodeActAccepted)
		mark = rig.write("alice takes it back", "alice", nodeOp("unsettle", mark))[0]
		told(model.NodeActProposed)
		mark = rig.write("alice rejects it", "alice", nodeOp("delete", mark))[0]
		told(model.NodeActRejected)
		rig.write("alice restores it", "alice", nodeOp("restore", mark))
		told(model.NodeActRestored)
	}
}

func TestConversationNodesCountsNoMarkAndKeepsASupersededRequirement(t *testing.T) {
	t.Parallel()
	rig := newSupersessionRig(t)
	holds := func(when, want string) {
		t.Helper()
		for _, target := range issueReadsOfConversationNodes(rig.issue) {
			response := apitest.WantStatus(t, "read "+target, apitest.DispatchRequest(t, rig.handler, http.MethodGet, target, nil, "bob"), http.StatusOK)
			if got := string(apitest.DecodeBody[map[string]json.RawMessage](t, response)["conversation_nodes"]); got != want {
				t.Errorf("%s: GET %s answers conversation_nodes %s, want %s", when, target, got, want)
			}
		}
	}
	post := rig.post("alice", "Keep the order.", rig.top, "")
	mark := rig.mark("alice marks", "alice", post)
	holds("with a mark alone", "false")
	rig.write("alice agrees", "alice", nodeOp("settle", mark))
	rig.requirement("alice", post)
	holds("with a superseded requirement", "true")
}

func TestATreeWithNoMarkCostsNoStatementMore(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: counter})
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := supersessionRig{nodeOperationsRig: nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}, top: "dispatch://" + issue.Key}
	post := rig.post("alice", "Keep the order.", rig.top, "")
	statements := func() []string {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+rig.issue+"/tree?view=conversation", nil, "bob")
		counter.Take()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		apitest.WantStatus(t, "read the conversation", response, http.StatusOK)
		return counter.Take()
	}
	statements()
	unmarked := statements()
	t.Logf("a read of a tree with no mark sends %d statements", len(unmarked))
	rig.mark("the agent marks", nodeOperationsAgent, post)
	marked := statements()
	t.Logf("a read of a tree with a mark sends %d statements", len(marked))
	if len(marked) != len(unmarked)+1 {
		t.Errorf("a read of a tree with a mark sends %d statements and one with none %d, want one more for the marks", len(marked), len(unmarked))
	}
	readsMarks := func(statement string) bool { return strings.Contains(statement, "marks as materialized") }
	if !slices.ContainsFunc(marked, readsMarks) || slices.ContainsFunc(unmarked, readsMarks) {
		t.Errorf("the marks are read with a mark: %t, and with none: %t; want only the first",
			slices.ContainsFunc(marked, readsMarks), slices.ContainsFunc(unmarked, readsMarks))
	}
}
