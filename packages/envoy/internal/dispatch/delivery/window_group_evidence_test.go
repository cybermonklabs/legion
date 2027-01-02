package delivery

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const queueRefPrefix = "refs/heads/gh-readonly-queue/"

func mergeGroupFields(repo, action, head string) map[string]string {
	return map[string]string{
		"kind": "merge_group", "action": action, "repo": repo, "head_sha": head,
		"head_ref": queueRefPrefix + "main/pr-7-" + head, "base_sha": "base-" + head, "base_ref": "refs/heads/main",
	}
}

func mergeGroupEnvelope(t *testing.T, guid string, fields map[string]string) *contracts.Envelope {
	t.Helper()
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the merge group payload: %v", err)
	}
	owner, name, _ := strings.Cut(strings.ToLower(fields["repo"]), "/")
	return &contracts.Envelope{
		EventID: fmt.Sprintf("event-%s-%d", guid, time.Now().UnixNano()), Source: "github", SourceEventID: guid,
		DedupeKey: "github." + guid, Topic: contracts.GithubSubject(owner, name, "merge_group"), Payload: string(payload),
		PayloadSummary: "merge_group " + fields["action"], TraceID: "trace-" + guid, IssuedAt: time.Now().UnixMilli(),
	}
}

func TestTheIndexOfMergeGroupsHoldsThePullRequestThatTheBranchNames(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	var indexed string
	if err := r.pool.QueryRow(t.Context(), `select pg_get_expr(indexprs, indrelid) from pg_index
		where indexrelid = 'merge_window_merge_groups_pull_request'::regclass`).Scan(&indexed); err != nil {
		t.Fatal(err)
	}
	for _, group := range []struct{ head, ref, number string }{
		{"ref", queueRefPrefix + "main/pr-7-base", "7"},
		{"branch", strings.TrimPrefix(queueRefPrefix, "refs/heads/") + "main/pr-8-base", "8"},
		{"other", "refs/heads/feature/pr-9-base", ""},
	} {
		payload, err := json.Marshal(map[string]string{"kind": "merge_group", "action": "checks_requested", "repo": "acme/widgets",
			"head_sha": group.head, "head_ref": group.ref, "base_sha": "base"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, string(payload)); err != nil {
			t.Fatal(err)
		}
		var number string
		if err := r.pool.QueryRow(t.Context(), `select coalesce(`+indexed+`, '') from merge_window_merge_groups
			where repo = 'acme/widgets' and head_sha = $1`, group.head).Scan(&number); err != nil || number != group.number {
			t.Errorf("the group of %s is indexed under %q, %v; want %q", group.ref, number, err, group.number)
		}
	}
}

func TestWindowMergeGroupEventsPromoteOnlyQueueFallbackEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, action                 string
		queueFirst, alreadyDestroyed bool
	}{
		{name: "queue first then checks", action: "checks_requested", queueFirst: true},
		{name: "webhook first then queue", action: "checks_requested"},
		{name: "destroyed after queue fallback", action: "destroyed", queueFirst: true},
		{name: "checks after destroyed fallback", action: "checks_requested", queueFirst: true, alreadyDestroyed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			fake.mu.Lock()
			fake.queue = []any{map[string]any{
				"headCommit":  map[string]any{"oid": "group-7"},
				"pullRequest": map[string]any{"number": 7, "headRefOid": "head-7"},
			}}
			fake.mu.Unlock()
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			readQueue := func() {
				t.Helper()
				if _, err := r.readQueue(t.Context(), repo, &windowPassCost{}); err != nil {
					t.Fatal(err)
				}
			}
			type evidence struct {
				ref, base string
				destroyed *time.Time
			}
			read := func() evidence {
				t.Helper()
				var got evidence
				if err := r.pool.QueryRow(t.Context(), `select head_ref, base_sha, destroyed_at
					from merge_window_merge_groups where repo = 'acme/widgets' and head_sha = 'group-7'`).Scan(&got.ref, &got.base, &got.destroyed); err != nil {
					t.Fatal(err)
				}
				return got
			}
			event := func(action, ref, base string) bool {
				t.Helper()
				payload, err := json.Marshal(map[string]string{"kind": "merge_group", "action": action, "repo": "acme/widgets",
					"head_sha": "group-7", "head_ref": ref, "base_sha": base})
				if err != nil {
					t.Fatal(err)
				}
				changed, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, string(payload))
				if err != nil {
					t.Fatal(err)
				}
				return changed
			}
			var before evidence
			if row.queueFirst {
				readQueue()
				if row.alreadyDestroyed {
					if _, err := r.pool.Exec(t.Context(), `update merge_window_merge_groups set destroyed_at = now() - interval '1 hour'
						where repo = 'acme/widgets' and head_sha = 'group-7'`); err != nil {
						t.Fatal(err)
					}
				}
				before = read()
				if before.ref != "" || before.base != "base" {
					t.Fatalf("queue read did not create the expected fallback: %+v", before)
				}
			}
			if !event(row.action, "queue/group", "tested-base") {
				t.Error("new authoritative evidence must report a changed row")
			}
			got := read()
			if got.ref != "queue/group" || got.base != "tested-base" {
				t.Errorf("stored evidence = %+v, want GitHub's head reference and tested base", got)
			}
			if wantDestroyed := row.action == "destroyed" || row.alreadyDestroyed; (got.destroyed != nil) != wantDestroyed {
				t.Errorf("destroyed state = %v, want destroyed=%t", got.destroyed, wantDestroyed)
			}
			if before.destroyed != nil && (got.destroyed == nil || !got.destroyed.Equal(*before.destroyed)) {
				t.Errorf("promotion changed the original destroyed time: before=%v after=%v", before.destroyed, got.destroyed)
			}
			readQueue()
			afterQueue := read()
			if afterQueue.ref != "queue/group" || afterQueue.base != "tested-base" {
				t.Errorf("a later queue read overwrote GitHub evidence: %+v", afterQueue)
			}
			if event(row.action, "queue/group", "tested-base") {
				t.Error("a redelivered webhook must report no changed row")
			}
			if event("checks_requested", "queue/another", "another-base") {
				t.Error("another delivery must not replace authoritative metadata")
			}
			wasDestroyed := read().destroyed != nil
			if changed := event("destroyed", "queue/another", "another-base"); changed == wasDestroyed {
				t.Errorf("destroyed event changed=%t, already destroyed=%t", changed, wasDestroyed)
			}
			firstDestroyed := read()
			if firstDestroyed.ref != "queue/group" || firstDestroyed.base != "tested-base" || firstDestroyed.destroyed == nil {
				t.Fatalf("destroyed event changed metadata or lost destroyed state: %+v", firstDestroyed)
			}
			if event("destroyed", "queue/another", "another-base") {
				t.Error("repeated destroyed event must report no changed row")
			}
			if after := read(); after.destroyed == nil || !after.destroyed.Equal(*firstDestroyed.destroyed) {
				t.Errorf("repeated destroyed event moved its timestamp: before=%v after=%v", firstDestroyed.destroyed, after.destroyed)
			}
		})
	}
}
