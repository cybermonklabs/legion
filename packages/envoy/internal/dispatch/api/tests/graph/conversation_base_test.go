//go:build testhooks

package graph_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var conversationAtBase = filepath.Join("testdata", "conversation-base")

var conversationCursor = regexp.MustCompile(`"cursor":"([A-Za-z0-9_-]+)"`)

var conversationRank = regexp.MustCompile(`"rank":"[^"]+"`)

var conversationMayWriteCriteria = regexp.MustCompile(`,"may_write_criteria":(true|false)`)

// TestAConversationWithNoCriterionReadsAsTheBase holds GET /api/v2/issues/{key}/tree?view=conversation
// of an issue that holds no criterion to the two pages testdata/conversation-base holds, which the
// server at the merge base of the change that added criteria answered: the first page's body, its
// cursor included, byte for byte, and the second page that its cursor reads. The read with
// include=criteria answers the same two pages, and the saved cursor, sent as the base server wrote
// it, reads the saved second page in either form. -update (apitest.UpdateFixtures) writes the files.
//
// The seed is one issue with a comment of alice's, a reply to it, a requirement alice wrote with a
// check that serves it, an agent's requirement alice rejected, 210 requirements an agent wrote in
// three writes, and a message of alice's with a requirement of hers under it: 217 nodes, so the
// first page holds 200 and the second 17, the message's among them. Each write's times are set to
// an instant of the write's own once it returns (stampSeedWrite), and pmdoc's block ids come from a
// counter of the test's own. The comparison replaces the uuid of each comment, message and node
// with `<uuid-n>`, and each rank, which a write makes from its own clock and the node's id, with
// `<rank-n>`, each numbered in the order of its first appearance, and writes each cursor as the JSON
// it encodes, so the ids in it are replaced too.
func TestAConversationWithNoCriterionReadsAsTheBase(t *testing.T) {
	// Not parallel: it sets pmdoc's block ID generator for the whole process
	minted := 0
	pmdoc.SetBlockIDGenerator(func() string {
		minted++
		return fmt.Sprintf("conversation-%d", minted)
	})
	defer pmdoc.SetBlockIDGenerator(nil)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	writes := 0
	write := func(what string, seed func()) {
		t.Helper()
		seed()
		writes++
		stampSeedWrite(t, database, what, referencesBaseEpoch.Add(time.Duration(writes)*time.Minute))
	}
	var issue string
	write("the issue", func() {
		issue = apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n").Key
	})
	send := func(what, login, path string, body map[string]any, status int) []byte {
		t.Helper()
		var response *httptest.ResponseRecorder
		if login == nodeOperationsAgent {
			body["actor"] = apitest.SessionActor()
			response = apitest.SessionRequest(t, handler, http.MethodPost, path, body)
		} else {
			response = apitest.DispatchRequest(t, handler, http.MethodPost, path, body, login)
		}
		if response.Code != status {
			t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
		}
		return response.Body.Bytes()
	}
	post := func(what, login, kind string, body map[string]any) string {
		t.Helper()
		var posted struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(send(what, login, "/api/v1/issues/"+issue+"/"+kind+"s", body, http.StatusCreated), &posted); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return "dispatch://" + issue + "/" + kind + "/" + posted.ID
	}
	nodes := func(what, login string, ops ...map[string]any) []nodeOperationAnswer {
		t.Helper()
		var answer nodeOperationsAnswer
		if err := json.Unmarshal(send(what, login, "/api/v2/issues/"+issue+"/node-operations", map[string]any{"ops": ops}, http.StatusOK), &answer); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return answer.Nodes
	}
	var comment, message string
	var settled, rejected nodeOperationAnswer
	write("alice's comment", func() {
		comment = post("alice's comment", "alice", "comment", map[string]any{"body": "Every write keeps its order."})
	})
	write("alice's reply", func() {
		post("alice's reply", "alice", "comment", map[string]any{"body": "A reply.", "reply_to": comment[len(comment)-36:]})
	})
	write("alice's requirement", func() {
		settled = nodes("alice's requirement", "alice", map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": comment})[0]
	})
	write("alice's check", func() {
		nodes("alice's check", "alice", map[string]any{
			"op": "create", "kind": "check", "text": "Two writes read back in order.", "serves": []string{settled.Address},
			"fields": map[string]string{"when": "after_merge"},
		})
	})
	write("the agent's requirement", func() {
		rejected = nodes("the agent's requirement", nodeOperationsAgent, map[string]any{"op": "create", "kind": "requirement", "text": "Reloads keep the order.", "under": comment})[0]
	})
	write("alice rejects it", func() {
		nodes("alice rejects it", "alice", map[string]any{"op": "delete", "node": rejected.Address, "revision": rejected.Revision})
	})
	for batch := range 3 {
		write("70 requirements", func() {
			ops := make([]map[string]any, 70)
			for index := range ops {
				ops[index] = map[string]any{"op": "create", "kind": "requirement", "text": "Write " + strconv.Itoa(batch*70+index) + " keeps its order.", "under": comment}
			}
			nodes("70 requirements", nodeOperationsAgent, ops...)
		})
	}
	write("alice's message", func() {
		message = post("alice's message", "alice", "message", map[string]any{"body": "I would keep the order."})
	})
	write("alice's requirement under the message", func() {
		nodes("alice's requirement under the message", "alice", map[string]any{"op": "create", "kind": "requirement", "text": "A message keeps its order too.", "under": message})
	})

	uuids, ranks := map[string]string{}, map[string]string{}
	shown := func(what string, body []byte) []byte {
		t.Helper()
		body = conversationRank.ReplaceAllFunc(body, func(rank []byte) []byte {
			placeholder, ok := ranks[string(rank)]
			if !ok {
				placeholder = fmt.Sprintf(`"rank":"<rank-%d>"`, len(ranks)+1)
				ranks[string(rank)] = placeholder
			}
			return []byte(placeholder)
		})
		body = conversationCursor.ReplaceAllFunc(body, func(field []byte) []byte {
			raw, err := base64.RawURLEncoding.DecodeString(string(conversationCursor.FindSubmatch(field)[1]))
			if err != nil {
				t.Fatalf("%s: decode the cursor %s: %v", what, field, err)
			}
			quoted, err := json.Marshal(string(raw))
			if err != nil {
				t.Fatal(err)
			}
			return append([]byte(`"cursor":`), quoted...)
		})
		for _, stamp := range apitest.KeywordTime.FindAll(body, -1) {
			if at, err := time.Parse(time.RFC3339Nano, string(stamp)); err != nil || at.After(referencesBaseUnstamped) {
				t.Errorf("%s answers the time %s, which no seed write fixed: add the column it is read from to seedWriteTimes", what, stamp)
			}
		}
		return apitest.KeywordUUID.ReplaceAllFunc(body, func(id []byte) []byte {
			placeholder, ok := uuids[string(id)]
			if !ok {
				placeholder = fmt.Sprintf("<uuid-%d>", len(uuids)+1)
				uuids[string(id)] = placeholder
			}
			return []byte(placeholder)
		})
	}
	saved := func(name string, got []byte) []byte {
		t.Helper()
		var indented bytes.Buffer
		if err := json.Indent(&indented, bytes.TrimSuffix(got, []byte("\n")), "", "  "); err != nil {
			t.Fatalf("%s: indent the answer: %v", name, err)
		}
		indented.WriteByte('\n')
		path := filepath.Join(conversationAtBase, name)
		if *apitest.UpdateFixtures {
			if err := os.MkdirAll(conversationAtBase, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, indented.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("wrote %s", path)
			return indented.Bytes()
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s has no committed answer: %v; %s", name, err, conversationBaseCapture)
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, want); err != nil {
			t.Fatalf("compact %s: %v", path, err)
		}
		compacted.WriteByte('\n')
		if !bytes.Equal(compacted.Bytes(), got) {
			t.Errorf("%s differs from the answer this run got; %s:\n%s", path, conversationBaseCapture, indented.Bytes())
		}
		return want
	}
	sent := func(page []byte) string {
		t.Helper()
		var read struct {
			Cursor *string `json:"cursor"`
		}
		if err := json.Unmarshal(page, &read); err != nil || read.Cursor == nil {
			t.Fatalf("the first page holds no cursor (%v):\n%s", err, page)
		}
		raw := []byte(*read.Cursor)
		for id, placeholder := range uuids {
			raw = bytes.ReplaceAll(raw, []byte(placeholder), []byte(id))
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	includes := []string{""}
	if !*apitest.UpdateFixtures {
		includes = append(includes, "&include=criteria")
	}
	for _, include := range includes {
		read := func(what, query string) []byte {
			t.Helper()
			target := "/api/v2/issues/" + issue + "/tree?view=conversation" + include + query
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: GET %s as bob: status=%d body=%s", what, target, response.Code, response.Body.String())
			}
			body := response.Body.Bytes()
			if include != "" {
				if len(conversationMayWriteCriteria.FindAll(body, -1)) != 1 {
					t.Errorf("%s: GET %s as bob answers no one may_write_criteria:\n%s", what, target, body)
				}
				body = conversationMayWriteCriteria.ReplaceAll(body, nil)
			}
			return shown(what, body)
		}
		first := saved("first-page.json", read("the first page"+include, ""))
		saved("second-page.json", read("the second page"+include, "&cursor="+url.QueryEscape(sent(first))))
	}
}

const conversationBaseCapture = "only a change that means to change these answers captures them again, with " +
	"`go test -tags testhooks ./internal/dispatch/api/tests/graph/ -run '^TestAConversationWithNoCriterionReadsAsTheBase$' -update -count=1` " +
	"in packages/envoy, and says so in its pull request"
