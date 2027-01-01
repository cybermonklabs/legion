package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// cutDelivery is a GitHub delivery of an event whose own envelopes carry its body: pull_request,
// pull_request_review or push. A recorded one is as GitHub sent it; the others are made from one.
type cutDelivery struct {
	name, event string
	body        []byte
	recorded    bool
}

// cutDeliveries are the recorded deliveries of the three events (the push deletes a tag), a review
// that mentions the trigger (its own envelopes are three), a push of a branch to a GitHub App's
// webhook, which names its installation, and the edits of a pull request's title and of its base
// alone.
func cutDeliveries(t *testing.T) []cutDelivery {
	t.Helper()
	var rows []cutDelivery
	for _, action := range []string{"opened", "synchronize", "closed", "labeled", "ready_for_review", "review_requested"} {
		rows = append(rows, cutDelivery{"pull_request " + action, "pull_request", githubFixtureBody(t, "recorded/pull_request-"+action+".json"), true})
	}
	review := githubFixtureBody(t, "recorded/pull_request_review-submitted.json")
	push := githubFixtureBody(t, "recorded/push.json")
	return append(rows,
		cutDelivery{"pull_request_review submitted", "pull_request_review", review, true},
		cutDelivery{"pull_request_review that mentions the trigger", "pull_request_review", bodyVariant(t, review, func(body map[string]any) {
			body["review"].(map[string]any)["body"] = "@legion please look"
		}), false},
		cutDelivery{"push of a tag", "push", push, true},
		cutDelivery{"push of a branch to an App's webhook", "push", bodyVariant(t, push, cutBranchPush), false},
		cutDelivery{"pull_request edited, its title", "pull_request", pullRequestEdited(t, map[string]any{"title": oldText("An old title")}), false},
		cutDelivery{"pull_request edited, its base alone", "pull_request", pullRequestEdited(t, map[string]any{"base": map[string]any{"ref": oldText("An old base")}}), false},
	)
}

// pullRequestEdited is octokit's recorded pull request opened as GitHub sends its edited delivery,
// with changes: octokit/webhooks holds no pull_request edited example.
func pullRequestEdited(t *testing.T, changes map[string]any) []byte {
	t.Helper()
	return ctxVariant(t, githubFixtureBody(t, "recorded/pull_request-opened.json"), func(body map[string]any) {
		body["action"], body["changes"] = "edited", changes
	})
}

// oldText is what GitHub sends in an edited delivery's changes of a field: its value before the
// edit.
func oldText(text string) map[string]any {
	return map[string]any{"from": text}
}

// cutBranchPush makes a push body the push of one commit to a branch, sent to a GitHub App's
// webhook.
func cutBranchPush(body map[string]any) {
	commit := map[string]any{
		"id": "ec26c3e57ca3a959ca5aad62de7213c562f8c821", "tree_id": "f9d2a07e9488b91af2641b26b9407fe22a451433",
		"distinct": true, "message": "Update the README", "timestamp": "2019-05-15T15:20:30Z",
		"url":    "https://example.invalid/scrubbed-login-1/Hello-World/commit/ec26c3e57ca3a959ca5aad62de7213c562f8c821",
		"author": map[string]any{"name": "scrubbed-login-1", "email": "scrubbed@example.invalid", "username": "scrubbed-login-1"},
		"added":  []any{}, "removed": []any{}, "modified": []any{"README.md"},
	}
	body["ref"], body["created"], body["deleted"], body["after"] = "refs/heads/main", false, false, commit["id"]
	body["commits"], body["head_commit"] = []any{commit}, commit
	body["installation"] = map[string]any{"id": 1000009, "node_id": "SCRUBBED_NODE_ID_9"}
}

