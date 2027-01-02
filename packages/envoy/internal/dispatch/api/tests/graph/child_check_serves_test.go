//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (r nodeOperationsRig) sourceIn(issue string) string {
	r.t.Helper()
	return "dispatch://" + issue + "/message/" + r.item("message", "/api/v1/issues/"+issue+"/messages",
		map[string]any{"body": "Every write keeps its order."}, "alice")
}

func (r nodeOperationsRig) checkIn(issue, login, words, under string, serves ...string) *httptest.ResponseRecorder {
	r.t.Helper()
	op := map[string]any{
		"op": "create", "kind": "check", "text": words, "serves": serves,
		"fields": map[string]string{"when": "after_merge"},
	}
	if under != "" {
		op["under"] = under
	}
	return r.sendTo(issue, login, op)
}

func (r nodeOperationsRig) checkMade(what, issue, login, words, under string, serves ...string) nodeOperationAnswer {
	r.t.Helper()
	response := r.checkIn(issue, login, words, under, serves...)
	if response.Code != http.StatusOK {
		r.t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[nodeOperationsAnswer](r.t, response).Nodes[0]
}

func conversationNodeOf(t *testing.T, nodes []displaymodel.IssueTreeNode, address string) displaymodel.IssueTreeNode {
	t.Helper()
	named := addressedNode(address)
	for _, node := range nodes {
		if node.Kind == named.Kind && node.ID == named.ID {
			return node
		}
	}
	t.Fatalf("the conversation lists no %s", address)
	return displaymodel.IssueTreeNode{}
}

func servingAddresses(node displaymodel.IssueTreeNode) []string {
	addresses := make([]string, len(node.DescendantChecks))
	for index, check := range node.DescendantChecks {
		addresses[index] = check.Address
	}
	return addresses
}

func statementWords(check displaymodel.IssueTreeServingCheck) []string {
	words := make([]string, len(check.Statements))
	for index, statement := range check.Statements {
		words[index] = statement.Address + " " + statement.Text
	}
	return words
}

func conversationBody(t *testing.T, handler http.Handler, issue, login string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/tree?view=conversation", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read the conversation of %s as %s: status=%d body=%s", issue, login, response.Code, response.Body.String())
	}
	return response.Body.String()
}

// A check of an issue below serves a requirement of an issue above it, and the tree of the issue
// above draws that check under each of its requirements the check serves, in the order the checks
// were made, with the address and words of each requirement it serves, whether of the issue above
// or of its own issue, and the address of the node it stands under in its own issue. A check of
// the issue itself is no such row: it is a node of the tree. The issue below keeps its own place
// for the check, under a source of its own.
// If this test fails because it is brittle, delete it.
func TestACheckBelowServesAStatementAboveAndTheTreeDrawsItUnderEachOne(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	first := rig.requirement("alice", source)
	second := rig.create("the second requirement", "alice", map[string]any{
		"kind": "requirement", "text": "Reads see the **newest** write.", "under": source})
	own := rig.check("alice", first.Address)
	child := rig.newIssue("an issue under it", map[string]string{
		"project": "TREE", "title": "A tree under it", "spec": "Its spec.\n", "parent": rig.issue})
	under := rig.newIssue("an issue two below", map[string]string{
		"project": "TREE", "title": "A tree two below", "spec": "Its spec.\n", "parent": child})
	childSource := rig.sourceIn(child)
	statement := rig.requirementIn(child, "The child's **own** statement.")
	below := rig.checkMade("a check of the issue below serving both requirements above and one of its own", child, "alice",
		"The page draws **both** statements.", childSource, first.Address, second.Address, statement)
	deeper := rig.checkMade("a check two issues below serving the first requirement", under, "alice",
		"The page draws the first statement.", rig.sourceIn(under), first.Address)

	nodes := conversationOf(t, rig.handler, rig.issue, "alice")
	firstNode := conversationNodeOf(t, nodes, first.Address)
	if got, want := servingAddresses(firstNode), []string{below.Address, deeper.Address}; !slices.Equal(got, want) {
		t.Errorf("the first requirement is served by %v, want %v in the order they were made", got, want)
	}
	secondNode := conversationNodeOf(t, nodes, second.Address)
	if got, want := servingAddresses(secondNode), []string{below.Address}; !slices.Equal(got, want) {
		t.Errorf("the second requirement is served by %v, want %v", got, want)
	}
	item := firstNode.DescendantChecks[0]
	if item.Issue != child || item.Text != "The page draws **both** statements." || item.State != graphstore.StateSettled ||
		item.Revision == "" || item.MadeAt == nil || len(item.Author) != 1 || item.Attributes["when"] != "after_merge" {
		t.Errorf("the check of the issue below reads %+v, want the check of %s with its words, state, revision, author and fields", item, child)
	}
	if got, want := item.Serves, []string{first.Address, second.Address, statement}; !slices.Equal(got, want) {
		t.Errorf("the check of the issue below serves %v, want %v", got, want)
	}
	if got, want := statementWords(item), []string{
		first.Address + " Writes keep their order.",
		second.Address + " Reads see the **newest** write.",
		statement + " The child's **own** statement.",
	}; !slices.Equal(got, want) {
		t.Errorf("the check of the issue below names the statements %v, want %v", got, want)
	}
	if want := strings.Replace(childSource, "/message/", "/comment/", 1); item.Parent != want {
		t.Errorf("the check of the issue below stands under %q, want the message of its own issue, %q", item.Parent, want)
	}
	for _, node := range nodes {
		if slices.Contains(servingAddresses(node), own.Address) {
			t.Errorf("the issue's own check %s is drawn as a check of an issue below %s", own.Address, node.ID)
		}
	}
	if node := conversationNodeOf(t, conversationOf(t, rig.handler, child, "alice"), below.Address); !slices.Equal(
		node.Serves, []string{first.Address, second.Address, statement}) {
		t.Errorf("the check stands in %s's own tree serving %v, want both requirements above", child, node.Serves)
	}
}

