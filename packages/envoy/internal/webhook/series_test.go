package webhook

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// testHook is the X-GitHub-Hook-ID the GitHub deliveries of this file carry: an App webhook's id.
const testHook = "530187643"

// seriesRig is a GitHub and a Slack route counting into one registry, as the listener mounts them.
type seriesRig struct {
	met       *metrics.Registry
	github    http.HandlerFunc
	slack     http.HandlerFunc
	publisher *mockPublisher
	recorder  *mockRecorder
}

func newSeriesRig() *seriesRig {
	rig := &seriesRig{met: metrics.New(), publisher: &mockPublisher{}, recorder: &mockRecorder{}}
	series := WithSeries(NewSeries(rig.met))
	bodies := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	rig.github = GitHubHandler("secret", "@legion", "", rig.publisher, rig.recorder, bodies, series)
	rig.slack = SlackHandler("secret", rig.publisher, bodies, series)
	return rig
}

// postGitHub serves one GitHub delivery of event with body, signed when signed is set, and returns
// its status. An empty event or delivery leaves that header out.
func (rig *seriesRig) postGitHub(t *testing.T, event, delivery, body string, signed bool) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	if delivery != "" {
		req.Header.Set("X-GitHub-Delivery", delivery)
	}
	if event != "" {
		req.Header.Set("X-GitHub-Event", event)
	}
	req.Header.Set("X-GitHub-Hook-ID", testHook)
	signature := githubSign("secret", []byte(body))
	if !signed {
		signature = githubSign("another secret", []byte(body))
	}
	req.Header.Set("X-Hub-Signature-256", signature)
	rr := httptest.NewRecorder()
	rig.github.ServeHTTP(rr, req)
	return rr.Code
}

// postSlack serves one Slack event with body, signed when signed is set, and returns its status.
func (rig *seriesRig) postSlack(t *testing.T, body string, signed bool) int {
	t.Helper()
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	secret := "secret"
	if !signed {
		secret = "another secret"
	}
	req := httptest.NewRequest(http.MethodPost, "/webhook/slack", strings.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", slackSign(secret, timestamp, []byte(body)))
	rr := httptest.NewRecorder()
	rig.slack.ServeHTTP(rr, req)
	return rr.Code
}

// scrape is the registry's /metrics text.
func (rig *seriesRig) scrape() string {
	rr := httptest.NewRecorder()
	rig.met.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return rr.Body.String()
}

// sample is the value body writes for series, a metric's name with its label text, and false when
// it writes no sample of it.
func sample(body, series string) (string, bool) {
	for line := range strings.Lines(body) {
		if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), series+" "); ok {
			return value, true
		}
	}
	return "", false
}

// deliveryCell is the series of envoy_webhook_deliveries_total that a delivery of route, event and
// hook with action and result counts in.
func deliveryCell(route, event, hook, action, result string) string {
	return fmt.Sprintf("envoy_webhook_deliveries_total{route=%q,event=%q,hook=%q,action=%q,result=%q}", route, event, hook, action, result)
}

const (
	checkRunCompleted = `{"action": "completed",
		"check_run": {"id": 7, "name": "unit-tests", "status": "completed", "conclusion": "success", "head_sha": "deadbeef", "pull_requests": [{"number": 42}]},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}}`
	issueCommentCreated = `{"action": "created", "issue": {"number": 42, "title": "an issue"},
		"comment": {"body": "a comment", "user": {"login": "octocat"}}, "sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}}`
	pushToMain = `{"ref": "refs/heads/main", "sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}}`
	pingBody     = `{"zen": "Keep it logically awesome.", "hook_id": 530187643}`
	issuesOpened = `{"action": "opened", "issue": {"number": 43, "title": "another issue", "user": {"login": "octocat"}},
		"sender": {"login": "octocat", "type": "User"},
		"repository": {"name": "legion", "owner": {"login": "sjawhar"}, "full_name": "sjawhar/legion"}}`
	slackMention = `{"type": "event_callback", "event_id": "ev-9", "team_id": "T01234567",
		"event": {"type": "app_mention", "channel": "C01234567", "user": "U01234567", "text": "<@U0BOT> look"}}`
	slackChallenge = `{"type": "url_verification", "challenge": "test-challenge"}`
)

