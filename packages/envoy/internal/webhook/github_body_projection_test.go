package webhook

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
)

//nolint:paralleltest // captureLog changes the process-wide logger.
func TestTheRouteProjectsRecordedGitHubBodies(t *testing.T) {
	logged := captureLog(t)
	for _, row := range []struct {
		event, fixture, object, drop string
		decode                       func(githubbody.Body) (any, error)
	}{
		{"pull_request", "pull_request-closed.json", "pull_request", "changed_files", func(b githubbody.Body) (any, error) { return githubbody.PullRequestOf(b) }},
		{"pull_request_review", "pull_request_review-submitted.json", "review", "commit_id", func(b githubbody.Body) (any, error) { return githubbody.ReviewOf(b) }},
		{"push", "push.json", "", "before", func(b githubbody.Body) (any, error) { return githubbody.PushOf(b) }},
	} {
		t.Run(row.event, func(t *testing.T) {
			logged.Reset()
			raw := githubFixtureBody(t, "recorded/"+row.fixture)
			publisher := &bodyPublisher{maxPayload: 1 << 20}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
			if rec := serveSigned(handler, row.event, uuid.NewString(), raw, "", ""); rec.Code != http.StatusOK || len(publisher.published) != 2 {
				t.Fatalf("status = %d %q, published %d envelopes, want 200, the delivery's envelope and its body copy", rec.Code, rec.Body.String(), len(publisher.published))
			}
			item, copied := publisher.published[0], publisher.published[1]
			if item.GithubEvent != row.event || item.GithubBody == "" || item.GithubBodyOmitted != nil {
				t.Fatalf("event = %q, body = %d bytes, marker = %v", item.GithubEvent, len(item.GithubBody), item.GithubBodyOmitted)
			}
			whole, err := githubbody.Project(row.event, raw)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(copied.Topic, ".body") || copied.GithubBody != whole || copied.GithubEvent != row.event {
				t.Fatalf("the last envelope is on %s with %d bytes of %q, want the body subject with the whole projection", copied.Topic, len(copied.GithubBody), copied.GithubEvent)
			}
			decode := func(envelope contracts.Envelope) any {
				t.Helper()
				body, err := githubbody.Of(envelope)
				if err != nil {
					t.Fatal(err)
				}
				view, err := row.decode(body)
				if err != nil {
					t.Fatal(err)
				}
				return view
			}
			original := copied
			original.GithubBody = string(raw)
			want := decode(original)

			projected := bodyObject(t, []byte(copied.GithubBody))
			object := projected
			if row.object != "" {
				object = bodyObject(t, projected[row.object])
			}
			if _, ok := object[row.drop]; !ok {
				t.Fatalf("negative control: field %s is absent before removal", row.drop)
			}
			delete(object, row.drop)
			if row.object != "" {
				projected[row.object] = encodeBodyObject(t, object)
			}
			missing := copied
			missing.GithubBody = string(encodeBodyObject(t, projected))
			if reflect.DeepEqual(decode(missing), want) {
				t.Fatalf("negative control did not detect removal of %s", row.drop)
			}
			t.Logf("negative control detected removal of %s", row.drop)
			if !reflect.DeepEqual(decode(copied), want) {
				t.Error("decoder returned different data from the body copy's projection and the original body")
			}

			t.Logf("%s github_body: %d -> %d bytes on its own envelope, %d on its body copy", row.event, len(raw), len(item.GithubBody), len(copied.GithubBody))
			for _, envelope := range []contracts.Envelope{item, copied} {
				if len(envelope.GithubBody) >= len(raw)/4 {
					t.Errorf("%s stored %d bytes, want less than a quarter of the %d-byte webhook", envelope.Topic, len(envelope.GithubBody), len(raw))
				}
			}
			repository := bodyObject(t, projected["repository"])
			if _, ok := repository["url"]; ok {
				t.Error("the projection retains repository.url, which no decoder reads")
			}
			lines := bodyLines(logged.String())
			if len(lines) != 2 {
				t.Fatalf("github published lines = %q, want the delivery's and its body copy's", lines)
			}
			for i, line := range lines {
				if !slices.Contains(line, "body=projected") || !slices.Contains(line, "body_projection_bytes="+strconv.Itoa(len(publisher.published[i].GithubBody))) {
					t.Errorf("github published line %q, want one that reports the size of its envelope's projection", line)
				}
			}
		})
	}
}

