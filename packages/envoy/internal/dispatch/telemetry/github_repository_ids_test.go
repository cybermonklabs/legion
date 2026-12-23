package telemetry_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// githubRepository is a repository as a GitHub delivery names it: its owner/name at the time of the
// delivery, and GitHub's numeric and node ids of it, which no rename changes. GitHub's deliveries
// always name both ids; a repository of id 0 here names neither, so the listener's payload of it
// is the payload the listener published before it carried the ids.
type githubRepository struct {
	owner, name string
	id          int64
	node        string
}

func (r githubRepository) body() map[string]any {
	repository := map[string]any{
		"name": r.name, "full_name": r.owner + "/" + r.name, "default_branch": "main",
		"owner": map[string]any{"login": r.owner},
	}
	if r.id != 0 {
		repository["id"] = float64(r.id)
		repository["node_id"] = r.node
	}
	return repository
}

// pullRequestDeliveries are the listener's envelopes of three deliveries of repository: its pull
// request #7 opened, a review of it submitted, and a finished Actions job of its default branch,
// each delivery GUID tag-<kind>.
func pullRequestDeliveries(t *testing.T, repository githubRepository, tag string) []contracts.Envelope {
	t.Helper()
	slug := repository.owner + "/" + repository.name
	pullRequest := map[string]any{
		"number": float64(7), "title": "Add the widget", "state": "open", "html_url": "https://github.com/" + slug + "/pull/7",
		"user": map[string]any{"login": "octocat"},
		"head": map[string]any{"sha": "1111111111111111111111111111111111111111", "ref": "widget", "repo": map[string]any{"full_name": slug}},
		"base": map[string]any{"ref": "main"},
	}
	deliveries := []struct {
		event string
		body  map[string]any
	}{
		{"pull_request", map[string]any{"action": "opened", "number": float64(7), "pull_request": pullRequest}},
		{"pull_request_review", map[string]any{"action": "submitted", "pull_request": pullRequest, "review": map[string]any{
			"id": float64(70), "state": "approved", "body": "", "submitted_at": "2026-12-22T09:00:00Z",
			"user": map[string]any{"login": "hubot"}, "commit_id": "1111111111111111111111111111111111111111",
		}}},
		{"check_run", map[string]any{"action": "completed", "check_run": map[string]any{
			"name": "build", "status": "completed", "conclusion": "success", "head_sha": "2222222222222222222222222222222222222222",
			"app": map[string]any{"slug": "github-actions"}, "pull_requests": []any{},
			"check_suite": map[string]any{"head_branch": "main"},
			"details_url": "https://github.com/" + slug + "/actions/runs/11/job/22",
		}}},
	}
	var envelopes []contracts.Envelope
	for _, delivery := range deliveries {
		delivery.body["repository"] = repository.body()
		delivery.body["sender"] = map[string]any{"login": "octocat"}
		published := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
			Event: delivery.event, Delivery: tag + "-" + delivery.event, EventID: tag + "-" + delivery.event, Body: delivery.body,
		}, "@legion")
		if len(published) != 1 {
			t.Fatalf("the listener published %d envelopes of %s's %s, want 1", len(published), slug, delivery.event)
		}
		envelopes = append(envelopes, published...)
	}
	return envelopes
}

