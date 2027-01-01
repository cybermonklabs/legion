//go:build testhooks

package documents_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var approvalReaderFixtures = filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "approval-readers")

var (
	readerUUIDPattern     = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	readerTimePattern     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	readerCounterPattern  = regexp.MustCompile(`"(id|opened_event_id|seq)":(\d+)`)
	readerEventIDsPattern = regexp.MustCompile(`"event_ids":\[([0-9,]+)\]`)
)

func readerNumbering(member []byte) string {
	if string(member) == "seq" {
		return "seq"
	}
	return "id"
}

type readerNormalizer struct {
	ids      map[string]string
	times    map[string]string
	counters map[string]map[string]string
}

func newReaderNormalizer(t *testing.T, answers [][]byte) readerNormalizer {
	t.Helper()
	normalizer := readerNormalizer{ids: map[string]string{}, times: map[string]string{}, counters: map[string]map[string]string{}}
	instants := map[string]int64{}
	counted := map[string]map[int64]bool{}
	count := func(numbering string, value int64) {
		if counted[numbering] == nil {
			counted[numbering] = map[int64]bool{}
		}
		counted[numbering][value] = true
	}
	for _, answer := range answers {
		for _, id := range readerUUIDPattern.FindAll(answer, -1) {
			if _, seen := normalizer.ids[string(id)]; !seen {
				normalizer.ids[string(id)] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(normalizer.ids)+1)
			}
		}
		for _, text := range readerTimePattern.FindAll(answer, -1) {
			at, err := time.Parse(time.RFC3339Nano, string(text))
			if err != nil {
				t.Fatalf("read the time %q of an answer: %v", text, err)
			}
			instants[string(text)] = at.UnixNano()
		}
		for _, match := range readerCounterPattern.FindAllSubmatch(answer, -1) {
			value, err := strconv.ParseInt(string(match[2]), 10, 64)
			if err != nil {
				t.Fatalf("read the %s %q of an answer: %v", match[1], match[2], err)
			}
			count(readerNumbering(match[1]), value)
		}
		for _, match := range readerEventIDsPattern.FindAllSubmatch(answer, -1) {
			for _, id := range bytes.Split(match[1], []byte(",")) {
				value, err := strconv.ParseInt(string(id), 10, 64)
				if err != nil {
					t.Fatalf("read the event id %q of an answer's event_ids: %v", id, err)
				}
				count(readerNumbering([]byte("id")), value)
			}
		}
	}
	ranks := map[int64]int{}
	for _, instant := range instants {
		ranks[instant] = 0
	}
	ordered := slices.Sorted(maps.Keys(ranks))
	for rank, instant := range ordered {
		ranks[instant] = rank + 1
	}
	base := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for text, instant := range instants {
		normalizer.times[text] = base.Add(time.Duration(ranks[instant]) * time.Second).Format(time.RFC3339Nano)
	}
	for name, values := range counted {
		normalizer.counters[name] = map[string]string{}
		for rank, value := range slices.Sorted(maps.Keys(values)) {
			normalizer.counters[name][strconv.FormatInt(value, 10)] = strconv.Itoa(rank + 1)
		}
	}
	return normalizer
}

func (n readerNormalizer) apply(answer []byte) []byte {
	answer = readerUUIDPattern.ReplaceAllFunc(answer, func(id []byte) []byte { return []byte(n.ids[string(id)]) })
	answer = readerTimePattern.ReplaceAllFunc(answer, func(text []byte) []byte { return []byte(n.times[string(text)]) })
	answer = readerCounterPattern.ReplaceAllFunc(answer, func(match []byte) []byte {
		parts := readerCounterPattern.FindSubmatch(match)
		return []byte(`"` + string(parts[1]) + `":` + n.counters[readerNumbering(parts[1])][string(parts[2])])
	})
	return readerEventIDsPattern.ReplaceAllFunc(answer, func(match []byte) []byte {
		ids := bytes.Split(readerEventIDsPattern.FindSubmatch(match)[1], []byte(","))
		for index, id := range ids {
			ids[index] = []byte(n.counters[readerNumbering([]byte("id"))][string(id)])
		}
		return slices.Concat([]byte(`"event_ids":[`), bytes.Join(ids, []byte(",")), []byte("]"))
	})
}

