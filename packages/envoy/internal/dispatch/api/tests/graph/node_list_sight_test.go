//go:build testhooks

package graph_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type nodeListPage struct {
	Items []struct {
		Ref       string     `json:"ref"`
		Kind      string     `json:"kind"`
		ID        string     `json:"id"`
		Address   string     `json:"address"`
		State     string     `json:"state"`
		CreatedAt *time.Time `json:"created_at"`
	} `json:"items"`
	Total int     `json:"total"`
	Next  *string `json:"next"`
}

func nodeListAnswer(t *testing.T, answer *httptest.ResponseRecorder) nodeListPage {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("the list of nodes answers %d %s, want 200", answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[nodeListPage](t, answer)
}

func placeIn(t *testing.T, next string) []byte {
	t.Helper()
	address, err := url.Parse(next)
	if err != nil {
		t.Fatal(err)
	}
	place, err := base64.RawURLEncoding.DecodeString(address.Query().Get("page_token"))
	if err != nil || len(place) == 0 {
		t.Fatalf("the address of the next page %s holds no place: %v", next, err)
	}
	return place
}

// TestANodeListPagesPastTheNodesThatItsReaderMayNotSee has three nodes in each list, and keeps the middle one
// for its author. The author's own walk shows that the middle one is there to be left out.
func TestANodeListPagesPastTheNodesThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", "RSN")

	type node struct{ kind, id string }
	var constraints, lenses, findings, risks, comments, decisions [3]node
	for index := range 3 {
		written := rig.Post("/constraints", map[string]any{"standard": fmt.Sprintf("Rule %d", index), "reference": "its page"}, "alice")
		apitest.WantStatus(t, "write a constraint", written, http.StatusCreated)
		constraints[index] = node{graphstore.KindConstraint, apitest.DecodeBody[issues.ConstraintReadForTest](t, written).ID}

		lens := rig.Invoke(rig.Paragraph, graphstore.LensKindPreMortem, "alice", map[string]any{"findings": []string{fmt.Sprintf("Finding %d", index)}})
		lenses[index] = node{graphstore.KindLens, lens.ID}
		findings[index] = node{refs.BlockNodeKind, strings.Replace(strings.TrimPrefix(lens.Findings[0].Address, "dispatch://"), "#b-", "#", 1)}
		risked := rig.Post("/risks", map[string]any{
			"lens": lens.Address, "heading": fmt.Sprintf("Risk %d", index), "early_warning": "Errors climb.", "prevention": "Keep a replica.",
		}, "alice")
		apitest.WantStatus(t, "write a risk", risked, http.StatusCreated)
		risks[index] = node{graphstore.KindRisk, apitest.DecodeBody[issues.RiskWrittenForTest](t, risked).ID}

		comments[index] = node{graphstore.KindComment, apitest.CreateThreadComment(t, rig.Handler, rig.Issue, map[string]any{"body": fmt.Sprintf("Remark %d", index)}, "dave").ID}
		name := fmt.Sprintf("decided-%d.md", index)
		apitest.UploadAs(t, rig.Handler, rig.Issue, name, fmt.Sprintf(":::decision{#d%d}\nDecision %d.\n:::\n", index, index), "alice")
		document := apitest.ReadDecisionDocument(t, rig.Database, rig.Issue, strings.ReplaceAll(name, ".", "-"))
		decisions[index] = node{refs.BlockNodeKind, document.Address(fmt.Sprintf("d%d", index))}
	}
	apitest.SeedExec(t, rig.Database, "the constraints proposed", `update graph_nodes set state = 'proposed' where kind = 'constraint'`)
	for _, hidden := range [...][3]node{constraints, lenses, findings, risks, comments, decisions} {
		apitest.SeedExec(t, rig.Database, "keep "+hidden[1].id+" for its author",
			`update graph_nodes set visibility = 'author' where kind = $1 and id = $2`, hidden[1].kind, hidden[1].id)
		if kept := apitest.CountRows(t, rig.Database, `select count(*) from graph_nodes where kind = $1 and id = $2 and visibility = 'author'`,
			hidden[1].kind, hidden[1].id); kept != 1 {
			t.Fatalf("%d nodes %v are kept for their author, want 1", kept, hidden[1])
		}
	}

	issue := "issue=" + rig.Issue
	for _, list := range []struct {
		name, query, author string
		readers             []string
		nodes               [3]node
	}{
		{"constraints", issue + "&kind=constraint", "alice", []string{"bob", apitest.AccessRestricted}, constraints},
		{"lenses", issue + "&kind=lens", "alice", []string{"bob", apitest.AccessRestricted}, lenses},
		{"findings", issue + "&kind=finding", "alice", []string{"bob", apitest.AccessRestricted}, findings},
		{"risks", issue + "&kind=risk", "alice", []string{"bob", apitest.AccessRestricted}, risks},
		{"decisions", issue + "&kind=decision", "alice", []string{"bob", apitest.AccessRestricted}, decisions},
		{"proposed nodes", issue + "&state=proposed", "alice", []string{"bob", apitest.AccessRestricted}, constraints},
		{"lenses on a block", "on=" + url.QueryEscape(rig.Paragraph), "alice", []string{"bob"}, lenses},
		{"a person's nodes", "person=dave", "dave", []string{"bob"}, comments},
	} {
		walk := func(reader string) (ids []string, hiddenAt time.Time) {
			t.Helper()
			address := "/api/v2/nodes?" + list.query + "&limit=1"
			for address != "" {
				answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, address, nil, reader)
				page := nodeListAnswer(t, answer)
				if len(page.Items) != 1 {
					t.Fatalf("%s: GET %s as %s holds %d nodes, want one: %s", list.name, address, reader, len(page.Items), answer.Body.String())
				}
				want := 3
				if reader != list.author {
					want = 2
					if strings.Contains(answer.Body.String(), list.nodes[1].id) {
						t.Errorf("%s: GET %s names the node kept for %s to %s: %s", list.name, address, list.author, reader, answer.Body.String())
					}
				}
				if page.Total != want {
					t.Errorf("%s: GET %s counts %d nodes for %s, want %d", list.name, address, page.Total, reader, want)
				}
				item := page.Items[0]
				if ids = append(ids, item.ID); item.ID == list.nodes[1].id {
					hiddenAt = *item.CreatedAt
				}
				if address = ""; page.Next != nil {
					address = *page.Next
					if !bytes.Contains(placeIn(t, address), []byte(item.ID)) {
						t.Errorf("%s: the next page of %s does not begin behind the node %s that the page ends with", list.name, reader, item.ID)
					}
				}
			}
			return ids, hiddenAt
		}
		every, hiddenAt := walk(list.author)
		if want := []string{list.nodes[2].id, list.nodes[1].id, list.nodes[0].id}; !slices.Equal(every, want) {
			t.Errorf("%s: %s walks %v, want all three, the newest first: %v", list.name, list.author, every, want)
			continue
		}
		for _, reader := range list.readers {
			if seen, _ := walk(reader); !slices.Equal(seen, []string{every[0], every[2]}) {
				t.Errorf("%s: %s walks %v, want the two nodes beside the one kept for %s: %v", list.name, reader, seen, list.author, every)
			}
			first := nodeListAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?"+list.query+"&limit=1", nil, reader))
			if at := binary.AppendVarint(nil, hiddenAt.UnixMicro()); first.Next == nil || bytes.Contains(placeIn(t, *first.Next), at) {
				t.Errorf("%s: the address of %s's second page is %v, want one that does not say when the hidden node was made", list.name, reader, first.Next)
			}
		}
	}
}