// ciCopies are two of the listener's envelopes of CI deliveries of repository on GitHub's lane: a
// check run's copy, GitHub's body whole (contracts.GithubCICopy), and the marker that stands for a
// check suite's copy past the hub's max payload (contracts.GithubCICopyMarker), as the webhook
// route publishes them, with event ids tag-check_run and tag-check_suite.
func ciCopies(t *testing.T, repository githubRepository, tag string) []contracts.Envelope {
	t.Helper()
	checkRun := contracts.GithubEnvelopeInput{Event: "check_run", Delivery: tag + "-check_run", EventID: tag + "-check_run", Body: map[string]any{
		"action": "completed", "repository": repository.body(),
		"check_run": map[string]any{"id": float64(31), "name": "build", "status": "completed", "conclusion": "success", "head_sha": "3333333333333333333333333333333333333333"},
	}}
	raw, err := json.Marshal(checkRun.Body)
	if err != nil {
		t.Fatal(err)
	}
	runCopy, ok := contracts.GithubCICopy(checkRun, raw)
	checkSuite := contracts.GithubEnvelopeInput{Event: "check_suite", Delivery: tag + "-check_suite", EventID: tag + "-check_suite", Body: map[string]any{
		"action": "requested", "repository": repository.body(),
		"check_suite": map[string]any{"id": float64(41), "status": "queued", "head_sha": "3333333333333333333333333333333333333333"},
	}}
	suiteCopy, suiteOK := contracts.GithubCICopy(checkSuite, nil)
	if !ok || !suiteOK {
		t.Fatalf("GitHub's lane carries a copy of the check run: %t, of the check suite: %t; want both", ok, suiteOK)
	}
	return []contracts.Envelope{runCopy, contracts.GithubCICopyMarker(suiteCopy, checkSuite, 2<<20, "too large to publish whole")}
}

// busRows are envelopes as the rows of events.bus_in the reader inserts, in JSONEachRow.
func busRows(t *testing.T, envelopes []contracts.Envelope) string {
	t.Helper()
	var rows strings.Builder
	for _, envelope := range envelopes {
		body, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]string{"stream": "ENVOY_NOTIFICATIONS", "subject": envelope.Topic, "body": string(body)})
		if err != nil {
			t.Fatal(err)
		}
		rows.Write(row)
		rows.WriteByte('\n')
	}
	return rows.String()
}