type readerAnswer struct {
	scenario string
	body     []byte
}

type readerFixture struct {
	name    string
	answers []readerAnswer
}

type readerCapture struct {
	t        *testing.T
	fixtures []*readerFixture
}

func (c *readerCapture) Take(name, scenario string, response *httptest.ResponseRecorder, want int) {
	c.t.Helper()
	if response.Code != want {
		c.t.Fatalf("%s %s: status=%d body=%s, want %d", name, scenario, response.Code, response.Body.String(), want)
	}
	c.keep(name, scenario, response.Body.Bytes())
}

func (c *readerCapture) keep(name, scenario string, body []byte) {
	var fixture *readerFixture
	for _, held := range c.fixtures {
		if held.name == name {
			fixture = held
		}
	}
	if fixture == nil {
		fixture = &readerFixture{name: name}
		c.fixtures = append(c.fixtures, fixture)
	}
	fixture.answers = append(fixture.answers, readerAnswer{scenario: scenario, body: bytes.TrimSpace(append([]byte(nil), body...))})
}

func (c *readerCapture) documents() map[string][]byte {
	c.t.Helper()
	var answers [][]byte
	for _, fixture := range c.fixtures {
		for _, answer := range fixture.answers {
			answers = append(answers, answer.body)
		}
	}
	normalizer := newReaderNormalizer(c.t, answers)
	documents := map[string][]byte{}
	for _, fixture := range c.fixtures {
		var assembled bytes.Buffer
		assembled.WriteByte('{')
		for index, answer := range fixture.answers {
			if index > 0 {
				assembled.WriteByte(',')
			}
			key, err := json.Marshal(answer.scenario)
			if err != nil {
				c.t.Fatalf("encode the scenario %q: %v", answer.scenario, err)
			}
			assembled.Write(key)
			assembled.WriteByte(':')
			assembled.Write(normalizer.apply(answer.body))
		}
		assembled.WriteByte('}')
		var indented bytes.Buffer
		if err := json.Indent(&indented, assembled.Bytes(), "", "  "); err != nil {
			c.t.Fatalf("indent %s: %v\n%s", fixture.name, err, assembled.Bytes())
		}
		indented.WriteByte('\n')
		documents[fixture.name] = indented.Bytes()
	}
	return documents
}

type readerEvent struct {
	eventType, artifactID string
	version               int
	raw                   json.RawMessage
}

func readerEvents(t *testing.T, handler http.Handler, issueKey string) []readerEvent {
	t.Helper()
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("read the events of %s: status=%d body=%s", issueKey, listed.Code, listed.Body.String())
	}
	raws := apitest.DecodeBody[[]json.RawMessage](t, listed)
	events := make([]readerEvent, 0, len(raws))
	for _, raw := range raws {
		var event struct {
			Type    string                     `json:"type"`
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode the event %s: %v", raw, err)
		}
		read := readerEvent{eventType: event.Type, raw: raw}
		var artifact struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(event.Payload["artifact_id"], &read.artifactID) != nil || read.artifactID == "" {
			if json.Unmarshal(event.Payload["artifact"], &artifact) == nil {
				read.artifactID = artifact.ID
			}
		}
		var version struct {
			Number int `json:"number"`
		}
		if json.Unmarshal(event.Payload["version"], &read.version) != nil && json.Unmarshal(event.Payload["version"], &version) == nil {
			read.version = version.Number
		}
		events = append(events, read)
	}
	return events
}

