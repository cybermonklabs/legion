package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	headReadX     = "1111111111111111111111111111111111111111"
	headReadXB    = "2222222222222222222222222222222222222222"
	headReadFirst = "3333333333333333333333333333333333333333"
	headReadMerge = "4444444444444444444444444444444444444444"
)

func headReadPullJSON(number int, merged bool) map[string]any {
	answer := map[string]any{
		"number": number, "title": "feat: the work", "body": "", "html_url": fmt.Sprintf("https://github.com/acme/gadgets/pull/%d", number),
		"user": map[string]any{"login": "octocat"}, "state": "open", "merged": merged, "updated_at": "2026-12-01T00:00:00Z",
		"head": map[string]any{"ref": "topic", "sha": headReadX, "repo": map[string]any{"full_name": "acme/gadgets"}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/gadgets"}},
	}
	if merged {
		answer["state"], answer["merged_at"], answer["merge_commit_sha"] = "closed", "2026-12-01T00:00:00Z", headReadMerge
	}
	return answer
}

func headReadCommit(sha, message string) map[string]any {
	return map[string]any{"sha": sha, "commit": map[string]any{"message": message, "author": map[string]any{"date": "2026-12-01T00:00:00Z"}}}
}

func storedCommitKeysAt(t *testing.T, ctx context.Context, pool *store.Pool, number int, head string) []string {
	t.Helper()
	var keys []string
	err := pool.QueryRow(ctx, `select coalesce(commit_keys, '{}') from pull_request_heads
		where repo = 'acme/gadgets' and number = $1 and commit_keys_head = $2`, number, head).Scan(&keys)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the commit keys stored for #%d at %s: %v", number, head, err)
	}
	return keys
}