// Each GitHub delivery whose signature verifies counts once in envoy_webhook_deliveries_total by
// its route, its X-GitHub-Event, its payload's action through the action list, its
// X-GitHub-Hook-ID and what the handler did with it: ci_recorded for the CI branch, which publishes
// nothing, published, ignored for an event published nowhere, refused for a body that is no JSON
// or an envelope the bus refuses, and failed for a CI record or a publish that failed and was
// answered 503, each redelivery of it again. A Slack delivery counts by its kind, with the action
// and the hook none. Each counted delivery's body size is observed in envoy_webhook_body_bytes of
// its route.
func TestEveryVerifiedGitHubDeliveryIsCountedByRouteEventActionAndHook(t *testing.T) {
	t.Parallel()
	rig := newSeriesRig()
	type row struct {
		name       string
		serve      func() int
		code       int
		cell       string
		route      string
		bodyLength int
	}
	github := func(name, event, delivery, body string, code int, action, result string, before func()) row {
		return row{name, func() int {
			if before != nil {
				before()
			}
			return rig.postGitHub(t, event, delivery, body, true)
		}, code, deliveryCell("github", event, testHook, action, result), "github", len(body)}
	}
	slack := func(name, body string, code int, event, result string, before func()) row {
		return row{name, func() int {
			if before != nil {
				before()
			}
			return rig.postSlack(t, body, true)
		}, code, deliveryCell("slack", event, "none", "none", result), "slack", len(body)}
	}
	recordFails := func() { rig.recorder.err = errors.New("the CI record's bucket does not answer") }
	recordAnswers := func() { rig.recorder.err = nil }
	publishFails := func() { rig.publisher.err = errors.New("the bus does not answer") }
	publishRefused := func() { rig.publisher.err = fmt.Errorf("publish refused: %w", bus.ErrRefused) }
	publishAnswers := func() { rig.publisher.err = nil }

	for _, row := range []row{
		github("a check run of a pull request", "check_run", "d-1", checkRunCompleted, http.StatusOK, "completed", "ci_recorded", nil),
		github("a comment", "issue_comment", "d-2", issueCommentCreated, http.StatusOK, "created", "published", nil),
		github("a push", "push", "d-3", pushToMain, http.StatusOK, "none", "published", nil),
		github("a ping", "ping", "d-4", pingBody, http.StatusOK, "none", "ignored", nil),
		github("a signed body that is no JSON", "issues", "d-5", `{"action": "opened"`, http.StatusBadRequest, "none", "refused", nil),
		github("a CI record that fails", "check_run", "d-6", checkRunCompleted, http.StatusServiceUnavailable, "completed", "failed", recordFails),
		github("its redelivery, which fails again", "check_run", "d-6", checkRunCompleted, http.StatusServiceUnavailable, "completed", "failed", nil),
		github("its redelivery once the record answers", "check_run", "d-6", checkRunCompleted, http.StatusOK, "completed", "ci_recorded", recordAnswers),
		github("a publish that fails", "issues", "d-7", issuesOpened, http.StatusServiceUnavailable, "opened", "failed", publishFails),
		github("a publish the bus refuses", "issues", "d-8", issuesOpened, http.StatusUnprocessableEntity, "opened", "refused", publishRefused),
		github("a publish that stores", "issues", "d-9", issuesOpened, http.StatusOK, "opened", "published", publishAnswers),
		slack("a Slack mention", slackMention, http.StatusOK, "mention", "published", nil),
		slack("Slack's handshake", slackChallenge, http.StatusOK, "message", "ignored", nil),
		slack("a Slack publish that fails", slackMention, http.StatusServiceUnavailable, "mention", "failed", publishFails),
		slack("a signed Slack body that is no JSON", `{"type": "event_callback"`, http.StatusBadRequest, "message", "refused", publishAnswers),
	} {
		before := rig.scrape()
		cellBefore, _ := sample(before, row.cell)
		countBefore, _ := sample(before, fmt.Sprintf("envoy_webhook_body_bytes_count{route=%q}", row.route))
		sumBefore, _ := sample(before, fmt.Sprintf("envoy_webhook_body_bytes_sum{route=%q}", row.route))
		if code := row.serve(); code != row.code {
			t.Fatalf("%s: answered %d; want %d", row.name, code, row.code)
		}
		after := rig.scrape()
		if got, ok := sample(after, row.cell); !ok || atoi(got) != atoi(cellBefore)+1 {
			t.Fatalf("%s: %s reads %q (written: %v), from %q; want one more:\n%s", row.name, row.cell, got, ok, cellBefore, after)
		}
		count, _ := sample(after, fmt.Sprintf("envoy_webhook_body_bytes_count{route=%q}", row.route))
		sum, _ := sample(after, fmt.Sprintf("envoy_webhook_body_bytes_sum{route=%q}", row.route))
		if atoi(count) != atoi(countBefore)+1 || atoi(sum) != atoi(sumBefore)+row.bodyLength {
			t.Fatalf("%s: the %s body sizes read count %q and sum %q, from %q and %q; want one more and %d more bytes", row.name, row.route, count, sum, countBefore, sumBefore, row.bodyLength)
		}
		if got, ok := sample(after, fmt.Sprintf("envoy_webhook_body_bytes_max{route=%q}", row.route)); !ok || atoi(got) < row.bodyLength {
			t.Fatalf("%s: the %s body size maximum reads %q (written: %v); want at least %d", row.name, row.route, got, ok, row.bodyLength)
		}
	}
}

