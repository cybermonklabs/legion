package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

const row831ExactWindowRepo = "acme/widgets"
const row831ExactWindowNumber = 7

func row831SignedExactWindowEvent(t *testing.T, repositoryID, pullID int64, head string, providerAt time.Time, ownRepository *bool) contracts.Envelope {
	t.Helper()
	repository := map[string]any{"id": repositoryID, "full_name": row831ExactWindowRepo, "name": "widgets", "owner": map[string]any{"login": "acme"}}
	source := map[string]any{"ref": "branch-7", "sha": head}
	if ownRepository != nil {
		source["repo"] = nil
		if *ownRepository {
			source["repo"] = repository
		}
	}
	body := map[string]any{
		"action": "opened", "number": row831ExactWindowNumber, "repository": repository,
		"sender": map[string]any{"login": "octocat"},
		"pull_request": map[string]any{
			"id": pullID, "number": row831ExactWindowNumber, "state": "open", "updated_at": providerAt,
			"title": "The work", "user": map[string]any{"login": "octocat"},
			"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", row831ExactWindowRepo, row831ExactWindowNumber),
			"head":     source,
			"base":     map[string]any{"ref": "main", "repo": repository},
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	item := row831SignedPullEnvelope(t, raw, true)
	if item.Topic != contracts.GithubSubject("acme", "widgets", "pr.7") || item.GithubBody == "" || item.GithubEvent != "pull_request" {
		t.Fatalf("fixture premise: signed ingress emitted the ordinary projected pull request: topic=%q event=%q body=%t",
			item.Topic, item.GithubEvent, item.GithubBody != "")
	}
	return item
}

func row831DecodeExactWindowPayload(t *testing.T, item contracts.Envelope) (map[string]string, map[string]json.RawMessage) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(item.Payload), &fields); err != nil {
		t.Fatal(err)
	}
	return flatPayload(fields), fields
}

func TestSignedWindowKeepsAdjacentProviderIDsExact(t *testing.T) {
	const repositoryID, pullID int64 = 1 << 53, 1<<53 + 4
	providerAt := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	head := strings.Repeat("d", 40)
	for _, offset := range []int64{0, 1} {
		want := pullIdentity{repositoryID: repositoryID + offset, pullID: pullID + offset}
		item := row831SignedExactWindowEvent(t, want.repositoryID, want.pullID, head, providerAt, new(true))
		payload, fields := row831DecodeExactWindowPayload(t, item)
		if got := envelopePullIdentity(payload); got != want {
			t.Errorf("signed webhook normalized immutable IDs %+v to %+v", want, got)
		}
		source, err := windowSourceOf([]string{row831ExactWindowRepo}, &item, payload, fields)
		if err != nil || source.repo != row831ExactWindowRepo || source.p["head_sha"] != head {
			t.Fatalf("fixture premise: production window parser selected the signed head: source=%+v err=%v", source, err)
		}
		if got := envelopePullIdentity(source.p); got != want {
			t.Errorf("projected window carried IDs %+v for signed IDs %+v", got, want)
		}
	}
}