var anyID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// A check's serves names a requirement that is not gone, of the check's own issue or of an issue
// above it that the writer reads. A requirement of an unrelated issue, of an issue below, one that
// is gone, one no node holds and one of an issue above that the writer may not read are refused in
// the same words. A check that serves a requirement above alone needs an under of its own issue.
// If this test fails because it is brittle, delete it.
func TestACheckServesNoRequirementOutsideItsOwnIssueAndTheIssuesAboveIt(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	above := rig.requirement("alice", rig.source())
	child := rig.newIssue("an issue under it", map[string]string{
		"project": "TREE", "title": "A tree under it", "spec": "Its spec.\n", "parent": rig.issue})
	sibling := rig.newIssue("another issue of the project", map[string]string{
		"project": "TREE", "title": "Another tree", "spec": "Another spec.\n"})
	hidden := apitest.CreateInteractionIssue(t, rig.handler, "ELSE", "A tree of another project", "Its spec.\n")
	across := rig.newIssue("an issue under one of another project", map[string]string{
		"project": "TREE", "title": "A tree under another project's", "spec": "Its spec.\n", "parent": hidden.Key})
	unseen := rig.requirementIn(hidden.Key, "The other project keeps its own statements.")
	gone := rig.requirement("alice", rig.source())
	rig.write("delete a requirement of the issue above", "alice", nodeOp("delete", gone))
	apitest.SeedExec(t, rig.database, "make the other project alice's own",
		`update projects set owner = 'alice', visibility = 'private' where key = 'ELSE'`)

	words := map[string]string{}
	for _, row := range []struct{ name, issue, login, serves string }{
		{"a requirement of an unrelated issue", child, "alice", rig.requirementIn(sibling, "A statement of another tree.")},
		{"a requirement of the issue below", rig.issue, "alice", rig.requirementIn(child, "A statement of the tree below.")},
		{"a requirement that is gone", child, "alice", gone.Address},
		{"a requirement no node holds", child, "alice", "dispatch://requirement/" + uuid.NewString()},
		{"a requirement of an issue above that the writer may not read", across, "bob", unseen},
	} {
		response := rig.checkIn(row.issue, row.login, "It runs.", rig.sourceIn(row.issue), row.serves)
		answer := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusBadRequest || answer.Code != "NODE_OPERATION_INPUT" {
			t.Fatalf("a check serving %s: status=%d code=%s (%s), want 400 NODE_OPERATION_INPUT",
				row.name, response.Code, answer.Code, answer.Error)
		}
		words[row.name] = anyID.ReplaceAllString(answer.Error, "<id>")
	}
	for name, said := range words {
		if said != words["a requirement no node holds"] {
			t.Errorf("a check serving %s is refused with %q, want the words of one no node holds, %q",
				name, said, words["a requirement no node holds"])
		}
	}
	if response := rig.checkIn(across, "alice", "It runs.", rig.sourceIn(across), unseen); response.Code != http.StatusOK {
		t.Fatalf("a check of an issue under another project's, by a writer who reads it: status=%d body=%s", response.Code, response.Body.String())
	}
	rig.refused("a check serving a requirement above with no under of its own issue",
		rig.checkIn(child, "alice", "It runs.", "", above.Address), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	rig.checkMade("a check of the issue below under a source of its own", child, "alice", "It runs.",
		rig.sourceIn(child), above.Address)
	rig.write("delete the requirement above that a check below serves", "alice", nodeOp("delete", above))
	if response := rig.send("alice", map[string]any{"op": "create", "kind": "requirement",
		"text": "The write above goes on.", "under": rig.source()}); response.Code != http.StatusOK {
		t.Fatalf("a later write of the issue above: status=%d body=%s", response.Code, response.Body.String())
	}
}

// Once the issue above deletes a requirement that checks of an issue below serve, the issue below
// takes a requirement of its own and a set of the check that serves the gone requirement beside one
// of its own issue, which keeps both links. A set that adds the gone requirement to another check is
// refused as a set that names one no node holds is.
// If this test fails because it is brittle, delete it.
func TestTheIssueBelowWritesOnOnceARequirementAboveItsChecksServeIsGone(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	above := rig.requirement("alice", rig.source())
	child := rig.newIssue("an issue under it", map[string]string{
		"project": "TREE", "title": "A tree under it", "spec": "Its spec.\n", "parent": rig.issue})
	childSource := rig.sourceIn(child)
	own := rig.requirementIn(child, "The child's own statement.")
	both := rig.checkMade("a check of the issue below serving both statements", child, "alice",
		"It runs.", childSource, above.Address, own)
	rig.checkMade("a check of the issue below serving the statement above alone", child, "alice",
		"It runs too.", childSource, above.Address)
	mine := rig.checkMade("a check of the issue below serving its own statement", child, "alice",
		"It runs as well.", childSource, own)
	rig.write("the issue above deletes the statement the checks below serve", "alice", nodeOp("delete", above))

	if response := rig.sendTo(child, "alice", map[string]any{"op": "create", "kind": "requirement",
		"text": "A write below goes on.", "under": childSource}); response.Code != http.StatusOK {
		t.Errorf("a requirement of the issue below after the statement above went: status=%d body=%s, want 200",
			response.Code, response.Body.String())
	}
	if response := rig.sendTo(child, "alice", nodeOp("set", both, "serves", []string{own, above.Address},
		"fields", map[string]string{"when": "default_branch"})); response.Code != http.StatusOK {
		t.Errorf("a set of the check below that keeps both links: status=%d body=%s, want 200",
			response.Code, response.Body.String())
	}
	missing := rig.sendTo(child, "alice", nodeOp("set", mine, "serves", []string{own, "dispatch://requirement/" + uuid.NewString()}))
	gone := rig.sendTo(child, "alice", nodeOp("set", mine, "serves", []string{own, above.Address}))
	rig.refused("a set that adds a requirement no node holds", missing, http.StatusBadRequest, "NODE_OPERATION_INPUT")
	rig.refused("a set that adds the gone statement above", gone, http.StatusBadRequest, "NODE_OPERATION_INPUT")
	said := func(response *httptest.ResponseRecorder) string {
		return anyID.ReplaceAllString(apitest.DecodeBody[apitest.RefusalAnswer](t, response).Error, "<id>")
	}
	if got, want := said(gone), said(missing); got != want {
		t.Errorf("a set adding the gone statement above is refused with %q, want the words of one no node holds, %q", got, want)
	}
}

// An issue sits at most 32 links below the issue at the top of its parent chain, and a check of an
// issue that deep serves a requirement of the top one, whose tree draws it.
// If this test fails because it is brittle, delete it.
func TestACheckAtTheDeepestIssueServesARequirementOfTheTop(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	top := rig.requirement("alice", rig.source())
	deepest := rig.issue
	for range model.IssueDepthCap {
		deepest = rig.newIssue("an issue one link further down", map[string]string{
			"project": "TREE", "title": "A tree further down", "spec": "Its spec.\n", "parent": deepest})
	}
	check := rig.checkMade("a check 32 links below serving the top requirement", deepest, "alice",
		"It runs at the bottom.", rig.sourceIn(deepest), top.Address)
	node := conversationNodeOf(t, conversationOf(t, rig.handler, rig.issue, "alice"), top.Address)
	if got, want := servingAddresses(node), []string{check.Address}; !slices.Equal(got, want) {
		t.Errorf("the top requirement is served by %v, want the check 32 links below, %v", got, want)
	}
}

// The tree of the issue above draws no check of an issue the reader may not see, none the reader
// may not see, and none that is gone, and names no requirement the reader may not see. A check
// that stands under a node the reader may not see names its issue as the node it stands under. An
// issue with none reads as it did before the member was added.
// If this test fails because it is brittle, delete it.
func TestTheTreeDrawsNoCheckBelowTheReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	statement := rig.requirement("alice", rig.source())
	child := rig.newIssue("an issue under it", map[string]string{
		"project": "TREE", "title": "A tree under it", "spec": "Its spec.\n", "parent": rig.issue})
	private := apitest.CreateInteractionIssue(t, rig.handler, "PRIV", "A tree of a project of alice's own", "Its spec.\n")
	apitest.ChangeIssue(t, rig.handler, private.Key, map[string]any{"parent": rig.issue}, "alice")
	kept := rig.checkMade("a check of the issue below, kept for its author", child, "alice",
		"Only **alice** reads this check.", rig.sourceIn(child), statement.Address)
	apitest.SeedExec(t, rig.database, "keep the check for alice",
		`update graph_nodes set visibility = 'author' where kind = 'check' and id = $1`, addressedNode(kept.Address).ID)
	withdrawn := rig.checkMade("a check of the issue below to withdraw", child, "alice",
		"The **withdrawn** check of the issue below.", rig.sourceIn(child), statement.Address)
	if response := rig.sendTo(child, "alice", nodeOp("delete", withdrawn)); response.Code != http.StatusOK {
		t.Fatalf("withdraw the check of the issue below: status=%d body=%s", response.Code, response.Body.String())
	}
	secret := rig.checkMade("a check of the issue of alice's own project", private.Key, "alice",
		"The **private** check.", rig.sourceIn(private.Key), statement.Address)
	apitest.SeedExec(t, rig.database, "make the other project alice's own",
		`update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)

	seen := conversationNodeOf(t, conversationOf(t, rig.handler, rig.issue, "alice"), statement.Address)
	if got, want := servingAddresses(seen), []string{kept.Address, secret.Address}; !slices.Equal(got, want) {
		t.Errorf("alice's read of the statement is served by %v, want %v", got, want)
	}
	body := conversationBody(t, rig.handler, rig.issue, "bob")
	hidden := conversationNodeOf(t, conversationOf(t, rig.handler, rig.issue, "bob"), statement.Address)
	if len(hidden.DescendantChecks) != 0 {
		t.Errorf("bob's read of the statement is served by %v, want none", servingAddresses(hidden))
	}
	for _, word := range []string{"served_by_descendants", "Only **alice** reads this check.", "The **private** check.",
		"The **withdrawn** check of the issue below.", addressedNode(secret.Address).ID, addressedNode(kept.Address).ID, private.Key} {
		if strings.Contains(body, word) {
			t.Errorf("bob's read of the issue above holds %q, and it holds nothing of a check or an issue bob may not see", word)
		}
	}
	alone := rig.newIssue("an issue with no issue under it", map[string]string{
		"project": "TREE", "title": "Quarterly budget reconciliation", "spec": "Its spec.\n"})
	rig.requirementIn(alone, "The read of a statement nothing below serves.")
	if body := conversationBody(t, rig.handler, alone, "alice"); strings.Contains(body, "served_by_descendants") {
		t.Errorf("the read of an issue with no check below holds served_by_descendants: %s", apitest.CutBody(body))
	}
	place := rig.requirementIn(child, "Only **alice** reads the place of this check.")
	placed := rig.checkMade("a check of the issue below under a requirement of its own", child, "alice",
		"The check under a place only alice reads.", place, place, statement.Address)
	apitest.SeedExec(t, rig.database, "keep the requirement of the issue below for alice",
		`update graph_nodes set visibility = 'author' where kind = 'requirement' and id = $1`, addressedNode(place).ID)
	for _, reader := range []struct {
		login, parent string
		statements    []string
	}{
		{"alice", place, []string{place + " Only **alice** reads the place of this check.", statement.Address + " Writes keep their order."}},
		{"bob", "dispatch://" + child, []string{statement.Address + " Writes keep their order."}},
	} {
		node := conversationNodeOf(t, conversationOf(t, rig.handler, rig.issue, reader.login), statement.Address)
		index := slices.Index(servingAddresses(node), placed.Address)
		if index < 0 || node.DescendantChecks[index].Parent != reader.parent {
			t.Fatalf("%s's read of the statement draws %+v, want the check %s standing under %s",
				reader.login, node.DescendantChecks, placed.Address, reader.parent)
		}
		if got := statementWords(node.DescendantChecks[index]); !slices.Equal(got, reader.statements) {
			t.Errorf("%s's read of the check names the statements %v, want %v", reader.login, got, reader.statements)
		}
	}
	if body := conversationBody(t, rig.handler, rig.issue, "bob"); strings.Contains(body, "Only **alice** reads the place") ||
		strings.Contains(body, addressedNode(place).ID) {
		t.Errorf("bob's read of the issue above holds the requirement only alice reads: %s", apitest.CutBody(body))
	}
}
