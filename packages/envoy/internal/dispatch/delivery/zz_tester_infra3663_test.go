package delivery

// TESTER (Legion INFRA-3663 independent check; scratch commit, never for delivery). The merge
// window reads nothing from GitHub for an issue, comment, review comment or sub-issue delivery:
// each envelope the listener's own webhook handler makes of one, and that envelope with a body
// that does not decode, a marker or a body naming another repository, gives the window the source
// of the same envelope with no body, and Dispatch's intake route returns without reaching the
// store or GitHub (the Intake here has neither, so a path that reads panics or errors).

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/webhook"
)

const testerRepo = "scrubbed-login-1/Hello-World"

type testerPublisher struct {
	max   int64
	items []contracts.Envelope
}

func (p *testerPublisher) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	p.items = append(p.items, item)
	if published != nil {
		published(item.Topic, false, false)
	}
	return nil
}

func (p *testerPublisher) MaxPayload(context.Context) (int64, bool) {
	return p.max, p.max > 0
}

func testerRead(t *testing.T, path ...string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(path...))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func testerChange(t *testing.T, raw []byte, change func(map[string]any)) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		t.Fatal(err)
	}
	change(body)
	out, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func testerObj(body map[string]any, keys ...string) map[string]any {
	var value any = body
	for _, key := range keys {
		object, _ := value.(map[string]any)
		value = object[key]
	}
	object, _ := value.(map[string]any)
	return object
}

// testerEnvelopes is what the listener's webhook handler publishes for one delivery.
func testerEnvelopes(t *testing.T, event string, body []byte, bodies bool, max int64) []contracts.Envelope {
	t.Helper()
	publisher := &testerPublisher{max: max}
	handler := webhook.GitHubHandler("s", "@legion", "", publisher, nil, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), webhook.WithBodies(bodies))
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", uuid.NewString())
	req.Header.Set("X-GitHub-Event", event)
	mac := hmac.New(sha256.New, []byte("s"))
	mac.Write(body)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: the listener answered HTTP %d %q", event, rec.Code, rec.Body.String())
	}
	return publisher.items
}

func testerSource(t *testing.T, repos []string, envelope contracts.Envelope) (windowSource, error) {
	t.Helper()
	var fields map[string]json.RawMessage
	var payload map[string]string
	if envelope.Payload != "" {
		if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
			t.Fatalf("%s: the payload does not decode: %v", envelope.Topic, err)
		}
		payload = flatPayload(fields)
	}
	return windowSourceOf(repos, &envelope, payload, fields)
}

// testerRoute is Dispatch's intake route of the envelope on an Intake with no store and no GitHub
// client: a route that reaches either panics or errors.
func testerRoute(repos []string, envelope contracts.Envelope) (handled bool, err error, panicked any) {
	defer func() { panicked = recover() }()
	in := &Intake{windowRepos: repos}
	handled, err = in.route(context.Background(), nil, &envelope)
	return handled, err, panicked
}

func testerDescribe(e contracts.Envelope) string {
	switch {
	case e.GithubBodyOmitted != nil:
		return fmt.Sprintf("marker(event=%s number=%q)", e.GithubBodyOmitted.Event, e.GithubBodyOmitted.Number)
	case e.GithubBody != "":
		return fmt.Sprintf("body(%d bytes)", len(e.GithubBody))
	}
	return "none"
}