// TestCommitKeysAreFiledOnlyUnderTheHeadTheyWereReadAt: #N stands at x, whose one commit names
// GDGT-1 in its `Dispatch:` trailer, and no write has stored its commit keys. Each writer of the
// keys, the intake, the reconcile's refresh and the results read-through, learns head x and then
// reads the commit list. Where GitHub's list is of another head, xb after a force-push whose one
// commit names GDGT-3, or does not prove itself x's, the writer reads x's own commits through
// GitHub's compare of the base and x, so #N is credited to GDGT-1. A merged pull request's list
// is its final head's, so it is taken as read. Only a writer whose base is GitHub's answer of the
// same read, the refresh and the read-through, files the keys; an intake's base is its envelope's,
// which no list names, so it stores none (readCommitKeys).
func TestCommitKeysAreFiledOnlyUnderTheHeadTheyWereReadAt(t *testing.T) {
	t.Parallel()
	const (
		ownTrailer   = "feat: the work\n\nDispatch: GDGT-1"
		otherTrailer = "feat: other work\n\nDispatch: GDGT-3"
	)
	for _, row := range []struct {
		name     string
		writer   string
		listed   [][]map[string]any
		merged   bool
		compares int32
	}{
		{"the intake, its event read after a force-push", "intake",
			[][]map[string]any{{headReadCommit(headReadXB, otherTrailer)}}, false, 1},
		{"the refresh, a force-push between its two reads", "refresh",
			[][]map[string]any{{headReadCommit(headReadXB, otherTrailer)}}, false, 1},
		{"the read-through, a force-push between its two reads", "read-through",
			[][]map[string]any{{headReadCommit(headReadXB, otherTrailer)}}, false, 1},
		{"the intake, its list of x on one page", "intake",
			[][]map[string]any{{headReadCommit(headReadX, ownTrailer)}}, false, 0},
		{"the intake, a one-page list of no commits", "intake",
			[][]map[string]any{{}}, false, 1},
		{"the refresh, a one-page list of no commits", "refresh",
			[][]map[string]any{{}}, false, 1},
		{"the intake, a list of two pages that ends at x", "intake",
			[][]map[string]any{{headReadCommit(headReadFirst, "feat: start")}, {headReadCommit(headReadX, ownTrailer)}}, false, 1},
		{"the intake, a merged pull request's list of two pages", "intake",
			[][]map[string]any{{headReadCommit(headReadFirst, "feat: start")}, {headReadCommit(headReadX, ownTrailer)}}, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			own, other := seedGadgetsIssue(t, ctx, pool, 1), seedGadgetsIssue(t, ctx, pool, 3)
			const number = 61
			fake := newFakeGitHub(t)
			fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, headReadPullJSON(number, row.merged))
			})
			fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{headReadPullJSON(number, row.merged)})
			})
			fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, r *http.Request) {
				page := 0
				if r.URL.Query().Get("page") == "2" {
					page = 1
				}
				if page+1 < len(row.listed) {
					scheme := "http"
					if r.TLS != nil {
						scheme = "https"
					}
					w.Header().Set("Link", fmt.Sprintf(`<%s://%s%s?per_page=100&page=2>; rel="next"`, scheme, r.Host, r.URL.Path))
				}
				mustEncode(t, w, row.listed[page])
			})
			var compares atomic.Int32
			fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
				compares.Add(1)
				if got := r.PathValue("basehead"); got != "main..."+headReadX {
					t.Errorf("compared %s, want main...%s", got, headReadX)
				}
				mustEncode(t, w, map[string]any{"total_commits": 1, "commits": []any{headReadCommit(headReadX, ownTrailer)}})
			})
			client := fake.newTestClient()
			switch row.writer {
			case "intake":
				intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
				action := "edited"
				if row.merged {
					action = "closed"
				}
				payload := envelopePayload(t, map[string]any{
					"action": action, "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": headReadPullJSON(number, row.merged),
				})
				if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
					t.Fatalf("record #%d from its envelope: %v", number, err)
				}
			case "refresh":
				if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", number, time.Now()); err != nil {
					t.Fatalf("refresh #%d: %v", number, err)
				}
			case "read-through":
				if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/gadgets", headReadX, time.Now()); err != nil {
					t.Fatalf("read #%d through its head: %v", number, err)
				}
			}
			if got := readHead(t, ctx, pool, "acme/gadgets", number); creditedTo(got.IssueKey) != own {
				t.Errorf("#%d at x is credited to %q, want %s, which x's own commit names (%s names only xb's)", number, creditedTo(got.IssueKey), own, other)
			}
			keys := storedCommitKeysAt(t, ctx, pool, number, headReadX)
			if row.writer == "intake" && keys != nil {
				t.Errorf("the intake filed the commit keys %v for x, want none: its event's base is no read's", keys)
			}
			if row.writer != "intake" && !slices.Equal(keys, []string{own}) {
				t.Errorf("the commit keys stored for x are %v, want [%s], x's own", keys, own)
			}
			if got := compares.Load(); got != row.compares {
				t.Errorf("GitHub was asked %d times to compare main with x, want %d", got, row.compares)
			}
		})
	}
	t.Run("the refresh, an unchanged cached hundred-commit page with an empty probe", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		own := seedGadgetsIssue(t, ctx, pool, 1)
		const (
			number = 61
			etag   = `"unchanged-hundred-commits"`
		)
		listed := make([]map[string]any, 100)
		for index := range listed {
			listed[index] = headReadCommit(fmt.Sprintf("%040x", index+1), "feat: start")
		}
		listed[99] = headReadCommit(headReadX, ownTrailer)
		fake := newFakeGitHub(t)
		fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, headReadPullJSON(number, false))
		})
		var full, notModified, probes, compares atomic.Int32
		fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.Query().Get("per_page"); got != "100" {
				refuseRequest(t, w, "commits requested %q per page, want 100", got)
				return
			}
			switch page := r.URL.Query().Get("page"); page {
			case "1":
				w.Header().Set("ETag", etag)
				if validator := r.Header.Get("If-None-Match"); validator != "" {
					if validator != etag {
						refuseRequest(t, w, "commit page sent If-None-Match %q, want %q", validator, etag)
						return
					}
					notModified.Add(1)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				full.Add(1)
				mustEncode(t, w, listed)
			case "2":
				probes.Add(1)
				mustEncode(t, w, []map[string]any{})
			default:
				refuseRequest(t, w, "commits requested page %q, want 1 or 2", page)
			}
		})
		refusal := githubtest.ReadFixture(t, "compare-not-available.json")
		fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
			compares.Add(1)
			if got := r.PathValue("basehead"); got != "main..."+headReadX {
				t.Errorf("compared %s, want main...%s", got, headReadX)
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write(refusal)
		})
		client := fake.newTestClient()
		attributor := NewAttributor()
		messages, err := fetchCommitMessages(ctx, attributor.waits, client, "acme", "gadgets", number)
		if err != nil {
			t.Fatalf("prime #%d's conditional commit cache: %v", number, err)
		}
		if len(messages) != 100 || messages[99] != ownTrailer {
			t.Fatalf("the priming read returned %d commits, want 100 ending with x's own trailer", len(messages))
		}
		if full.Load() != 1 || notModified.Load() != 0 || probes.Load() != 0 {
			t.Fatalf("the priming read made %d full reads, %d conditional hits and %d empty probes, want 1, 0 and 0",
				full.Load(), notModified.Load(), probes.Load())
		}
		if err := attributor.RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", number, time.Now()); err != nil {
			t.Fatalf("refresh #%d from its cached commits: %v", number, err)
		}
		got := readHead(t, ctx, pool, "acme/gadgets", number)
		if creditedTo(got.IssueKey) != own || got.AttributionSource != string(sourceCommitMessage) {
			t.Errorf("#%d is credited to %q from %q, want %s from its commit messages", number, creditedTo(got.IssueKey), got.AttributionSource, own)
		}
		if got.HeadSHA != headReadX || got.State != "open" || got.CheckedAt == nil {
			t.Errorf("#%d has head %q, state %q and checked_at %v, want x, open and read", number, got.HeadSHA, got.State, got.CheckedAt)
		}
		var complete bool
		if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads
			where repo = 'acme/gadgets' and number = $1`, number).Scan(&complete); err != nil {
			t.Fatalf("read #%d's attribution completeness: %v", number, err)
		}
		if !complete {
			t.Errorf("#%d's cached commit messages left its attribution incomplete", number)
		}
		if keys := storedCommitKeysAt(t, ctx, pool, number, headReadX); !slices.Equal(keys, []string{own}) {
			t.Errorf("the commit keys stored for x are %v, want [%s], x's own", keys, own)
		}
		if full.Load() != 1 || notModified.Load() != 1 || probes.Load() != 1 {
			t.Errorf("the two commit reads made %d full reads, %d conditional hits and %d empty probes, want 1 each",
				full.Load(), notModified.Load(), probes.Load())
		}
		if got := compares.Load(); got != 0 {
			t.Errorf("GitHub was asked %d times to compare main with x, want none: only the first page supplied commits", got)
		}
	})
}

func TestALimitedReaderStoresWhatGitHubAnsweredOfACommit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	requests, now := storetest.Request(t, database).Pool, time.Now()
	limited := store.WithViewer(t.Context(), store.Viewer{Person: "limited@example.com", Sees: []string{"GDGT"}})
	for _, reader := range []struct {
		name, repo string
		rules      []store.OwnerRule
		stores     bool
	}{
		{"a route that declares the rule", "acme/unnamed", []store.OwnerRule{store.OwnerStoresPullRequestHeads}, true},
		{"control, a route that does not", "acme/undeclared", nil, false},
	} {
		ctx := store.WithOwnerRules(limited, reader.name, reader.rules)
		compared := recordBranchComparison(ctx, requests, reader.repo, "main", headReadX, true, now)
		answered := RecordCommitPullAnswered(ctx, requests, reader.repo, headReadX, now.Add(time.Hour), now, false)
		storeCommitHolds(ctx, requests, reader.repo, headReadX, headReadMerge, true, now)
		for _, err := range []error{compared, answered} {
			if reader.stores && err != nil || !reader.stores && !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Errorf("%s: %v", reader.name, err)
			}
		}
		var branches, reads, holds bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from branch_commits where repo = $1),
			exists (select from commit_pull_reads where repo = $1), exists (select from commit_holds where repo = $1)`,
			reader.repo).Scan(&branches, &reads, &holds); err != nil {
			t.Fatal(err)
		}
		if branches != reader.stores || reads != reader.stores || holds != reader.stores {
			t.Errorf("%s stored the branch answer: %t, the read: %t, the hold: %t, want %t for each", reader.name, branches, reads, holds, reader.stores)
		}
	}
}