func TestAnAddressOfAHiddenNodeReadsAsOneThatNamesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	kept := rig.Post("/constraints", map[string]any{"standard": "A rule she keeps", "reference": "her notes", "visibility": graphstore.VisibilityAuthor}, "alice")
	apitest.WantStatus(t, "write a constraint for its author", kept, http.StatusCreated)
	shown := rig.Post("/constraints", map[string]any{"standard": "A rule for all", "reference": "its page"}, "alice")
	apitest.WantStatus(t, "write a constraint for all", shown, http.StatusCreated)
	hidden, seen := apitest.DecodeBody[issues.ConstraintReadForTest](t, kept).Address, apitest.DecodeBody[issues.ConstraintReadForTest](t, shown).Address
	missing := "dispatch://constraint/" + uuid.NewString()

	read := func(reader string, addresses ...string) (items []json.RawMessage, page nodeListPage) {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?"+url.Values{"ref": addresses}.Encode(), nil, reader)
		return apitest.DecodeBody[struct{ Items []json.RawMessage }](t, answer).Items, nodeListAnswer(t, answer)
	}
	asked := []string{hidden, seen, missing, seen}
	items, page := read("bob", asked...)
	var order []string
	for _, item := range page.Items {
		order = append(order, item.Ref)
	}
	if want := []string{seen, seen, hidden, missing}; page.Total != len(asked) || !slices.Equal(order, want) {
		t.Fatalf("bob reads %d of %v, want one item for each address he sent, those that name nothing last, each kind in the order he sent them: %v", page.Total, order, want)
	}
	idOf := func(address string) string { return address[strings.LastIndex(address, "/")+1:] }
	if ofHidden := strings.ReplaceAll(string(items[2]), idOf(hidden), idOf(missing)); ofHidden != string(items[3]) || page.Items[2].State != graphstore.StateGone {
		t.Errorf("bob reads the address of a node kept for alice as %s, and one that names nothing as %s; want the same item, gone", items[2], items[3])
	}
	if _, own := read("alice", hidden); own.Items[0].State != graphstore.StateLive || own.Items[0].CreatedAt == nil {
		t.Errorf("alice reads her own node as %+v, want it live", own.Items[0])
	}

	var paged []string
	for address := "/api/v2/nodes?" + (url.Values{"ref": asked, "limit": {"1"}}).Encode(); address != ""; {
		one := nodeListAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, address, nil, "bob"))
		if len(one.Items) != 1 || one.Total != len(asked) || len(paged) == len(asked) {
			t.Fatalf("after %v bob reads %s as %+v, want one item of %d", paged, address, one, len(asked))
		}
		paged, address = append(paged, one.Items[0].Ref), ""
		if one.Next != nil {
			address = *one.Next
		}
	}
	if !slices.Equal(paged, order) {
		t.Errorf("bob reads one address to a page as %v, want the order of the whole answer: %v", paged, order)
	}

	lensesOn := func(reader, address string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?"+url.Values{"on": {address}}.Encode(), nil, reader)
	}
	apitest.WantStatus(t, "alice asks for the lenses on her own node", lensesOn("alice", hidden), http.StatusOK)
	ofHidden, ofMissing := lensesOn("bob", hidden), lensesOn("bob", missing)
	apitest.RequireRefused(t, ofMissing, http.StatusNotFound, "NODE_NOT_FOUND", "the lenses on a node that is not there")
	if want := strings.ReplaceAll(ofMissing.Body.String(), idOf(missing), idOf(hidden)); ofHidden.Code != ofMissing.Code || ofHidden.Body.String() != want {
		t.Errorf("bob asks for the lenses on a node kept for alice: %d %s, want the answer of one that is not there: %d %s",
			ofHidden.Code, ofHidden.Body.String(), ofMissing.Code, want)
	}
	apitest.RequireRefused(t, lensesOn("alice", "dispatch://person/alice"), http.StatusNotFound, "NODE_NOT_FOUND", "the lenses on a kind that none stands on")
}