// atoi is value, a count or a whole number of bytes the scrape wrote, as an int; an empty value is
// a series not written yet, 0.
func atoi(value string) int {
	n, _ := strconv.Atoi(value)
	return n
}

// A delivery the route refuses at its header or signature check counts in
// envoy_webhook_refused_total by its route and reason, and nowhere else: no delivery, no body size,
// and no value of its unsigned headers, its event or its hook, in any series.
func TestAnUnverifiedDeliveryIsCountedRefusedWithNoEventOrHook(t *testing.T) {
	t.Parallel()
	rig := newSeriesRig()
	if code := rig.postGitHub(t, "", "d-1", issuesOpened, true); code != http.StatusBadRequest {
		t.Fatalf("a delivery with no event answered %d; want 400", code)
	}
	if code := rig.postGitHub(t, "forged_event", "", issuesOpened, true); code != http.StatusBadRequest {
		t.Fatalf("a delivery with no delivery id answered %d; want 400", code)
	}
	if code := rig.postGitHub(t, "forged_event", "d-2", issuesOpened, false); code != http.StatusUnauthorized {
		t.Fatalf("a delivery whose signature does not check answered %d; want 401", code)
	}
	if code := rig.postSlack(t, slackMention, false); code != http.StatusUnauthorized {
		t.Fatalf("a Slack event whose signature does not check answered %d; want 401", code)
	}

	body := rig.scrape()
	for cell, want := range map[string]string{
		`envoy_webhook_refused_total{route="github",reason="missing_headers"}`:   "2",
		`envoy_webhook_refused_total{route="github",reason="invalid_signature"}`: "1",
		`envoy_webhook_refused_total{route="github",reason="other"}`:             "0",
		`envoy_webhook_refused_total{route="slack",reason="missing_headers"}`:    "0",
		`envoy_webhook_refused_total{route="slack",reason="invalid_signature"}`:  "1",
		`envoy_webhook_refused_total{route="slack",reason="other"}`:              "0",
	} {
		if got, ok := sample(body, cell); !ok || got != want {
			t.Errorf("%s reads %q (written: %v); want %s", cell, got, ok, want)
		}
	}
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, "envoy_webhook_deliveries_total{") || strings.HasPrefix(line, "envoy_webhook_body_bytes") {
			t.Errorf("a refused delivery is counted as a delivery: %s", strings.TrimSpace(line))
		}
	}
	for _, unsigned := range []string{"forged_event", testHook, "issues"} {
		if strings.Contains(body, `"`+unsigned+`"`) {
			t.Errorf("a refused delivery's unsigned header %q is a label value:\n%s", unsigned, body)
		}
	}
}

