package delivery

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A change of an issue's links judges a row again from the inputs its writer stored
// (LinksChanged), and that judgement must be the one the writer itself makes of the same pull
// request. The writer ranks a `Dispatch:` trailer line above every key its own source only
// mentions (attribution.go), so the stored inputs must hold the trailer keys: without them the
// change judges by the mentions alone and credits the issue the text names first.
//
// Each case is a pull request of acme/app, the repository ACME-1, ACME-2 and ACME-3 resolve to.
// Its text mentions ACME-3 first and declares ACME-2 on a trailer line: in the body for #51, and
// in a commit message below its subject for #53, whose title, body and branch name nothing.
// Each reaches Dispatch through the intake's writer, as its `pull_request` envelope does, and a
// twin that no issue links (#52, #54) is written the same way, so the twin's row is what the
// writer makes of that text. ACME-1 links the pull request, and the link then goes: the row
// must end as its twin is, ACME-2's from the trailer, judged at this rule.
//
// Catches: a head row that stores the four inputs without the two trailer lists, so a link change
// credits ACME-3, which the writer never would.
func TestALinkChangeJudgesARowByItsTrailersAsItsWriterDid(t *testing.T) {
	const (
		declared  = "ACME-2"
		mentioned = "ACME-3"
	)
	for _, tc := range []struct {
		name          string
		linked, twin  int
		title, body   string
		commits       []string
		source        attributionSource
		linkedAtWrite bool
	}{
		{
			name: "a body trailer", linked: 51, twin: 52,
			title: mentioned + " follow-up", body: "Builds on " + mentioned + ".\n\nDispatch: " + declared,
			source: sourceTitleBody, linkedAtWrite: true,
		},
		{
			name: "a commit trailer", linked: 53, twin: 54,
			title: "Move the deploy job", body: "",
			commits: []string{
				"Merge main\n\nKeeps the " + mentioned + " rows.",
				"Do the work\n\nDispatch: " + declared,
			},
			source: sourceCommitMessage,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastPageRetries(t)
			pool, ctx := deliveryTestPool(t)
			url := func(number int) string {
				return "https://github.com/" + linkedIssueRepo + "/pull/" + strconv.Itoa(number)
			}
			links := []string{}
			if tc.linkedAtWrite {
				links = append(links, url(tc.linked))
			}
			seedLinkedIssue(t, ctx, pool, links...)
			seedTrailerIssues(t, ctx, pool, declared, mentioned)

			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/app/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
				messages := []any{}
				for _, message := range tc.commits {
					messages = append(messages, map[string]any{"commit": map[string]any{"message": message}})
				}
				mustEncode(t, w, messages)
			})
			intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, unrenamed())
			for _, number := range []int{tc.linked, tc.twin} {
				envelope := map[string]string{
					"kind": "pr", "action": "opened", "repo": linkedIssueRepo, "number": strconv.Itoa(number),
					"title": tc.title, "body": tc.body, "head_ref": "work/rows", "head_repo": linkedIssueRepo,
					"head_sha": strconv.Itoa(number) + "0000000000000000000000000000000000000000"[len(strconv.Itoa(number)):],
					"base_ref": "main", "merged": "false", "url": url(number), "updated_at": "2026-11-29T00:00:00Z",
				}
				if _, err := intake.recordPullRequestHead(ctx, envelope, number); err != nil {
					t.Fatalf("record the head of %s#%d: %v", linkedIssueRepo, number, err)
				}
			}
			twin := readHead(t, ctx, pool, linkedIssueRepo, tc.twin)
			if twin.IssueKey == nil || *twin.IssueKey != declared || twin.AttributionSource != string(tc.source) {
				t.Fatalf("the writer credits #%d to %s from %q, want %s from %q: the trailer outranks the mention",
					tc.twin, creditedTo(twin.IssueKey), twin.AttributionSource, declared, tc.source)
			}

			if !tc.linkedAtWrite {
				// The link comes after the write, so the writer read the commit messages: no source
				// named an issue before them.
				addTrailerLink(t, ctx, pool, url(tc.linked))
				if _, err := unrenamed().LinksChanged(ctx, pool, linkedIssue, []string{url(tc.linked)}, []string{url(tc.linked)}); err != nil {
					t.Fatalf("judge again the pull request ACME-1 linked: %v", err)
				}
			}
			if row := readHead(t, ctx, pool, linkedIssueRepo, tc.linked); row.IssueKey == nil || *row.IssueKey != linkedIssue {
				t.Fatalf("#%d while ACME-1 links it = %s from %q, want %s", tc.linked, creditedTo(row.IssueKey), row.AttributionSource, linkedIssue)
			}
			if _, err := pool.Exec(ctx, `delete from issue_external_links where issue_key = $1 and url = $2`, linkedIssue, url(tc.linked)); err != nil {
				t.Fatalf("remove the link to #%d: %v", tc.linked, err)
			}
			if _, err := unrenamed().LinksChanged(ctx, pool, linkedIssue, []string{url(tc.linked)}, nil); err != nil {
				t.Fatalf("judge again the pull request ACME-1 no longer links: %v", err)
			}
			row := readHead(t, ctx, pool, linkedIssueRepo, tc.linked)
			if row.IssueKey == nil || *row.IssueKey != declared || row.AttributionSource != string(tc.source) ||
				row.attributionRule != AttributionRuleVersion {
				t.Fatalf("#%d after its link went = %s from %q under rule %d, want %s from %q under rule %d, as the writer credits its twin #%d",
					tc.linked, creditedTo(row.IssueKey), row.AttributionSource, row.attributionRule,
					declared, tc.source, AttributionRuleVersion, tc.twin)
			}
		})
	}
}

// seedTrailerIssues writes each of keys as an issue of project ACME, which resolves to acme/app
// (seedLinkedIssue).
func seedTrailerIssues(t *testing.T, ctx context.Context, pool *store.Pool, keys ...string) {
	t.Helper()
	for _, key := range keys {
		number, err := strconv.Atoi(key[len("ACME-"):])
		if err != nil {
			t.Fatalf("read the number of %s: %v", key, err)
		}
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'ACME', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
		`, key, number); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
	}
}

// addTrailerLink writes url as an external link of ACME-1.
func addTrailerLink(t *testing.T, ctx context.Context, pool *store.Pool, url string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`,
		linkedIssue, url); err != nil {
		t.Fatalf("link %s: %v", url, err)
	}
}