// cutPublished serves one delivery to a listener that publishes bodies through publisher, and
// answers what sent published: the delivery's own envelopes, its body copy (the last envelope),
// and the delivery's GUID.
func cutPublished(t *testing.T, publisher Publisher, sent *mockPublisher, event string, body []byte) ([]contracts.Envelope, contracts.Envelope, string) {
	t.Helper()
	delivery := uuid.NewString()
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
	if rec := serveSigned(handler, event, delivery, body, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	sent.mu.Lock()
	published := slices.Clone(sent.published)
	sent.mu.Unlock()
	topics := make([]string, 0, len(published))
	for _, item := range published {
		topics = append(topics, item.Topic)
	}
	n := len(published)
	if n < 2 || !contracts.IsGithubBodySubject(published[n-1].Topic) || slices.ContainsFunc(published[:n-1], func(item contracts.Envelope) bool {
		return contracts.IsGithubBodySubject(item.Topic)
	}) {
		t.Fatalf("published on %q, want the delivery's own envelopes and then its body copy", topics)
	}
	own := slices.DeleteFunc(published[:n-1], func(item contracts.Envelope) bool {
		return item.Topic == "notifications.github.repository_cache"
	})
	if len(own) == 0 {
		t.Fatalf("published on %q, want at least one of the delivery's own envelopes", topics)
	}
	return own, published[n-1], delivery
}

// ctxSlim is ctx-memory v0.4.32-3's test of a body it builds no record from
// (src/source/github/bus.rs:595-605): the body of an envelope that carries no marker, which lacks
// /pull_request/html_url (pull_request), /review/html_url (pull_request_review) or a top-level
// compare (push). ctx reads such a delivery from its body copy instead.
func ctxSlim(t *testing.T, item contracts.Envelope) bool {
	t.Helper()
	if item.GithubBody == "" || item.GithubBodyOmitted != nil {
		t.Fatalf("%s carries %d bytes of body and marker %+v, want a body", item.Topic, len(item.GithubBody), item.GithubBodyOmitted)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(item.GithubBody), &body); err != nil {
		t.Fatalf("decode the body on %s: %v", item.Topic, err)
	}
	holds := func(object, key string) bool {
		child, ok := body[object].(map[string]any)
		_, found := child[key]
		return ok && found
	}
	switch item.GithubEvent {
	case "pull_request":
		return !holds("pull_request", "html_url")
	case "pull_request_review":
		return !holds("review", "html_url")
	case "push":
		_, found := body["compare"]
		return !found
	}
	t.Fatalf("%s carries a body of %q", item.Topic, item.GithubEvent)
	return false
}

// TestCtxBuildsNoRecordFromAnOwnEnvelopeAndItsRecordsFromTheCopy: a delivery's own envelopes
// carry the fields their readers take, a body ctx-memory builds nothing from, and its body copy
// carries the body ctx builds the delivery's records from.
func TestCtxBuildsNoRecordFromAnOwnEnvelopeAndItsRecordsFromTheCopy(t *testing.T) {
	t.Parallel()
	for _, row := range cutDeliveries(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &mockPublisher{}
			own, copied, _ := cutPublished(t, publisher, publisher, row.event, row.body)
			for _, item := range own {
				if !ctxSlim(t, item) {
					t.Errorf("%s carries a body of %d bytes that ctx builds records from, want the cut body ctx builds nothing from", item.Topic, len(item.GithubBody))
				}
			}
			if ctxSlim(t, copied) {
				t.Errorf("the body copy on %s carries a body of %d bytes that ctx builds nothing from, want the whole body", copied.Topic, len(copied.GithubBody))
			}
		})
	}
}