func onlyEvent(t *testing.T, events []readerEvent, eventType, artifactID string, version int) json.RawMessage {
	t.Helper()
	var found []json.RawMessage
	for _, event := range events {
		if event.eventType == eventType && event.artifactID == artifactID && event.version == version {
			found = append(found, event.raw)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the event log holds %d %s events of %s at version %d, want one: %s", len(found), eventType, artifactID, version, found)
	}
	return found[0]
}

func approvalStateAndKind(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	artifact := apitest.DecodeBody[model.Artifact](t, apitest.TreesRequest(t, handler, "/api/v2/artifacts/"+artifactID, false))
	if artifact.Approval == nil {
		t.Fatalf("GET /api/v1/artifacts/%s answers no approval", artifactID)
	}
	return artifact.Approval.State + "/" + artifact.Approval.Kind
}

// If this test fails because it is brittle, delete it.
func TestTheApprovalReaderFixturesAreThisBuildsAnswers(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	capture := &readerCapture{t: t}
	issue := apitest.CreateInteractionIssue(t, handler, "READER", "The approval readers' answers", "A spec")
	owner := "/api/v1/issues/" + issue.Key
	spec := issue.PrimaryArtifactID
	reads := func(scenario, artifactID string) {
		t.Helper()
		capture.Take("v1-artifact.json", scenario, apitest.TreesRequest(t, handler, "/api/v1/artifacts/"+artifactID, false), http.StatusOK)
		capture.Take("v1-artifact-trees.json", scenario, apitest.TreesRequest(t, handler, "/api/v1/artifacts/"+artifactID, true), http.StatusOK)
		capture.Take("v2-artifact.json", scenario, apitest.TreesRequest(t, handler, "/api/v2/artifacts/"+artifactID, false), http.StatusOK)
	}
	reviews := func(scenario, artifactID string) {
		t.Helper()
		capture.Take("v1-reviews.json", scenario, apitest.TreesRequest(t, handler, "/api/v1/artifacts/"+artifactID+"/reviews", false), http.StatusOK)
		capture.Take("v1-reviews-trees.json", scenario, apitest.TreesRequest(t, handler, "/api/v1/artifacts/"+artifactID+"/reviews", true), http.StatusOK)
		capture.Take("v2-reviews.json", scenario, apitest.TreesRequest(t, handler, "/api/v2/artifacts/"+artifactID+"/reviews", false), http.StatusOK)
	}
	wantState := func(scenario, artifactID, want string) {
		t.Helper()
		if got := approvalStateAndKind(t, handler, artifactID); got != want {
			t.Fatalf("the %s document reads %s, want %s", scenario, got, want)
		}
	}

	capture.Take("write-answers.json", "v1_reviews", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, "alice"), http.StatusCreated)
	wantState("own", spec, "approved/person")
	capture.Take("write-answers.json", "v1_approval_requests_standing", apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{"actor": apitest.SessionActor()}), http.StatusOK)
	wantState("own", spec, "approved/person")

	notes := apitest.UploadDocument(t, handler, owner, "notes.md", apitest.RestoreSpec).Artifact.ID
	capture.Take("write-answers.json", "v1_version_reviews", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+notes+"/versions/1/reviews", map[string]any{"state": "approved"}, "alice"), http.StatusCreated)
	testserver.AgentEdit(t, handler, notes, 2, apitest.ReplaceOp("behind a flag.", "behind a flag and a canary."))
	wantState("stale", notes, "stale/person")
	reads("stale", notes)
	testserver.AgentEdit(t, handler, notes, 3, apitest.ReplaceOp("behind a flag and a canary.", "behind a flag."))
	apitest.RequireReviewCarriedWith(t, handler, notes, 3, 1, apitest.RestoreSentence(1), nil)

	plan := apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n\nOne.\n").Artifact.ID
	capture.Take("write-answers.json", "v1_plan_reviews", apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+plan+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": 1}), http.StatusCreated)
	apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n\nTwo.\n")
	capture.Take("write-answers.json", "v2_plan_reviews", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+plan+"/plan-reviews", map[string]any{"version": 2}, "alice"), http.StatusCreated)
	wantState("plan_review", plan, "approved/plan_review")

	changes := apitest.UploadDocument(t, handler, owner, "changes.md", "# Changes\n\nThe rollback is left open.\n").Artifact.ID
	capture.Take("write-answers.json", "v2_reviews", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+changes+"/reviews", map[string]any{"state": "changes_requested", "reason": "Name the rollback path.", "version": 1}, "alice"), http.StatusCreated)
	wantState("changes_requested", changes, "changes_requested/person")

	awaiting := apitest.UploadDocument(t, handler, owner, "awaiting.md", "# Awaiting\n\nAsk the person.\n").Artifact.ID
	capture.Take("write-answers.json", "v1_approval_requests_open", apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+awaiting+"/approval-requests", map[string]any{"actor": apitest.SessionActor()}), http.StatusCreated)
	wantState("awaiting", awaiting, "awaiting/")
	draft := apitest.UploadDocument(t, handler, owner, "draft.md", "# Draft\n\nNobody reviewed it.\n").Artifact.ID
	wantState("draft", draft, "draft/")

	wantState("carried", notes, "approved/person")
	for _, document := range []struct{ scenario, id string }{
		{"own", spec}, {"carried", notes}, {"plan_review", plan}, {"changes_requested", changes},
		{"awaiting", awaiting}, {"draft", draft},
	} {
		reads(document.scenario, document.id)
	}
	for _, document := range []struct{ scenario, id string }{
		{"own", spec}, {"carried", notes}, {"plan_review", plan}, {"changes_requested", changes},
	} {
		reviews(document.scenario, document.id)
	}

	events := readerEvents(t, handler, issue.Key)
	for _, event := range []struct {
		scenario, eventType, artifactID string
		version                         int
	}{
		{"own_approved", "artifact.approved", spec, 1},
		{"carried_approved", "artifact.approved", notes, 3},
		{"plan_review_approved", "artifact.approved", plan, 1},
		{"changes_requested", "artifact.changes_requested", changes, 1},
		{"carried_version", "artifact.version", notes, 3},
		{"draft_created", "artifact.created", draft, 0},
	} {
		capture.keep("events.json", event.scenario, onlyEvent(t, events, event.eventType, event.artifactID, event.version))
	}

	parent := testserver.NewParentApprovalFixture(t)
	child := parent.Child(t, parent.ParentRequirementRef())
	apitest.RequireTaken(t, "capture the direct parent approval",
		parent.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
			"spec_version": 1,
			"divides":      map[string]string{"read-title": parent.ParentRequirementRef()},
		}), http.StatusCreated)
	capture.keep("events.json", "parent_approved", onlyEvent(t, readerEvents(t, parent.Rig.Handler, child.Key),
		"artifact.approved", child.PrimaryArtifactID, 1))

	documents := capture.documents()
	if *apitest.UpdateFixtures {
		if err := os.MkdirAll(approvalReaderFixtures, 0o755); err != nil {
			t.Fatalf("make %s: %v", approvalReaderFixtures, err)
		}
	}
	for _, fixture := range capture.fixtures {
		path := filepath.Join(approvalReaderFixtures, fixture.name)
		if *apitest.UpdateFixtures {
			if err := os.WriteFile(path, documents[fixture.name], 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			t.Logf("wrote %s", path)
			continue
		}
		held, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s, which -update writes: %v", path, err)
		}
		if !bytes.Equal(held, documents[fixture.name]) {
			t.Errorf("%s is not what this build answers. Capture it again with -update, then run each replay that "+
				"packages/contracts/fixtures/approval-readers/README.md names.\nfixture:\n%s\nanswer:\n%s", path, held, documents[fixture.name])
		}
	}
}