func TestTheProjectionPreservesRepositoryFallbackAndFoldedKeys(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, event, raw string
		decode           func(githubbody.Body) (any, error)
	}{
		{
			"repository fallback", "pull_request",
			`{"action":"opened","number":7,"repository":{"name":"widgets","owner":{"login":"acme","id":42}},"pull_request":{"number":7,"base":{"repo":{"full_name":"acme/widgets"}}}}`,
			func(b githubbody.Body) (any, error) { return githubbody.PullRequestOf(b) },
		},
		{
			"Unicode case folding", "pull_request_review",
			`{"action":"submitted","repository":{"full_name":"acme/widgets"},"pull_request":{"number":7},"review":{"id":70,"\u017ftate":"approved"}}`,
			func(b githubbody.Body) (any, error) { return githubbody.ReviewOf(b) },
		},
		{
			"lookalike ID must not override", "pull_request_review",
			`{"action":"submitted","repository":{"full_name":"acme/widgets"},"pull_request":{"number":7},"review":{"id":70,"\u0130d":71}}`,
			func(b githubbody.Body) (any, error) { return githubbody.ReviewOf(b) },
		},
		{
			"last folded match wins", "pull_request_review",
			`{"action":"submitted","repository":{"full_name":"acme/widgets"},"pull_request":{"number":7},"review":{"state":"commented","\u017ftate":"approved"}}`,
			func(b githubbody.Body) (any, error) { return githubbody.ReviewOf(b) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &bodyPublisher{}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
			rec := serveSigned(handler, row.event, uuid.NewString(), []byte(row.raw), "", "")
			if rec.Code != http.StatusOK || len(publisher.published) != 2 {
				t.Fatalf("status = %d, published %d envelopes, want 200, the delivery's envelope and its body copy", rec.Code, len(publisher.published))
			}
			own, bodyCopy := publisher.published[0], publisher.published[1]
			if want := "notifications.github.acme.widgets." + contracts.GithubBodyKind; bodyCopy.Topic != want {
				t.Errorf("the body copy went to %s, want %s", bodyCopy.Topic, want)
			}
			whole, err := githubbody.Project(row.event, []byte(row.raw))
			if err != nil {
				t.Fatal(err)
			}
			if bodyCopy.GithubBody != whole {
				t.Errorf("the body copy carries %s, want the whole projection %s", bodyCopy.GithubBody, whole)
			}
			bodyCopy.Topic, bodyCopy.GithubBody = own.Topic, own.GithubBody
			if !reflect.DeepEqual(bodyCopy, own) {
				t.Errorf("the body copy differs from the delivery's envelope beyond its subject and body:\n copy %+v\n own  %+v", bodyCopy, own)
			}
			decode := func(item contracts.Envelope) (any, error) {
				body, err := githubbody.Of(item)
				if err != nil {
					return nil, err
				}
				return row.decode(body)
			}
			original := own
			original.GithubBody = row.raw
			want, err := decode(original)
			if err != nil {
				t.Fatalf("decode original: %v", err)
			}
			// These bodies hold only fields the cut keeps, so the delivery's own envelope decodes
			// as its body copy does.
			for _, projected := range []contracts.Envelope{own, publisher.published[1]} {
				got, err := decode(projected)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("decode the projection on %s = %+v, %v; want %+v", projected.Topic, got, err, want)
				}
			}
		})
	}
}