func TestALimitedMemberAsksForNodesByAnIssueAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", "RSN")
	spec, nothing := url.QueryEscape(rig.Spec), url.QueryEscape("dispatch://RSN-404/spec")
	for _, asked := range []struct{ query, today string }{
		{"ref=" + spec, "/api/v2/reference-targets?ref=" + spec},
		{"ref=" + nothing, "/api/v2/reference-targets?ref=" + nothing},
		{"on=" + spec, "/api/v2/lenses?on=" + spec},
		{"on=" + nothing, "/api/v2/lenses?on=" + nothing},
		{"person=" + apitest.AccessRestricted, "/api/v1/people/" + apitest.AccessRestricted + "/nodes"},
		{"person=nobody-at-all", "/api/v1/people/nobody-at-all/nodes"},
	} {
		today := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, asked.today, nil, apitest.AccessRestricted)
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?"+asked.query, nil, apitest.AccessRestricted)
		if answer.Code != http.StatusForbidden || apitest.ResponseCode(t, answer) != "RESTRICTED_MEMBER" ||
			today.Code != answer.Code || apitest.ResponseCode(t, today) != "RESTRICTED_MEMBER" {
			t.Errorf("a limited member reads /api/v2/nodes?%s as %d %s, and %s as %d %s; want 403 RESTRICTED_MEMBER of both",
				asked.query, answer.Code, answer.Body.String(), asked.today, today.Code, today.Body.String())
		}
	}
	for _, query := range []string{"kind=constraint", "kind=decision", "kind=risk", "kind=finding", "kind=lens", "state=proposed"} {
		nodeListAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?issue="+rig.Issue+"&"+query, nil, apitest.AccessRestricted))
	}
}