func TestSignedProjectedPositiveStoresExactWindowRepositoryProof(t *testing.T) {
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	const repo, number = row831ExactWindowRepo, row831ExactWindowNumber
	repoID, pullID := testRepositoryID(repo), testPullRequestID(repo, number)
	providerAt := time.Now().UTC().Truncate(time.Second).Add(-time.Minute + 123456*time.Microsecond)
	head := strings.Repeat("d", 40)
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head, HeadRef: "branch-7", BaseRef: "main", State: "open",
		PullRepositoryID: repoID, PullRequestID: pullID, EventAt: &providerAt, CheckedAt: &providerAt,
		AttributionComplete: true, AttributionSource: string(sourceNone),
	}); err != nil {
		t.Fatal(err)
	}
	if before, err := workflowstore.ReadTaskPullHead(ctx, r.pool, repo, number); err != nil || before.Head != head || before.InRepository != nil {
		t.Fatalf("fixture premise: checked head has no repository proof: head=%+v err=%v", before, err)
	}
	item := row831SignedExactWindowEvent(t, repoID, pullID, head, providerAt, new(true))
	payload, fields := row831DecodeExactWindowPayload(t, item)
	intake := newIntake(tuningFor(t), nil, r.pool, deliveryTestLeases(t, r.pool), fake.app.newTestClient(), events.NewBroker(), nil, NewAttributor())
	intake.windowRepos = []string{repo}
	if err := intake.applyWindow(withReceivedAt(ctx, envelopeReceivedAt(&item)), &item, payload, fields); err != nil {
		t.Fatal(err)
	}
	var exact bool
	if err := r.pool.QueryRow(ctx, `select cross_repository is false and verified_cross_repository is false
		and head_sha = $3 and verified_repository_head_sha = $3
		and event_at = $4 and verified_repository_event_at = $4
		and verified_pull_repository_id = $5 and verified_pull_request_id = $6
		from pull_request_window_facts where repo = $1 and number = $2`, repo, number, head, providerAt, repoID, pullID).Scan(&exact); err != nil || !exact {
		t.Fatalf("projected positive did not store the exact fractional provider time, IDs and queue class: exact=%t err=%v", exact, err)
	}
	if after, err := workflowstore.ReadTaskPullHead(ctx, r.pool, repo, number); err != nil || after.InRepository == nil || !*after.InRepository {
		t.Fatalf("the projected positive did not prove the checked head repository: head=%+v err=%v", after, err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_heads set verified_head_repository = repo,
		verified_repository_head_sha = head_sha, verified_repository_event_at = event_at,
		verified_repository_pull_repository_id = pull_repository_id, verified_repository_pull_request_id = pull_request_id
		where repo = $1 and number = $2`, repo, number); err != nil {
		t.Fatal(err)
	}

	const oldRepo = "acme/former-widgets"
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
		Repo: oldRepo, Number: number, HeadSHA: head, HeadRef: "branch-7", BaseRef: "main", State: "open",
		PullRepositoryID: repoID, PullRequestID: pullID, EventAt: &providerAt, CheckedAt: &providerAt,
		AttributionComplete: true, AttributionSource: string(sourceNone), VerifiedHeadRepository: oldRepo,
	}); err != nil {
		t.Fatal(err)
	}
	received := envelopeReceivedAt(&item)
	observe := func(at time.Time, ownRepository *bool) {
		t.Helper()
		received = received.Add(time.Second)
		event := row831SignedExactWindowEvent(t, repoID, pullID, head, at, ownRepository)
		payload, fields := row831DecodeExactWindowPayload(t, event)
		if err := intake.applyWindow(withReceivedAt(ctx, received), &event, payload, fields); err != nil {
			t.Fatal(err)
		}
	}
	requireNegative := func(repository, step string) {
		t.Helper()
		if after, err := workflowstore.ReadTaskPullHead(ctx, r.pool, repository, number); err != nil ||
			after.InRepository == nil || *after.InRepository {
			t.Errorf("%s: the exact pull must retain its negative repository proof: %+v, %v", step, after, err)
		}
	}
	observe(providerAt, new(false))
	requireNegative(repo, "signed window deletion")
	requireNegative(oldRepo, "signed deletion after a repository rename")
	observe(providerAt, new(true))
	requireNegative(repo, "positive copy of the same provider update delivered after deletion")
	observe(providerAt, new(false))
	observe(providerAt.Add(time.Second), nil)
	requireNegative(repo, "later provider update omitting the head repository")
}

func TestProjectedWindowRejectsMismatchedFlatSubject(t *testing.T) {
	const repo, number = row831ExactWindowRepo, row831ExactWindowNumber
	providerAt := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	head := strings.Repeat("d", 40)
	want := pullIdentity{repositoryID: testRepositoryID(repo), pullID: testPullRequestID(repo, number)}
	item := row831SignedExactWindowEvent(t, want.repositoryID, want.pullID, head, providerAt, new(false))
	flat, fields := row831DecodeExactWindowPayload(t, item)
	matched, err := windowSourceOf([]string{repo}, &item, flat, fields)
	if err != nil || matched.repo != repo || envelopePullIdentity(matched.p) != want || matched.p["head_repo_deleted"] != "true" {
		t.Fatalf("fixture premise: matching signed projection carried the IDs and the explicit deletion: source=%+v err=%v", matched, err)
	}
	for _, mismatch := range []struct{ field, value string }{
		{"kind", "review"},
		{"repo", "acme/other"},
		{"number", "8"},
		{"head_sha", strings.Repeat("e", 40)},
		{"head_repo", "other/widgets"},
		{"updated_at", providerAt.Add(time.Second).Format(time.RFC3339Nano)},
	} {
		mixed := item
		changed := maps.Clone(flat)
		changed[mismatch.field] = mismatch.value
		raw, err := json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		mixed.Payload = string(raw)
		payload, fields := row831DecodeExactWindowPayload(t, mixed)
		source, err := windowSourceOf([]string{repo}, &mixed, payload, fields)
		if err != nil || source.repo != repo || source.p["head_sha"] != head || source.p["updated_at"] != providerAt.Format(time.RFC3339) {
			t.Fatalf("mismatched %s changed the projected subject: source=%+v err=%v", mismatch.field, source, err)
		}
		if source.p["pull_repository_id"] != "" || source.p["pull_request_id"] != "" || source.p["head_repo_deleted"] != "" {
			t.Errorf("mismatched %s supplied immutable IDs or deletion: fields=%+v", mismatch.field, source.p)
		}
	}
}