// ctxReads are the fields ctx-memory v0.4.32-3 reads from a delivery's body to build its records,
// each by its path, where name[] reads the field of each item of the array name, and name{} only
// whether the body holds name:
//   - Event::parse (src/source/github/bus.rs:606-634): repository.full_name, repository.id and
//     installation.id;
//   - Item::new (src/source/github/bus/changes.rs:254-305): action, and the number and id of the
//     item (a review's pull request number, and the review's id);
//   - issue_built over pull_as_issue (src/source/github/records.rs:61-121, 476-511): a pull
//     request's number, updated_at, title, html_url, body, user's login, id and type, state,
//     assignees' logins and url;
//   - review_built (src/source/github/records.rs:177-209): a review's id, submitted_at, state,
//     html_url, body, and user's login, id and type;
//   - Push::new and touches_code_owners (src/source/github/bus/changes.rs:353-424), push_as_commit
//     (src/source/github/records.rs:128-138): ref, before, after, size, distinct_size, forced, and
//     each commit's id, url, message, timestamp, author's name, and added, removed and modified;
//   - from v0.4.32-15, of an issue, an issue comment, a review comment and a sub-issue change
//     (CTX's list, Envoy e414ad63): the action and Event::parse's fields, the item's number, a
//     comment's id (Item::new, src/source/github/bus/changes.rs:270-310), and the rest in
//     issue_built, comment_built and review_comment_built (src/source/github/records.rs:61-254,
//     476-525), an issue's pull_request only for being there. Of a sub_issues delivery ctx reads the
//     issue of the delivery's own repository: the parent (sub_issues), or the sub-issue of a
//     parent_issue_* action (sub_issues/sub_issue);
//   - from v0.5.7 (sjawhar/ctx-memory#331, merged as 2ec0f485), to tell an item's old text from
//     new: an issue's or pull request's created_at, without which Omitted::partial
//     (src/source/github/bus.rs:612-633) reads the item from GitHub, and whether an edited delivery
//     holds changes and its changes the title or the body (edits_text,
//     src/source/github/bus/changes.rs:397-403).
var ctxReads = map[string][]string{
	"pull_request": {
		"action", "repository.full_name", "repository.id", "installation.id",
		"pull_request.number", "pull_request.id", "pull_request.created_at", "pull_request.updated_at", "pull_request.title",
		"pull_request.html_url", "pull_request.body", "pull_request.user.login", "pull_request.user.id", "pull_request.user.type",
		"pull_request.state", "pull_request.assignees[].login", "pull_request.url", "changes.title{}", "changes.body{}",
	},
	"pull_request_review": {
		"action", "repository.full_name", "repository.id", "installation.id", "pull_request.number",
		"review.id", "review.submitted_at", "review.state", "review.html_url", "review.body",
		"review.user.login", "review.user.id", "review.user.type",
	},
	"push": {
		"repository.full_name", "repository.id", "installation.id",
		"ref", "before", "after", "size", "distinct_size", "forced",
		"commits[].id", "commits[].url", "commits[].message", "commits[].timestamp", "commits[].author.name",
		"commits[].added", "commits[].removed", "commits[].modified",
	},
	"issues": {
		"action", "repository.full_name", "repository.id", "installation.id",
		"issue.number", "issue.title", "issue.body", "issue.html_url", "issue.state", "issue.created_at", "issue.updated_at",
		"issue.user.login", "issue.user.id", "issue.user.type", "issue.assignees[].login", "issue.pull_request{}",
		"changes.title{}", "changes.body{}",
	},
	"issue_comment": {
		"action", "repository.full_name", "repository.id", "installation.id", "issue.number",
		"comment.id", "comment.body", "comment.html_url", "comment.created_at", "comment.updated_at",
		"comment.user.login", "comment.user.id", "comment.user.type",
	},
	"pull_request_review_comment": {
		"action", "repository.full_name", "repository.id", "installation.id", "pull_request.number",
		"comment.id", "comment.body", "comment.html_url", "comment.created_at", "comment.updated_at",
		"comment.user.login", "comment.user.id", "comment.user.type",
	},
	"sub_issues": {
		"action", "repository.full_name", "repository.id", "installation.id",
		"parent_issue.number", "parent_issue.title", "parent_issue.body", "parent_issue.html_url", "parent_issue.state",
		"parent_issue.created_at", "parent_issue.updated_at",
		"parent_issue.user.login", "parent_issue.user.id", "parent_issue.user.type", "parent_issue.assignees[].login", "parent_issue.pull_request{}",
	},
	"sub_issues/sub_issue": {
		"action", "repository.full_name", "repository.id", "installation.id",
		"sub_issue.number", "sub_issue.title", "sub_issue.body", "sub_issue.html_url", "sub_issue.state",
		"sub_issue.created_at", "sub_issue.updated_at",
		"sub_issue.user.login", "sub_issue.user.id", "sub_issue.user.type", "sub_issue.assignees[].login", "sub_issue.pull_request{}",
	},
}

