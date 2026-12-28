package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// TestATypedNameOfAHiddenIssueReadsAsOneOfNoIssue: the key of a hidden issue, typed into a comment, a question, a message,
// a title or a document, stays as it was typed for each reader. For a reader outside, the references of the event and the
// title and the state of a link's target are those of a key of no issue.
func TestATypedNameOfAHiddenIssueReadsAsOneOfNoIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	readers := []string{brokerTestPerson}
	for _, reader := range followerReaders {
		rig.seedReader(t, reader)
		readers = append(readers, reader.login)
	}
	limited := followerReaders[1].login
	const title = "A title that stays hidden"
	issue := rig.issue(t, brokerTestProject, "Visible issue", nil)
	hidden := rig.issue(t, privateTestProject, title, nil)
	rig.makePrivate(t)
	missing := hidden[:len(hidden)-1] + "9"
	asHidden := strings.NewReplacer(missing, hidden)
	typed := func(key string) string { return "Read " + key + " and dispatch://" + key + " first." }
	answer := func(login, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", login)
		request.Header.Set("Dispatch-Trees", "1")
		response := rig.serve(request)
		requireTaken(t, "GET "+path+" as "+login, response, status)
		return response
	}
	read := func(login, path string) *httptest.ResponseRecorder {
		t.Helper()
		return answer(login, path, http.StatusOK)
	}

	opened := regexp.MustCompile(`"opened_event_id":\d+`)
	alike := func(answer []byte) string {
		return opened.ReplaceAllString(string(normalizeReadAsBefore(answer)), `"opened_event_id":0`)
	}
	createdPayload := func(login, version, eventType, id string) []byte {
		t.Helper()
		path := "/api/" + version + "/issues/" + issue + "/events"
		response := read(login, path)
		type row struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		var rows []row
		if version == "v1" {
			rows = decodeBody[[]row](t, response)
		} else {
			rows = decodeBody[struct {
				Items []row `json:"items"`
			}](t, response).Items
		}
		for _, event := range rows {
			var named struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(event.Payload, &named); err != nil {
				t.Fatalf("decode an event of %s: %v", path, err)
			}
			if event.Type == eventType && named.ID == id {
				return event.Payload
			}
		}
		t.Fatalf("%s holds no %s of the new item %s for %s: %s", path, eventType, id, login, response.Body)
		return nil
	}

	for _, item := range []struct{ kind, written, field, event string }{
		{"comments", "a comment", "body", "comment.created"},
		{"asks", "a question", "question", "ask.opened"},
		{"messages", "a message", "body", "message.created"},
	} {
		t.Run(item.kind, func(t *testing.T) {
			write := func(key string) string {
				return createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/"+item.kind, map[string]any{item.field: typed(key)}))
			}
			ofHidden, ofMissing := write(hidden), write(missing)
			for _, login := range readers {
				for _, version := range []string{"v1", "v2"} {
					at := "/api/" + version + "/" + item.kind + "/"
					for what, answers := range map[string][2][]byte{
						"the item":  {read(login, at+ofHidden).Body.Bytes(), read(login, at+ofMissing).Body.Bytes()},
						"its event": {createdPayload(login, version, item.event, ofHidden), createdPayload(login, version, item.event, ofMissing)},
					} {
						if !strings.Contains(string(answers[0]), typed(hidden)) {
							t.Errorf("%s reads %s, %s on %s, as %s, want the words as they were typed: %s", login, item.written, what, version, answers[0], typed(hidden))
						}
						if login == brokerTestPerson {
							continue
						}
						if got, want := alike(answers[0]), asHidden.Replace(alike(answers[1])); got != want {
							t.Errorf("%s reads %s, %s on %s, that names a hidden issue as\n%s\nand one that names no issue as\n%s", login, item.written, what, version, got, want)
						}
					}
				}
			}
			if member := createdPayload(brokerTestPerson, "v1", item.event, ofHidden); !strings.Contains(string(member), `"references_changed":[{`) {
				t.Errorf("the event names no reference for a member, so the others' events prove nothing: %s", member)
			}
		})
	}

	t.Run("a title and a document", func(t *testing.T) {
		titled := rig.issue(t, brokerTestProject, "Follow "+hidden, nil)
		document := createProjectDocument(t, rig.handler, brokerTestProject, "names.md", typed(hidden)+"\n")
		for _, login := range readers {
			for path, want := range map[string]string{
				"/api/v1/issues/" + titled:                   "Follow " + hidden,
				"/api/v2/issues/" + titled:                   "Follow " + hidden,
				"/api/v1/artifacts/" + document.ID + "/text": typed(hidden),
			} {
				if got := read(login, path).Body.String(); !strings.Contains(got, want) {
					t.Errorf("%s reads GET %s as %s, want the words as they were typed: %s", login, path, got, want)
				}
			}
		}
	})

	t.Run("the target of a link", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			at := func(key string) string {
				return "/api/" + version + "/reference-targets?ref=" + url.QueryEscape("dispatch://"+key)
			}
			for _, login := range readers {
				status := http.StatusOK
				if login == limited {
					status = http.StatusForbidden
				}
				named := answer(login, at(hidden), status)
				if login == brokerTestPerson {
					if !strings.Contains(named.Body.String(), title) {
						t.Errorf("a member gets no title for the link on %s, so the others' answers prove nothing: %s", version, named.Body)
					}
					continue
				}
				if differences := answerDifferences(named, answer(login, at(missing), status), asHidden); len(differences) > 0 {
					t.Errorf("%s gets a link to a hidden issue on %s apart from one to no issue: %s", login, version, strings.Join(differences, "; "))
				}
			}
		}
	})
}