// deliveriesOf is the sum of envoy_webhook_deliveries_total over every result of the GitHub
// deliveries of event with action, as body writes them.
func deliveriesOf(body, event, action string) int {
	prefix := fmt.Sprintf("envoy_webhook_deliveries_total{route=\"github\",event=%q,hook=%q,action=%q,result=", event, testHook, action)
	total := 0
	for line := range strings.Lines(body) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			_, value, _ := strings.Cut(strings.TrimSpace(rest), " ")
			total += atoi(value)
		}
	}
	return total
}

// A delivery's action counts as other when the action list does not hold it for its event, an
// event outside the list included, and as none when the delivery carries no action, as an event
// whose schema names none (push, status, ping) never does. An action the list holds counts as
// itself: workflow_job's queued, which the approved spec that subscribes the App to workflow_job
// brings, among them.
func TestAnActionOutsideTheListIsOtherAndAnEventWithNoActionIsNone(t *testing.T) {
	t.Parallel()
	rig := newSeriesRig()
	for i, delivery := range []struct {
		event, body, action string
	}{
		{"issues", strings.Replace(issuesOpened, `"opened"`, `"made_up"`, 1), "other"},
		{"issues", strings.Replace(issuesOpened, `"action": "opened", `, "", 1), "none"},
		{"issue_comment", strings.Replace(issueCommentCreated, `"created"`, `"opened"`, 1), "other"},
		{"deployment", `{"action": "created", "repository": {"name": "legion", "owner": {"login": "sjawhar"}}}`, "other"},
		{"push", pushToMain, "none"},
		{"status", `{"state": "success", "sha": "deadbeef", "repository": {"name": "legion", "owner": {"login": "sjawhar"}}}`, "none"},
		{"ping", pingBody, "none"},
		{"workflow_job", `{"action": "queued", "workflow_job": {"id": 1, "status": "queued"}, "repository": {"name": "legion", "owner": {"login": "sjawhar"}}}`, "queued"},
	} {
		before := deliveriesOf(rig.scrape(), delivery.event, delivery.action)
		if code := rig.postGitHub(t, delivery.event, fmt.Sprintf("d-%d", i), delivery.body, true); code >= 500 {
			t.Fatalf("a %s delivery answered %d", delivery.event, code)
		}
		if after := deliveriesOf(rig.scrape(), delivery.event, delivery.action); after != before+1 {
			t.Errorf("a %s delivery of %s counts %d under the action %q, from %d; want one more:\n%s", delivery.event, delivery.body, after, delivery.action, before, rig.scrape())
		}
	}
}

// A first delivery of an event serves that event's whole block of envoy_webhook_deliveries_total,
// every action the schema names for it, none and other, each with every result, at 0 but the cell
// it counted, and no action the list holds for another event only.
func TestAFirstDeliveryOfAnEventServesItsWholeBlockAtZeroButTheCountedCell(t *testing.T) {
	t.Parallel()
	rig := newSeriesRig()
	if code := rig.postGitHub(t, "issues", "d-1", issuesOpened, true); code != http.StatusOK {
		t.Fatalf("the issues delivery answered %d; want 200", code)
	}
	// The actions octokit/webhooks' schema names for issues at the commit the action list follows
	// (internal/webhookseries/testdata/octokit-webhooks-aa80c24a-actions.json).
	actions := []string{"assigned", "closed", "deleted", "demilestoned", "edited", "labeled", "locked", "milestoned",
		"opened", "pinned", "reopened", "transferred", "unassigned", "unlabeled", "unlocked", "unpinned", "none", "other"}
	var want []string
	for _, action := range actions {
		for _, result := range []string{"published", "ci_recorded", "ignored", "refused", "failed", "other"} {
			count := "0"
			if action == "opened" && result == "published" {
				count = "1"
			}
			want = append(want, deliveryCell("github", "issues", testHook, action, result)+" "+count)
		}
	}
	var got []string
	for line := range strings.Lines(rig.scrape()) {
		if strings.HasPrefix(line, "envoy_webhook_deliveries_total{") {
			got = append(got, strings.TrimSuffix(line, "\n"))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("after the first issues delivery the deliveries read\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