// ctxRead is the value at path in a body decoded with json.Number, nil where the body holds none
// or holds null, as ctx's serde_json reads it, and for name{} whether the body holds name.
func ctxRead(value any, path string) any {
	if path == "" {
		return value
	}
	name, rest, _ := strings.Cut(path, ".")
	object, _ := value.(map[string]any)
	if key, presence := strings.CutSuffix(name, "{}"); presence {
		_, ok := object[key]
		return ok
	}
	child, ok := object[strings.TrimSuffix(name, "[]")]
	if !ok {
		return nil
	}
	if !strings.HasSuffix(name, "[]") {
		return ctxRead(child, rest)
	}
	items, ok := child.([]any)
	if !ok {
		return nil
	}
	read := make([]any, 0, len(items))
	for _, item := range items {
		read = append(read, ctxRead(item, rest))
	}
	return read
}

func ctxReadsOf(t *testing.T, event string, raw []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var body any
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode a %s body of %d bytes: %v", event, len(raw), err)
	}
	reads := make(map[string]any, len(ctxReads[event]))
	for _, path := range ctxReads[event] {
		reads[path] = ctxRead(body, path)
	}
	return reads
}

// ctxHolds reports whether read holds a value: not null, and for an array's field, a value of at
// least one item.
func ctxHolds(read any) bool {
	if items, ok := read.([]any); ok {
		return slices.ContainsFunc(items, func(item any) bool { return item != nil })
	}
	return read != nil
}

// TestCtxBuildsTheSameRecordsFromTheCopyAsFromTheDelivery: each field ctx-memory reads to build
// a delivery's records is in the delivery's body copy as GitHub sent it. Among them are a pull
// request author's id and type, its assignees and its url, a review author's id and type, and the
// ids of the repository and the installation, which no other field of an envelope carries.
func TestCtxBuildsTheSameRecordsFromTheCopyAsFromTheDelivery(t *testing.T) {
	t.Parallel()
	rows := cutDeliveries(t)
	// The control: some recorded delivery of each event holds each of these fields, so a body copy
	// without one reads otherwise than its delivery.
	for event, paths := range map[string][]string{
		"pull_request": {
			"pull_request.user.id", "pull_request.user.type", "pull_request.assignees[].login", "pull_request.url", "repository.id", "installation.id",
			"pull_request.created_at", "changes.title{}", "changes.body{}",
		},
		"pull_request_review": {"review.user.id", "review.user.type", "repository.id", "installation.id"},
		"push":                {"repository.id", "installation.id"},
	} {
		for _, path := range paths {
			if !slices.ContainsFunc(rows, func(row cutDelivery) bool {
				return row.event == event && ctxHolds(ctxReadsOf(t, event, row.body)[path])
			}) {
				t.Fatalf("no %s delivery of the test holds %s", event, path)
			}
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &mockPublisher{}
			_, copied, _ := cutPublished(t, publisher, publisher, row.event, row.body)
			want, got := ctxReadsOf(t, row.event, row.body), ctxReadsOf(t, row.event, []byte(copied.GithubBody))
			for _, path := range ctxReads[row.event] {
				if !reflect.DeepEqual(got[path], want[path]) {
					t.Errorf("ctx reads %s = %v from the body copy, want %v as the delivery holds it", path, got[path], want[path])
				}
			}
		})
	}
}

// TestTheDeployProbeReadsThePullRequestsOwnEnvelope: agent-infra's deploy probe of the listener's
// bodies (envoy-cluster/githubbodiesreader/main.go:17,73-86) takes the first envelope on
// notifications.github.*.*.pr.* whose github_event is pull_request and whose github_body is not
// empty, and reads the action of its body. A pull request's own envelope keeps all three.
func TestTheDeployProbeReadsThePullRequestsOwnEnvelope(t *testing.T) {
	t.Parallel()
	for _, row := range cutDeliveries(t) {
		if row.event != "pull_request" {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &mockPublisher{}
			own, _, _ := cutPublished(t, publisher, publisher, row.event, row.body)
			var want struct {
				Action string `json:"action"`
			}
			if err := json.Unmarshal(row.body, &want); err != nil || want.Action == "" {
				t.Fatalf("the delivery names action %q: %v", want.Action, err)
			}
			taken := 0
			for _, item := range own {
				tokens := strings.Split(item.Topic, ".")
				if len(tokens) != 6 || tokens[0] != "notifications" || tokens[1] != "github" || tokens[4] != "pr" {
					continue
				}
				data, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				var envelope struct {
					Event string `json:"github_event"`
					Body  string `json:"github_body"`
				}
				if json.Unmarshal(data, &envelope) != nil || envelope.Event != "pull_request" || envelope.Body == "" {
					continue
				}
				taken++
				var event struct {
					Action string `json:"action"`
				}
				if err := json.Unmarshal([]byte(envelope.Body), &event); err != nil || event.Action != want.Action {
					t.Errorf("the probe reads action %q from %s (%v), want %q", event.Action, item.Topic, err, want.Action)
				}
			}
			if taken != 1 {
				t.Fatalf("the probe takes %d of the delivery's own envelopes, want the pull request's", taken)
			}
		})
	}
}