// Two repositories that held one name in turn read as two (INFRA-979 row 76): acme/widgets, whose
// deliveries name it by that name until it is renamed acme/gadgets, and the new acme/widgets made
// under the old name. Each sends a pull request #7 opened, a review and a finished Actions job,
// inserted as the reader inserts them. Each row of events.github_deliveries holds its delivery's
// repository_id and repository_node_id; the rows of acme/widgets hold two repository ids, the
// renamed repository's rows hold one id under both names, and legion_reader reads the same through
// events.github_deliveries_public. The new acme/widgets also sends a check run's copy, GitHub's
// body whole, and a check suite's copy too large to store, which the lane stores as its marker:
// each row holds the repository's ids too. Control: the same deliveries as the listener published
// them before it carried the ids (its payload names neither), of two repositories that held
// acme/sprockets in turn, read as one repository: one repository_id, 0; and copies of a body
// without the ids hold repository id 0 and an empty node id.
func TestTwoRepositoriesOfOneNameReadAsTwo(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1},
	}); err != nil {
		t.Fatalf("mark PB public, so legion_reader's view keeps the rows of repositories of no project: %v", err)
	}
	old := githubRepository{owner: "acme", name: "widgets", id: 1296269, node: "MDEwOlJlcG9zaXRvcnkxMjk2MjY5"}
	renamed := old
	renamed.name = "gadgets"
	reused := githubRepository{owner: "acme", name: "widgets", id: 1146927990, node: "R_kgDORFy7dg"}
	var envelopes []contracts.Envelope
	envelopes = append(envelopes, pullRequestDeliveries(t, old, "old")...)
	envelopes = append(envelopes, pullRequestDeliveries(t, renamed, "renamed")...)
	envelopes = append(envelopes, pullRequestDeliveries(t, reused, "reused")...)
	envelopes = append(envelopes, pullRequestDeliveries(t, githubRepository{owner: "acme", name: "sprockets"}, "control-first")...)
	envelopes = append(envelopes, pullRequestDeliveries(t, githubRepository{owner: "acme", name: "sprockets"}, "control-second")...)
	envelopes = append(envelopes, ciCopies(t, reused, "reused-ci")...)
	envelopes = append(envelopes, ciCopies(t, githubRepository{owner: "acme", name: "sprockets"}, "control-ci")...)
	if err := store.Client(telemetrytest.Connect).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+busRows(t, envelopes)); err != nil {
		t.Fatalf("insert the deliveries as the reader: %v", err)
	}

	var want strings.Builder
	for _, each := range []struct {
		tag        string
		repository githubRepository
	}{{"control-first", githubRepository{owner: "acme", name: "sprockets"}}, {"control-second", githubRepository{owner: "acme", name: "sprockets"}},
		{"old", old}, {"renamed", renamed}, {"reused", reused}} {
		for _, event := range []string{"check_run", "pull_request", "pull_request_review"} {
			fmt.Fprintf(&want, "%s-%s\t%s/%s\t%d\t%s\n", each.tag, event, each.repository.owner, each.repository.name, each.repository.id, each.repository.node)
		}
	}
	stored := store.Query(t, telemetrytest.Admin,
		"SELECT delivery_id, repository, repository_id, repository_node_id FROM events.github_deliveries FINAL WHERE delivery_id != '' ORDER BY delivery_id")
	if got := strings.TrimSpace(stored); got != strings.TrimSpace(want.String()) {
		t.Fatalf("events.github_deliveries holds, by delivery (delivery, repository, repository_id, repository_node_id):\n%s\nwant:\n%s", got, want.String())
	}
	// A copy and a marker are no delivery of the listener's own key (delivery_id ''), so each is the
	// row of its event id.
	copies := store.Query(t, telemetrytest.Admin,
		"SELECT event_id, repository_id, repository_node_id FROM events.github_deliveries FINAL WHERE delivery_id = '' ORDER BY event_id")
	wantCopies := "control-ci-check_run\t0\t\ncontrol-ci-check_suite\t0\t\nreused-ci-check_run\t1146927990\tR_kgDORFy7dg\nreused-ci-check_suite\t1146927990\tR_kgDORFy7dg"
	if copies != wantCopies {
		t.Errorf("events.github_deliveries holds the CI copies (event, repository_id, repository_node_id):\n%s\nwant:\n%s", copies, wantCopies)
	}
	t.Logf("the CI copies' rows name the repositories %s", store.Query(t, telemetrytest.Admin,
		"SELECT arraySort(groupUniqArray(repository)) FROM events.github_deliveries WHERE delivery_id = ''"))

	for _, read := range []struct {
		login telemetry.Login
		table string
	}{{telemetrytest.Admin, "github_deliveries"}, {telemetrytest.Reader, "github_deliveries_public"}} {
		ids := store.Query(t, read.login, "SELECT arraySort(groupUniqArray(repository_id)) FROM events."+read.table+" WHERE repository = 'acme/widgets'")
		if ids != "[1296269,1146927990]" {
			t.Errorf("events.%s's rows of acme/widgets hold repository ids %s, want the two repositories', [1296269,1146927990]", read.table, ids)
		}
		names := store.Query(t, read.login, "SELECT arraySort(groupUniqArray(repository)) FROM events."+read.table+" WHERE repository_id = 1296269")
		if names != "['acme/gadgets','acme/widgets']" {
			t.Errorf("events.%s's rows of repository 1296269 name %s, want the one repository under both its names, ['acme/gadgets','acme/widgets']", read.table, names)
		}
		control := store.Query(t, read.login, "SELECT arraySort(groupUniqArray(repository_id)) FROM events."+read.table+" WHERE repository = 'acme/sprockets'")
		if control != "[0]" {
			t.Errorf("control: events.%s's rows of acme/sprockets, whose payloads name no repository id, hold repository ids %s, want one, [0]", read.table, control)
		} else {
			t.Logf("control: events.%s reads the deliveries of two repositories of acme/sprockets, published without the ids, as one repository: %s", read.table, control)
		}
	}
}