func TestTesterTheWindowReadsNothingForTheFourKinds(t *testing.T) {
	repos := []string{testerRepo, "example-org/example-repo"}
	fixture := func(name string) []byte {
		return testerRead(t, "..", "..", "..", "scripts", "fixtures", "github", name)
	}
	e2e := func(name string) []byte {
		return testerRead(t, "..", "..", "..", "..", "dispatch", "e2e", "testdata", "github-provider", "events", name)
	}
	opened := fixture("recorded/issues-opened.json")
	comment := fixture("recorded/issue_comment-created.json")
	review := fixture("recorded/pull_request_review_comment-created.json")
	subAdded := e2e("sub_issues.sub_issue_added.mutated.json")
	parentAdded := testerChange(t, subAdded, func(b map[string]any) {
		b["action"], b["parent_issue_repo"] = "parent_issue_added", b["sub_issue_repo"]
		delete(b, "sub_issue_repo")
	})
	mention := testerChange(t, comment, func(b map[string]any) { testerObj(b, "comment")["body"] = "@legion please look" })
	long := strings.Repeat("x", 60000)
	rows := []struct {
		name, event string
		body        []byte
		max         int64
	}{
		{"issues opened", "issues", opened, 0},
		{"issues edited", "issues", fixture("recorded/issues-edited.json"), 0},
		{"issue comment created", "issue_comment", comment, 0},
		{"issue comment edited", "issue_comment", fixture("recorded/issue_comment-edited.json"), 0},
		{"issue comment deleted", "issue_comment", fixture("recorded/issue_comment-deleted.json"), 0},
		{"review comment created", "pull_request_review_comment", review, 0},
		{"sub-issue added", "sub_issues", subAdded, 0},
		{"parent added", "sub_issues", parentAdded, 0},
		{"comment that mentions the trigger", "issue_comment", mention, 0},
		{"comment on a pull request", "issue_comment", testerChange(t, comment, func(b map[string]any) {
			testerObj(b, "issue")["pull_request"] = map[string]any{"url": "https://example.invalid/repos/scrubbed-login-1/Hello-World/pulls/1"}
		}), 0},
		{"issue that is a pull request", "issues", testerChange(t, opened, func(b map[string]any) {
			testerObj(b, "issue")["pull_request"] = map[string]any{"url": "https://example.invalid/repos/scrubbed-login-1/Hello-World/pulls/1"}
		}), 0},
		{"issue without assignees (marker)", "issues", testerChange(t, opened, func(b map[string]any) { delete(testerObj(b, "issue"), "assignees") }), 0},
		{"comment without html_url (marker)", "issue_comment", testerChange(t, comment, func(b map[string]any) { delete(testerObj(b, "comment"), "html_url") }), 0},
		{"comment of 60,000 characters on a 32 KiB hub (marker)", "issue_comment", testerChange(t, comment, func(b map[string]any) { testerObj(b, "comment")["body"] = long }), 32 << 10},
		{"mention of 60,000 characters on a 32 KiB hub (marker)", "issue_comment", testerChange(t, comment, func(b map[string]any) { testerObj(b, "comment")["body"] = "@legion " + long }), 32 << 10},
		{"hand-made fixture issue-comment-created", "issue_comment", fixture("issue-comment-created.json"), 0},
		{"hand-made fixture sub-issues-added", "sub_issues", fixture("sub-issues-added.json"), 0},
	}
	checked, own := 0, 0
	var sample *contracts.Envelope
	for _, bodies := range []bool{true, false} {
		for _, row := range rows {
			for _, item := range testerEnvelopes(t, row.event, row.body, bodies, row.max) {
				if strings.HasSuffix(item.Topic, "."+contracts.GithubBodyKind) {
					// The intake does not take the body subject (githubIntakeSubjects).
					fmt.Printf("TESTER-WINDOW-SKIP %s | bodies=%v | %s | %s\n", row.name, bodies, item.Topic, testerDescribe(item))
					continue
				}
				own++
				stripped := item
				stripped.GithubEvent, stripped.GithubBody, stripped.GithubBodyOmitted = "", "", nil
				want, wantErr := testerSource(t, repos, stripped)
				if wantErr != nil || want.repo != "" {
					t.Errorf("%s, bodies %v: %s with no body gives the window repository %q, owing %q, error %v, want nothing", row.name, bodies, item.Topic, want.repo, want.owes, wantErr)
				}
				variants := []struct {
					name     string
					envelope contracts.Envelope
				}{{"as the listener sent it", item}}
				bad := item
				bad.GithubEvent, bad.GithubBody, bad.GithubBodyOmitted = row.event, "{", nil
				variants = append(variants, struct {
					name     string
					envelope contracts.Envelope
				}{"a body that does not decode", bad})
				marked := item
				markerRepo, markerNumber := testerMarkerTarget(repos, item.Topic)
				marked.GithubEvent, marked.GithubBody = row.event, ""
				marked.GithubBodyOmitted = &contracts.EnvelopeGithubBodyOmitted{BodyOmitted: "tester", BodyBytes: 1, Event: row.event, Delivery: "tester",
					Repository: markerRepo, ObjectID: "1", Number: markerNumber}
				// Observation only: a marker with no top-level github_event, which the listener does
				// not make (contracts.GithubBodyMarker sets it).
				blank := marked
				blank.GithubEvent = ""
				variants = append(variants, struct {
					name     string
					envelope contracts.Envelope
				}{"observe: a marker with no top-level github_event", blank})
				variants = append(variants, struct {
					name     string
					envelope contracts.Envelope
				}{"a marker naming the subject's own number", marked})
				if item.GithubBody != "" {
					other := item
					var body map[string]any
					if err := json.Unmarshal([]byte(item.GithubBody), &body); err == nil {
						if repository := testerObj(body, "repository"); repository != nil {
							repository["full_name"] = "acme/other"
						} else {
							body["repository"] = map[string]any{"full_name": "acme/other"}
						}
						encoded, _ := json.Marshal(body)
						other.GithubBody = string(encoded)
						variants = append(variants, struct {
							name     string
							envelope contracts.Envelope
						}{"a body naming another repository", other})
					}
				}
				for _, v := range variants {
					checked++
					got, err := testerSource(t, repos, v.envelope)
					handled, routeErr, panicked := testerRoute(repos, v.envelope)
					fmt.Printf("TESTER-WINDOW %s | bodies=%v | %s | %s | %s | repo=%q owes=%q err=%v | route handled=%v err=%v panic=%v\n", row.name, bodies, item.Topic,
						v.name, testerDescribe(v.envelope), got.repo, got.owes, err, handled, routeErr, panicked)
					if strings.HasPrefix(v.name, "observe:") {
						continue
					}
					if err != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("%s, bodies %v, %s, %s: the window's source is repository %q owing %q (error %v), want that of the envelope with no body, repository %q owing %q",
							row.name, bodies, item.Topic, v.name, got.repo, got.owes, err, want.repo, want.owes)
					}
					if handled || routeErr != nil || panicked != nil {
						t.Errorf("%s, bodies %v, %s, %s: the intake route answered handled %v, error %v, panic %v, want nothing done", row.name, bodies, item.Topic, v.name, handled, routeErr, panicked)
					}
				}
				if sample == nil {
					sample = &item
				}
			}
		}
	}
	fmt.Printf("TESTER-WINDOW-COUNT own=%d variants=%d\n", own, checked)
	if own == 0 || sample == nil {
		t.Fatal("the listener made no envelope to check")
	}

	// Controls: the same instrument sees a window that would read. An issue envelope that names a
	// pull request event with a body that does not decode records a gap; one with a review's
	// marker owes the marker's read and reaches the store.
	bad := *sample
	bad.GithubEvent, bad.GithubBody, bad.GithubBodyOmitted = "pull_request", "{", nil
	got, err := testerSource(t, repos, bad)
	handled, routeErr, panicked := testerRoute(repos, bad)
	fmt.Printf("TESTER-WINDOW-CONTROL malformed pull_request body on %s | repo=%q err=%v | route err=%v panic=%v\n", sample.Topic, got.repo, err, routeErr, panicked)
	if !errors.Is(err, errWindowMalformed) || got.repo != testerRepo || (routeErr == nil && panicked == nil) {
		t.Errorf("control: a pull request body that does not decode gives repository %q, error %v, route error %v, panic %v; want a gap of %s", got.repo, err, routeErr, panicked, testerRepo)
	}
	_ = handled
	marked := *sample
	marked.Topic = "notifications.github.scrubbed-login-1.Hello-World.pr.7.review"
	marked.GithubEvent, marked.GithubBody = "pull_request_review", ""
	marked.GithubBodyOmitted = &contracts.EnvelopeGithubBodyOmitted{BodyOmitted: "tester", BodyBytes: 1, Event: "pull_request_review", Delivery: "tester",
		Repository: testerRepo, ObjectID: "1", Number: "7"}
	got, err = testerSource(t, repos, marked)
	_, routeErr, panicked = testerRoute(repos, marked)
	fmt.Printf("TESTER-WINDOW-CONTROL review marker on %s | repo=%q owes=%q number=%d err=%v | route err=%v panic=%v\n", sample.Topic, got.repo, got.owes, got.number, err, routeErr, panicked != nil)
	if err != nil || got.owes != windowRepairMarker || got.number != 7 || (routeErr == nil && panicked == nil) {
		t.Errorf("control: a review's marker gives owes %q number %d error %v, route error %v, panic %v; want the marker's read of number 7 and a route that reaches the store",
			got.owes, got.number, err, routeErr, panicked)
	}
}

// testerMarkerTarget is the watched repository and the item number that the envelope's subject
// names, or the number 1 where the subject names none (a repository's mention subject), so a marker
// on it passes githubbody.Of's own check of repository and number.
func testerMarkerTarget(repos []string, topic string) (string, string) {
	tokens := strings.Split(topic, ".")
	repo := testerRepo
	for _, r := range repos {
		owner, name, _ := strings.Cut(r, "/")
		if len(tokens) > 3 && strings.EqualFold(contracts.SanitizeSubjectSegment(owner), tokens[2]) && strings.EqualFold(contracts.SanitizeSubjectSegment(name), tokens[3]) {
			repo = r
		}
	}
	number := "1"
	if len(tokens) > 5 && (tokens[4] == "pr" || tokens[4] == "issue") {
		number = tokens[5]
	}
	return repo, number
}