// The most github_body a recorded delivery's envelopes carry, in bytes: on its own envelopes, the
// fields their readers take; on its body copy, the whole projection with the fields ctx-memory
// reads.
var (
	cutOwnBound  = map[string]int{"pull_request": 640, "pull_request_review": 512, "push": 400}
	cutCopyBound = map[string]int{"pull_request": 1408, "pull_request_review": 768, "push": 640}
)

// TestAnOwnEnvelopeCarriesTheCutBodyAndTheCopyTheWholeOne: the github_body of a delivery's own
// envelopes is cut to the fields their readers take, and its body copy carries the whole
// projection; a recorded delivery's are each within its bound.
func TestAnOwnEnvelopeCarriesTheCutBodyAndTheCopyTheWholeOne(t *testing.T) {
	t.Parallel()
	for _, row := range cutDeliveries(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &mockPublisher{}
			own, copied, _ := cutPublished(t, publisher, publisher, row.event, row.body)
			whole, err := githubbody.Project(row.event, row.body)
			if err != nil {
				t.Fatal(err)
			}
			if copied.GithubBody != whole || copied.GithubBodyOmitted != nil {
				t.Errorf("the body copy carries %d bytes of body and marker %+v, want the whole projection of %d bytes", len(copied.GithubBody), copied.GithubBodyOmitted, len(whole))
			}
			ownBound, copyBound := cutOwnBound[row.event], cutCopyBound[row.event]
			if !row.recorded {
				ownBound, copyBound = len(copied.GithubBody)-1, len(copied.GithubBody)
			}
			if n := len(copied.GithubBody); n > copyBound {
				t.Errorf("the body copy carries %d bytes of body, want at most %d", n, copyBound)
			}
			for _, item := range own {
				if n := len(item.GithubBody); n == 0 || n > ownBound || item.GithubBodyOmitted != nil {
					t.Errorf("%s carries %d bytes of body and marker %+v, want a body of at most %d bytes", item.Topic, n, item.GithubBodyOmitted, ownBound)
				}
				if ownSize, copySize := marshalledSize(t, item), marshalledSize(t, copied); ownSize >= copySize {
					t.Errorf("%s is %d bytes, want fewer than the body copy's %d", item.Topic, ownSize, copySize)
				}
			}
			t.Logf("github_body bytes of %s: delivery %d, own envelope %d, body copy %d", row.name, len(row.body), len(own[len(own)-1].GithubBody), len(copied.GithubBody))
		})
	}
}

// sizedPublisher is a hub whose max payload the listener does not know: it refuses an envelope of
// more than limit bytes as too large.
type sizedPublisher struct {
	mockPublisher
	limit   int64
	refused []string
}

func (p *sizedPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	encoded, err := json.Marshal(item)
	if err != nil {
		return err
	}
	if int64(len(encoded)) > p.limit {
		p.mu.Lock()
		p.refused = append(p.refused, item.Topic)
		p.mu.Unlock()
		return fmt.Errorf("%w: an envelope of %d bytes is past the test hub's %d", bus.ErrTooLarge, len(encoded), p.limit)
	}
	return p.mockPublisher.PublishEachWithin(ctx, item, published)
}