func TestAnAgentAsksForEveryNodeButAPersons(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	spec := url.QueryEscape(rig.Spec)
	for _, query := range []string{"ref=" + spec, "issue=" + rig.Issue + "&kind=lens", "issue=" + rig.Issue + "&state=proposed", "on=" + spec} {
		nodeListAnswer(t, apitest.DispatchRequestBearer(t, rig.Handler, "/api/v2/nodes?"+query))
	}
	today := apitest.DispatchRequestBearer(t, rig.Handler, "/api/v1/people/alice/nodes")
	answer := apitest.DispatchRequestBearer(t, rig.Handler, "/api/v2/nodes?person=alice")
	if answer.Code != today.Code || answer.Code < 400 || apitest.ResponseCode(t, answer) != apitest.ResponseCode(t, today) {
		t.Errorf("an agent reads a person's nodes as %d %s, want the refusal of today's read: %d %s", answer.Code, answer.Body.String(), today.Code, today.Body.String())
	}
}

func TestAHiddenIssuesNodesAnswerAsThoseOfNoIssue(t *testing.T) {
	t.Parallel()
	rig := &testserver.IdentityRig{BrokerTokenRig: *testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: testserver.NewIdentityListener(t)})}
	hidden := apitest.CreateInteractionIssue(t, rig.Handler, "HIDE", "The issue of a private project", "# Spec\n\nA passage.\n").Key
	apitest.CreateInteractionIssue(t, rig.Handler, "OPEN", "The issue that everyone sees", "# Spec\n\nA passage.\n")
	testserver.SeedMember(t, rig.Database, rig.Deps, "alice", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", "OPEN")
	apitest.SeedExec(t, rig.Database, "the private project", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
	const missing, token = "HIDE-404", "a-token-for-another-project"
	caller := testserver.NewBrokerCaller(t)
	proof := apitest.LiveNamedToken(caller.Jkt)
	proof.Projects = []string{"OPEN"}
	rig.Broker.Says(token, proof)

	as := func(login string) func(address string) *httptest.ResponseRecorder {
		return func(address string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, address, nil, login)
		}
	}
	for _, query := range []string{"kind=constraint", "kind=decision", "kind=decision&view=spec-marks", "kind=risk", "kind=finding", "kind=lens", "state=proposed",
		"kind=block", "kind=lens&page_token=no-place", "", "kind=lens&state=proposed", "kind=lens&limit=0"} {
		address := func(issue string) string { return "/api/v2/nodes?issue=" + issue + "&" + query }
		if answer := as("alice")(address(hidden)); answer.Code == http.StatusNotFound {
			t.Errorf("GET %s as alice, who sees the issue: %d %s", address(hidden), answer.Code, answer.Body.String())
		}
		for _, reader := range []struct {
			name string
			send func(address string) *httptest.ResponseRecorder
		}{
			{"a full member", as("bob")}, {"a limited member", as(apitest.AccessRestricted)},
			{"a token for another project", func(address string) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, http.MethodGet, address, token, nil))
			}},
		} {
			ofHidden, ofMissing := reader.send(address(hidden)), reader.send(address(missing))
			if ofHidden.Code != ofMissing.Code || strings.ReplaceAll(ofHidden.Body.String(), hidden, missing) != ofMissing.Body.String() {
				t.Errorf("%s asks with %q: the hidden issue answers %d %s, and a missing one %d %s; want the same",
					reader.name, query, ofHidden.Code, ofHidden.Body.String(), ofMissing.Code, ofMissing.Body.String())
			}
			if ofHidden.Code == http.StatusOK {
				t.Errorf("%s asks with %q and reads the hidden issue: %s", reader.name, query, ofHidden.Body.String())
			}
		}
	}
}