func TestARequestStoresTheOwnersCommitReadInputsWithoutChangingItsAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		title          string
		sees           []string
		refused        bool
		viewerIssue    string
		viewerComplete bool
		storedIssue    string
		storedSource   attributionSource
		storedComplete bool
		commitKeys     bool
	}{
		{name: "the owner completes a title the viewer could not resolve", title: "HEAD-10: the work", refused: true,
			storedIssue: "HEAD-10", storedSource: sourceTitleBody, storedComplete: true},
		{name: "only the owner needs the commits", title: "GDGT-1 and HEAD-10: the work", sees: []string{"GDGT"},
			viewerIssue: "GDGT-1", viewerComplete: true,
			storedIssue: "HEAD-10", storedSource: sourceCommitMessage, storedComplete: true, commitKeys: true},
		{name: "the owner cannot complete the viewers title decision", title: "GDGT-1 and HEAD-10: the work", sees: []string{"GDGT"}, refused: true,
			viewerIssue: "GDGT-1", viewerComplete: true, storedSource: sourceNone},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			pool, ctx := database.Pool, t.Context()
			requests := storetest.Request(t, database).Pool
			requestCtx := store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Session: "head-inputs-reader", Sees: row.sees}),
				t.Name(), []store.OwnerRule{store.OwnerStoresPullRequestHeads})
			seedGadgetsIssue(t, ctx, pool, 1)
			seedHeadIssue(t, ctx, pool, 10)
			seedProjectRepository(t, ctx, pool, deliveryProject, "Delivery", gadgetsRepo)
			const number = 68
			pull := headReadPullJSON(number, false)
			pull["title"] = row.title
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{pull})
			})
			var commitReads atomic.Int32
			fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
				commitReads.Add(1)
				if row.refused {
					w.WriteHeader(http.StatusForbidden)
					mustEncode(t, w, map[string]any{"message": "Resource not accessible by integration"})
					return
				}
				mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work\n\nDispatch: HEAD-10")})
			})
			client := fake.newTestClient()
			pulls, err := NewAttributor().ReadCommitPulls(requestCtx, requests, client, &CommitMessageReads{}, gadgetsRepo, headReadX, time.Now())
			if err != nil || !pulls.AtHead || len(pulls.Heads) != 1 {
				t.Fatalf("read the heads as the viewer: %+v, %v; want one head and no error", pulls, err)
			}
			requireViewerAnswer := func() {
				t.Helper()
				head := pulls.Heads[0]
				if creditedTo(head.IssueKey) != row.viewerIssue || head.AttributionComplete != row.viewerComplete {
					t.Fatalf("the viewer's head = %+v; want issue %q, complete %v", head, row.viewerIssue, row.viewerComplete)
				}
			}
			requireViewerAnswer()
			if written, err := StoreCommitPulls(requestCtx, requests, events.NewBroker(), pulls); err != nil || written != 1 {
				t.Fatalf("store the owner's head: %d rows, %v; want one and no error", written, err)
			}
			requireViewerAnswer()
			head := readHead(t, ctx, pool, gadgetsRepo, number)
			var digest *string
			if err := pool.QueryRow(ctx, `select attribution_complete, read_inputs_digest from pull_request_heads where repo = $1 and number = $2`,
				gadgetsRepo, number).Scan(&head.AttributionComplete, &digest); err != nil {
				t.Fatalf("read the stored completeness and inputs: %v", err)
			}
			if creditedTo(head.IssueKey) != row.storedIssue || head.AttributionSource != string(row.storedSource) ||
				head.AttributionComplete != row.storedComplete || (head.CheckedAt != nil) != row.storedComplete {
				t.Fatalf("the stored head = %+v; want issue %q by %s, complete and read %v",
					head, row.storedIssue, row.storedSource, row.storedComplete)
			}
			if row.storedComplete && (digest == nil || *digest == "") || !row.storedComplete && digest != nil {
				t.Fatalf("the stored read inputs = %v; want a digest only for a complete owner read (%v)", digest, row.storedComplete)
			}
			keys := storedCommitKeysAt(t, ctx, pool, number, headReadX)
			if row.commitKeys && !slices.Equal(keys, []string{"HEAD-10"}) || !row.commitKeys && keys != nil {
				t.Fatalf("the stored commit keys = %v; want HEAD-10 only when the owner read the commits (%v)", keys, row.commitKeys)
			}
			if reads := commitReads.Load(); reads != 1 {
				t.Fatalf("the viewer and owner read the commit list %d times; want once", reads)
			}
			if row.storedComplete {
				stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
				if err != nil || len(stale) != 0 {
					t.Fatalf("the reconcile offers %+v, %v; want no head after a complete owner read", stale, err)
				}
			}
			if row.commitKeys {
				edited := headReadPullJSON(number, false)
				edited["updated_at"] = "2026-12-01T01:00:00Z"
				intake := newIntake(tuningFor(t), nil, pool, nil, client, events.NewBroker(), nil, NewAttributor())
				payload := envelopePayload(t, map[string]any{
					"action": "edited", "repository": map[string]any{"full_name": gadgetsRepo}, "pull_request": edited,
				})
				if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
					t.Fatalf("record the next event from its stored commit keys: %v", err)
				}
				got := readHead(t, ctx, pool, gadgetsRepo, number)
				if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = $1 and number = $2`,
					gadgetsRepo, number).Scan(&got.AttributionComplete); err != nil {
					t.Fatalf("read the next event's completeness: %v", err)
				}
				if creditedTo(got.IssueKey) != "HEAD-10" || got.AttributionSource != string(sourceCommitMessage) || !got.AttributionComplete {
					t.Fatalf("the next event's head = %+v; want HEAD-10 by its commit, complete", got)
				}
				if reads := commitReads.Load(); reads != 1 {
					t.Fatalf("the next event read the commit list again (%d reads); want the stored owner keys reused", reads)
				}
			}
		})
	}
}

// TestAnIntakeCommitReadThatOutlastsItsShareLeavesTheRowUnreadNotLost: GitHub holds #N's commit
// list until the request ends. The intake's read of it ends headWriteReserve before the
// message's own deadline, so the head is still written, incomplete and unread for the reconcile,
// and the envelope is not handed back.
func TestAnIntakeCommitReadThatOutlastsItsShareLeavesTheRowUnreadNotLost(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedGadgetsIssue(t, ctx, pool, 1)
	const number = 62
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	payload := envelopePayload(t, map[string]any{
		"action": "edited", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": headReadPullJSON(number, false),
	})
	bounded, cancel := context.WithTimeout(ctx, headWriteReserve+time.Second)
	defer cancel()
	started := time.Now()
	if _, err := intake.handlePullRequestEnvelope(bounded, nil, payload); err != nil {
		t.Fatalf("handle #%d's envelope after %v = %v, want nil: the write keeps its share of the deadline", number, time.Since(started), err)
	}
	var read, complete bool
	if err := pool.QueryRow(ctx, `select checked_at is not null, attribution_complete from pull_request_heads
		where repo = 'acme/gadgets' and number = $1`, number).Scan(&read, &complete); err != nil {
		t.Fatalf("read #%d's head row: %v", number, err)
	}
	if read || complete {
		t.Errorf("#%d's head row read %v, complete %v; want unread and incomplete: its commit list was not read", number, read, complete)
	}
}

// TestAnIntakeCommitReadStoresNothingItsBaseCannotName: GitHub retargets #N from main to release
// while an event of its old base is in flight, so the list the intake reads is of the new base
// while the event names the old one (commitHead.baseEvent). The read decides that event's own
// issue, as every read before this release did, and the write stores neither the commit keys nor
// a digest of its other inputs: the next event, whose title and body are the same, finds nothing
// to keep and reads the commit list itself.
func TestAnIntakeCommitReadStoresNothingItsBaseCannotName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const number = 67
	var commitReads atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work\n\nDispatch: "+own)})
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	record := func(base, at string) {
		t.Helper()
		pull := headReadPullJSON(number, false)
		pull["base"].(map[string]any)["ref"] = base
		pull["updated_at"] = at
		payload := envelopePayload(t, map[string]any{
			"action": "edited", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": pull,
		})
		if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
			t.Fatalf("record #%d's event on %s: %v", number, base, err)
		}
	}

	record("main", "2026-12-01T00:00:00Z")
	if got := readHead(t, ctx, pool, "acme/gadgets", number); creditedTo(got.IssueKey) != own {
		t.Fatalf("#%d after its first event is credited to %q, want %s, which the list it read names", number, creditedTo(got.IssueKey), own)
	}
	var keys []string
	var base, digest *string
	if err := pool.QueryRow(ctx, `select commit_keys, commit_keys_base, read_inputs_digest from pull_request_heads
		where repo = 'acme/gadgets' and number = $1`, number).Scan(&keys, &base, &digest); err != nil {
		t.Fatalf("read what #%d stores of its read: %v", number, err)
	}
	if keys != nil || base != nil {
		t.Errorf("the intake stored the keys %v under base %v, want none: its list names no base", keys, base)
	}
	if digest == nil || *digest != "" {
		t.Errorf("the intake stored the read inputs %v, want the mark that stands for none: a digest keeps the next event, and none reads as a row written before digests", digest)
	}
	record("main", "2026-12-01T01:00:00Z")
	if reads := commitReads.Load(); reads != 2 {
		t.Errorf("the second event, of the same base and the same inputs, read #%d's commits %d times in all, want 2: it may keep nothing of a read whose base is no read's", number, reads)
	}
}

// TestAStampAfterAnUnreadHeadMoveDoesNotKeepThePreviousHeadsRead: #N's row is read and complete at
// x, whose commit credits GDGT-1, and that read stored the inputs it decided from. A push moves the
// head to xb and GitHub refuses the commit list, so the write stores the move incomplete and
// unread. The reconcile stamps the row it could not complete (MarkPullRequestHeadChecked).
// The auto-merge that follows at xb carries the title, body and branch x's read decided from, so
// its own inputs are x's: it reads xb's commits and credits what they name, rather than keeping the
// issue a read of another head decided.
func TestAStampAfterAnUnreadHeadMoveDoesNotKeepThePreviousHeadsRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	first, moved := seedGadgetsIssue(t, ctx, pool, 1), seedGadgetsIssue(t, ctx, pool, 3)
	const number = 65
	var refused atomic.Bool
	var standsAt atomic.Value
	var commitReads atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		if refused.Load() {
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "Resource not accessible by integration"})
			return
		}
		head, _ := standsAt.Load().(string)
		message := "feat: the work\n\nDispatch: " + first
		if head == headReadXB {
			message = "feat: more of the work\n\nDispatch: " + moved
		}
		mustEncode(t, w, []any{headReadCommit(head, message)})
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	record := func(action, head string) {
		t.Helper()
		standsAt.Store(head)
		pull := headReadPullJSON(number, false)
		pull["head"].(map[string]any)["sha"] = head
		payload := envelopePayload(t, map[string]any{
			"action": action, "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": pull,
		})
		if _, err := intake.recordPullRequestHead(ctx, payload, number); err != nil {
			t.Fatalf("record #%d's %s at %s: %v", number, action, head[:4], err)
		}
	}
	stored := func() (issue string, read, complete bool) {
		t.Helper()
		var key *string
		var checked *time.Time
		if err := pool.QueryRow(ctx, `select issue_key, checked_at, attribution_complete from pull_request_heads
			where repo = 'acme/gadgets' and number = $1`, number).Scan(&key, &checked, &complete); err != nil {
			t.Fatalf("read #%d's head row: %v", number, err)
		}
		return creditedTo(key), checked != nil, complete
	}

	record("opened", headReadX)
	if issue, read, complete := stored(); issue != first || !read || !complete {
		t.Fatalf("#%d at x is credited to %q, read %v, complete %v; want %s, read and complete", number, issue, read, complete, first)
	}
	refused.Store(true)
	record("synchronize", headReadXB)
	if issue, read, complete := stored(); read || complete || issue != first {
		t.Fatalf("#%d after the move GitHub refused is credited to %q, read %v, complete %v; want %s kept, unread and incomplete",
			number, issue, read, complete, first)
	}
	if err := MarkPullRequestHeadChecked(ctx, pool, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("stamp #%d, which the reconcile read and could not complete: %v", number, err)
	}

	refused.Store(false)
	before := commitReads.Load()
	record("auto_merge_enabled", headReadXB)
	if reads := commitReads.Load() - before; reads != 1 {
		t.Errorf("the event at xb read #%d's commit list %d times, want once: the row's read is of another head", number, reads)
	}
	if issue, read, complete := stored(); issue != moved || !read || !complete {
		t.Errorf("#%d after the event at xb is credited to %q, read %v, complete %v; want %s, which xb's commit names, read and complete",
			number, issue, read, complete, moved)
	}
}

// TestTheReconcileFillsTheReadInputsOfARowWrittenBeforeThem: #N's row was written complete and
// read under the current rule by a build that stored no read inputs, as every row before them is.
// The reconcile offers it once, its refresh stores the inputs and the commit keys, and it is not
// offered again. #M's repository answers 404, so its refresh only stamps it, and it is offered once.
func TestTheReconcileFillsTheReadInputsOfARowWrittenBeforeThem(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const filled, unreadable = 63, 64
	for _, number := range []int{filled, unreadable} {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				event_at, checked_at, facts_at, attribution_rule, attribution_complete)
			values ('acme/gadgets', $1, $2, 'topic', 'main', 'open', $3, 'commit_message',
				'2026-12-01T00:00:00Z', now(), now(), $4, true)`, number, headReadX, own, AttributionRuleVersion); err != nil {
			t.Fatalf("store #%d as a row a build before the read inputs wrote: %v", number, err)
		}
	}
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", filled), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, headReadPullJSON(filled, false))
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", filled), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work\n\nDispatch: GDGT-1")})
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", unreadable), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	offered := func() []int {
		t.Helper()
		heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil {
			t.Fatalf("list the rows the reconcile reads: %v", err)
		}
		var numbers []int
		for _, head := range heads {
			numbers = append(numbers, head.Number)
		}
		slices.Sort(numbers)
		return numbers
	}
	if got := offered(); !slices.Equal(got, []int{filled, unreadable}) {
		t.Fatalf("the reconcile offers %v, want [%d %d]: rows read under the current rule that hold no read inputs", got, filled, unreadable)
	}
	if err := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("the reconcile's pass of the head rows: %v", err)
	}
	if got := offered(); len(got) != 0 {
		t.Errorf("after one pass the reconcile offers %v, want none", got)
	}
	var digest string
	if err := pool.QueryRow(ctx, `select coalesce(read_inputs_digest, '') from pull_request_heads
		where repo = 'acme/gadgets' and number = $1`, filled).Scan(&digest); err != nil {
		t.Fatalf("read #%d's read inputs: %v", filled, err)
	}
	if digest == "" {
		t.Errorf("#%d's refresh stored no read inputs", filled)
	}
	if got := storedCommitKeysAt(t, ctx, pool, filled, headReadX); !slices.Equal(got, []string{own}) {
		t.Errorf("#%d's refresh stored commit keys %v for x, want [%s]", filled, got, own)
	}
}