func TestTheRouteProjectsABranchPushWithoutChangingRawCommits(t *testing.T) {
	t.Parallel()
	const commits = `[ { "id":"1", "message":"<test>", "added":[], "modified":[".github/CODEOWNERS"], "removed":[] } ]`
	raw := []byte(`{"ref":"refs/heads/main","action":"test","forced":false,"commits":` + commits + `,
		"head_commit":{"message":"a push","url":"unused"},"repository":{"id":987654321,"full_name":"acme/widgets",
		"pushed_at":1700000000,"url":"unused"},"sender":{"login":"octocat","id":123}}`)
	publisher := &bodyPublisher{}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true), WithRepositoryCache(true))
	if rec := serveSigned(handler, "push", uuid.NewString(), raw, "", ""); rec.Code != http.StatusOK || len(publisher.published) != 3 {
		t.Fatalf("status = %d %q, published %d envelopes, want 200 and the push, cache notification and body copy", rec.Code, rec.Body.String(), len(publisher.published))
	}
	if got := publisher.published[2].Topic; got != "notifications.github.acme.widgets.body" {
		t.Fatalf("last topic = %s, want the body copy", got)
	}
	own, copied := publisher.published[0], publisher.published[2]
	fields := bodyObject(t, []byte(copied.GithubBody))
	if string(fields["action"]) != `"test"` || string(fields["commits"]) != commits {
		t.Error("the body copy's projection changed the action or the bytes of the commits")
	}
	for _, object := range []string{"head_commit", "repository", "sender"} {
		nested := bodyObject(t, fields[object])
		if _, ok := nested["url"]; ok {
			t.Errorf("the projection retains %s.url", object)
		}
		if _, ok := nested["id"]; ok && object != "repository" {
			t.Errorf("the projection retains %s.id", object)
		}
	}
	// The copy keeps repository.id, as sent: ctx-memory reads it (bus.rs:625-629).
	if id := string(bodyObject(t, fields["repository"])["id"]); id != "987654321" {
		t.Errorf("the body copy carries repository.id %q, want 987654321 as the delivery sent it", id)
	}
	// The push's own envelope keeps of each commit the paths the merge window reads.
	if cut := bodyObject(t, []byte(own.GithubBody)); string(cut["commits"]) != `[{"added":[],"modified":[".github/CODEOWNERS"],"removed":[]}]` {
		t.Errorf("the own envelope carries commits %s, want each commit's added, modified and removed paths alone", cut["commits"])
	}
}

func TestTheRouteOmitsBodiesOfOtherGitHubEvents(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		event, fixture string
		topics         int
	}{
		{"issues", "recorded/issues-opened.json", 1},
		{"merge_group", "recorded/merge_group-checks_requested.json", 1},
		{"pull_request_review_comment", "recorded/pull_request_review_comment-created.json", 1},
		{"issue_comment", "issue-comment-pr-created.json", 3},
		{"workflow_run", "workflow-run-default-branch-push.json", 2},
		{"check_run", "check-run-actions-job-without-pr.json", 1},
	} {
		t.Run(row.event, func(t *testing.T) {
			t.Parallel()
			publisher := &bodyPublisher{tooLarge: true}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
			raw := githubFixtureBody(t, row.fixture)
			if row.event == "issue_comment" {
				raw = bodyVariant(t, raw, func(body map[string]any) {
					body["comment"].(map[string]any)["body"] = "@legion please look"
				})
			}
			if rec := serveSigned(handler, row.event, uuid.NewString(), raw, "", ""); rec.Code != http.StatusOK || len(publisher.published) != row.topics {
				t.Fatalf("status = %d %q, published %d envelopes, want 200 and %d envelopes", rec.Code, rec.Body.String(), len(publisher.published), row.topics)
			}
			if publisher.refused != 0 {
				t.Errorf("the publisher refused %d envelopes with a body, want none", publisher.refused)
			}
			for _, item := range publisher.published {
				if item.GithubEvent != "" || item.GithubBody != "" || item.GithubBodyOmitted != nil || item.Payload == "" {
					t.Errorf("%s carries %q, %d body bytes, marker %v, payload %q, want just the payload", item.Topic, item.GithubEvent, len(item.GithubBody), item.GithubBodyOmitted, item.Payload)
				}
			}
		})
	}
}

func bodyObject(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		t.Fatalf("decode body object: %v", err)
	}
	return fields
}

func encodeBodyObject(t *testing.T, fields map[string]json.RawMessage) []byte {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