// TestABodyCopyTooLargeGoesAsTheMarkerAndTheOwnEnvelopesKeepTheCutBody: a delivery whose whole
// body is past the hub's limit publishes its own envelopes with the cut body, and its body copy as
// the marker of the delivery, under the identity of its own envelope. The copy logs its omission
// once.
func TestABodyCopyTooLargeGoesAsTheMarkerAndTheOwnEnvelopesKeepTheCutBody(t *testing.T) {
	logged := captureLog(t)
	const limit = 128 << 10
	long := strings.Repeat("A line of a long text.\n", 12<<10)
	review := githubFixtureBody(t, "recorded/pull_request_review-submitted.json")
	deliveries := []cutDelivery{
		{"a pull request with a long body", "pull_request", bodyVariant(t, githubFixtureBody(t, "recorded/pull_request-opened.json"), func(body map[string]any) {
			body["pull_request"].(map[string]any)["body"] = long
		}), false},
		{"a long review that mentions the trigger", "pull_request_review", bodyVariant(t, review, func(body map[string]any) {
			body["review"].(map[string]any)["body"] = "@legion please look\n" + long
		}), false},
		{"a push of a commit with a long message", "push", bodyVariant(t, githubFixtureBody(t, "recorded/push.json"), func(body map[string]any) {
			cutBranchPush(body)
			body["commits"].([]any)[0].(map[string]any)["message"] = "Update the README\n\n" + long
		}), false},
	}
	for _, hub := range []struct {
		name    string
		start   func() (Publisher, *mockPublisher, func() int)
		refused int
	}{
		{"a hub that tells its limit", func() (Publisher, *mockPublisher, func() int) {
			publisher := &bodyPublisher{maxPayload: limit}
			return publisher, &publisher.mockPublisher, func() int { return publisher.refused }
		}, 0},
		{"a hub that refuses past its limit", func() (Publisher, *mockPublisher, func() int) {
			publisher := &sizedPublisher{limit: limit}
			return publisher, &publisher.mockPublisher, func() int { return len(publisher.refused) }
		}, 1},
	} {
		for _, row := range deliveries {
			t.Run(hub.name+"/"+row.name, func(t *testing.T) {
				logged.Reset()
				publisher, sent, refused := hub.start()
				own, copied, delivery := cutPublished(t, publisher, sent, row.event, row.body)
				for _, item := range own {
					if item.GithubBody == "" || item.GithubBodyOmitted != nil || len(item.GithubBody) > cutOwnBound[row.event] {
						t.Errorf("%s carries %d bytes of body and marker %+v, want the cut body", item.Topic, len(item.GithubBody), item.GithubBodyOmitted)
					}
				}
				marker := copied.GithubBodyOmitted
				if copied.GithubBody != "" || marker == nil || marker.BodyBytes != int64(len(row.body)) || marker.Delivery != delivery || marker.Event != row.event || copied.GithubEvent != row.event {
					t.Fatalf("the body copy carries %d bytes of body, event %q and marker %+v, want the marker of the delivery's %d bytes", len(copied.GithubBody), copied.GithubEvent, marker, len(row.body))
				}
				last := own[len(own)-1]
				if copied.EventID != last.EventID || copied.TraceID != last.TraceID || copied.IssuedAt != last.IssuedAt || copied.DedupeKey != last.DedupeKey || copied.Payload != last.Payload {
					t.Errorf("the body copy is event %s trace %s issued %d under %q, want its own envelope's %s, %s, %d and %q with its payload", copied.EventID, copied.TraceID, copied.IssuedAt, copied.DedupeKey, last.EventID, last.TraceID, last.IssuedAt, last.DedupeKey)
				}
				if got := refused(); got != hub.refused {
					t.Errorf("the hub refused %d envelopes, want %d", got, hub.refused)
				}
				lines := linesStarting(logged.String(), "github body copy omitted ")
				if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf("delivery=%q", delivery)) || !strings.Contains(lines[0], " topic="+copied.Topic+" ") || !strings.HasSuffix(lines[0], " copy=marker") {
					t.Errorf("github body copy omitted lines = %q, want one for delivery %s on %s with copy=marker", lines, delivery, copied.Topic)
				}
			})
		}
	}
}