// TestBodyInputsOfAnotherParserVersionReadAsNone: a cut envelope whose body inputs a listener of
// this build's parser read (version 1) is attributed from them; one whose inputs name another
// version is written as an envelope that carries none, unread for the reconcile, since Dispatch
// cannot tell what that parser read.
func TestBodyInputsOfAnotherParserVersionReadAsNone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, NewAttributor())
	for _, row := range []struct {
		name    string
		number  int
		version int
		read    bool
	}{
		{"inputs of this build's parser", 66, 1, true},
		{"inputs of another parser", 67, 2, false},
	} {
		pull := headReadPullJSON(row.number, false)
		pull["body"] = strings.Repeat("The work, described at length. ", 100) + "\n\nDispatch: " + own
		payload := envelopePayload(t, map[string]any{"action": "edited", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": pull})
		if payload["body_truncated"] != "true" {
			t.Fatalf("%s: the listener kept #%d's whole body, want it cut", row.name, row.number)
		}
		payload["body_inputs"] = fmt.Sprintf(`{"version":%d,"keys":[%q],"cites":[],"trailers":["Dispatch: %s"]}`, row.version, own, own)
		if _, err := intake.recordPullRequestHead(ctx, payload, row.number); err != nil {
			t.Fatalf("%s: record #%d: %v", row.name, row.number, err)
		}
		got := readHead(t, ctx, pool, "acme/gadgets", row.number)
		if read := got.CheckedAt != nil; read != row.read {
			t.Errorf("%s: #%d's row read = %v, want %v", row.name, row.number, read, row.read)
		}
		if row.read && creditedTo(got.IssueKey) != own {
			t.Errorf("%s: #%d is credited to %q, want %s", row.name, row.number, creditedTo(got.IssueKey), own)
		}
	}
}
