package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestAnUpsertStoresWhetherItsAttributionIsComplete: the row stores the completeness of the write
// it holds (attribution_complete). A complete write stores true, the insert and the update alike;
// an incomplete one stores false, an insert included, and over a row a complete write credited it
// keeps that issue and its source; a complete write over an incomplete row stores true again. A
// write the event-time guard refuses leaves the row's completeness as it stands, in both
// directions, and so does a stamp of checked_at alone (MarkPullRequestHeadChecked).
func TestAnUpsertStoresWhetherItsAttributionIsComplete(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 80)
	other := seedHeadIssue(t, ctx, pool, 81)
	broker := events.NewBroker()
	first := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	second, third := first.Add(time.Minute), first.Add(2*time.Minute)

	complete := func(number int, credited *string, source attributionSource, at time.Time) PullRequestHead {
		head := attributedHeadRow(number, credited, source)
		head.EventAt = &at
		return head
	}
	// incomplete is the write an envelope whose commit messages could not be read makes: it
	// credits nobody, carries no read time and says it did not read every source.
	incomplete := func(number int, at time.Time) PullRequestHead {
		head := attributedHeadRow(number, nil, sourceNone)
		head.AttributionComplete, head.EventAt = false, &at
		return head
	}
	write := func(why string, head PullRequestHead) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
	}
	type row struct {
		complete, checked bool
		issue, source     string
	}
	read := func(number int) row {
		t.Helper()
		var got row
		var credited *string
		if err := pool.QueryRow(ctx, `
			select attribution_complete, checked_at is not null, issue_key, attribution_source
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&got.complete, &got.checked, &credited, &got.source); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		if credited != nil {
			got.issue = *credited
		}
		return got
	}
	expect := func(why string, number int, want row) {
		t.Helper()
		if got := read(number); got != want {
			t.Fatalf("after %s, #%d stores %+v, want %+v", why, number, got, want)
		}
	}

	// #180 is written by turns: complete, then incomplete, then complete again.
	write("the complete insert", complete(180, &issue, sourceTitleBody, first))
	expect("the complete insert", 180, row{complete: true, issue: issue, source: string(sourceTitleBody)})

	write("the incomplete write over the credited row", incomplete(180, second))
	expect("the incomplete write over the credited row", 180, row{complete: false, issue: issue, source: string(sourceTitleBody)})

	// A complete write older than the row: the event-time guard refuses it, so neither its issue
	// nor its completeness reaches the row.
	write("the refused complete write", complete(180, &other, sourceBranch, first))
	expect("the complete write the event-time guard refused", 180, row{complete: false, issue: issue, source: string(sourceTitleBody)})

	if err := MarkPullRequestHeadChecked(ctx, silentLog, pool, "acme/widgets", 180, time.Now(), nil); err != nil {
		t.Fatalf("stamp #180 checked: %v", err)
	}
	expect("the stamp of the incomplete row", 180, row{complete: false, checked: true, issue: issue, source: string(sourceTitleBody)})

	write("the complete write over the incomplete row", complete(180, &other, sourceBranch, third))
	expect("the complete write over the incomplete row", 180, row{complete: true, issue: other, source: string(sourceBranch)})

	// An incomplete write older than the row: refused, so the row stays complete.
	write("the refused incomplete write", incomplete(180, second))
	expect("the incomplete write the event-time guard refused", 180, row{complete: true, issue: other, source: string(sourceBranch)})

	if err := MarkPullRequestHeadChecked(ctx, silentLog, pool, "acme/widgets", 180, time.Now(), nil); err != nil {
		t.Fatalf("stamp #180 checked again: %v", err)
	}
	expect("the stamp of the complete row", 180, row{complete: true, checked: true, issue: other, source: string(sourceBranch)})

	// #181's first write is incomplete: the insert stores false, not the column's default.
	write("the incomplete insert", incomplete(181, first))
	expect("the incomplete insert", 181, row{complete: false, source: string(sourceNone)})
}

// TestAReadOnlyStampKeepsTheCompletenessOfTheRowItStamps: where GitHub answers 404 for a pull
// request, a read-only caller's read of it (ReadPullRequestHead) answers the stored row stamped
// read at its moment, as the writer's stamp (MarkPullRequestHeadChecked) leaves the row, and the
// stamp carries the row's completeness. A row a complete write stored stamps complete, so the
// read-only caller's results read does not read it as one an incomplete write left
// (HeadStoredAt), which the zero value of the field would say.
func TestAReadOnlyStampKeepsTheCompletenessOfTheRowItStamps(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 82)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/182", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	eventAt := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	head := attributedHeadRow(182, &issue, sourceTitleBody)
	head.EventAt = &eventAt
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("store #182 complete: %v", err)
	}

	now := eventAt.Add(time.Hour)
	pulls, err := NewAttributor().ReadPullRequestHead(ctx, pool, fake.newTestClient(), nil, "acme/widgets", 182, now, HeadAnswers{})
	if !errors.Is(err, ErrPullRequestNotFound) {
		t.Fatalf("read #182, which GitHub answers 404 for: %v, want GitHub's refusal", err)
	}
	if len(pulls.Heads) != 1 {
		t.Fatalf("the read of #182 answered %d heads, want the stored row's stamp", len(pulls.Heads))
	}
	stamp := pulls.Heads[0]
	if stamp.Number != 182 || stamp.CheckedAt == nil || !stamp.CheckedAt.Equal(now) {
		t.Fatalf("the stamp of #182 = %+v, want #182 read at %v", stamp, now)
	}
	if !stamp.AttributionComplete {
		t.Fatalf("the stamp of #182 = %+v, want it complete: a complete write stored the row, and a stamp keeps its completeness", stamp)
	}
}

// TestAGitHubReadOfADeletedForksPullRequestIsComplete: GitHub's own read of a pull request whose
// fork was deleted names no head repository, so its title, body and branch are every source its
// attribution will ever have (attributePayload). The read-through of the commit's pull requests
// (ReadThroughCommitPulls) and the refresh of the pull request (RefreshPullRequestHead) each store
// its row complete and read, credited to nobody whatever its title names, and page no commit
// messages. An envelope naming no head repository stays incomplete
// (TestAMergeEnvelopeNamingNoHeadRepositoryKeepsTheStoredAttribution).
func TestAGitHubReadOfADeletedForksPullRequestIsComplete(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 83)
	const sha = "8383838383838383838383838383838383838383"
	deletedFork := func(number int) map[string]any {
		return map[string]any{
			"number": number, "title": "HEAD-83 the work", "body": "",
			"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"state":    "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
			"head": map[string]any{"ref": "legion/HEAD-83", "sha": sha, "repo": nil},
			"base": map[string]any{"ref": "main"},
		}
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{deletedFork(183)})
	})
	fake.handle("GET /repos/acme/widgets/pulls/184", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, deletedFork(184))
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("#%s's commit messages were paged; a head outside the repository reads none", r.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now()); err != nil {
		t.Fatalf("read through the pull requests of %s: %v", sha, err)
	}
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/widgets", 184, time.Now()); err != nil {
		t.Fatalf("refresh #184: %v", err)
	}
	for _, number := range []int{183, 184} {
		var complete, checked bool
		var credited *string
		if err := pool.QueryRow(ctx, `
			select attribution_complete, checked_at is not null, issue_key
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&complete, &checked, &credited); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		if !complete || !checked || credited != nil {
			t.Errorf("#%d stores complete %v, read %v, issue %v; want complete, read and credited to nobody: "+
				"GitHub's read of a deleted fork's pull request holds every source its attribution will have", number, complete, checked, credited)
		}
	}
}

// TestACutEnvelopeOfAForksPullRequestIsComplete: a `pull_request` envelope carries at most 2048
// runes of the body and says so in body_truncated, and a cut body attributes nothing
// (recordPullRequestHead). A head outside the pull request's own repository attributes nobody
// whatever its title, body or branch say (headAttribution), so the cut hides no source from a
// fork's pull request: its envelope stores the row complete and read, credited to nobody, although
// its title and branch name an issue of this repository. The control is the same envelope from a
// branch of the repository itself, whose cut body may hide the trailer that names its issue: it
// stores the row incomplete and unread, for the reconcile's read of the whole body to decide.
func TestACutEnvelopeOfAForksPullRequestIsComplete(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 84)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("#%s's commit messages were paged; a cut envelope reads none", r.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	for _, row := range []struct {
		name     string
		number   int
		headRepo string
		// complete is whether the row stores its attribution complete, and so read.
		complete bool
	}{
		{"a fork's pull request", 185, "stranger/widgets", true},
		{"control: a pull request from a branch of the repository itself", 186, "acme/widgets", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Not parallel: the rows share the test's one database and its one issue.
			if _, err := intake.recordPullRequestHead(ctx, map[string]string{
				"kind": "pr", "action": "opened", "merged": "false", "repo": "acme/widgets",
				"number": strconv.Itoa(row.number), "title": issue + " the work",
				"body": "The work, described at length.", "body_truncated": "true",
				"head_ref": "legion/" + issue, "head_repo": row.headRepo,
				"head_sha": "8484848484848484848484848484848484848484", "base_ref": "main",
				"url":        fmt.Sprintf("https://github.com/acme/widgets/pull/%d", row.number),
				"updated_at": "2026-03-01T00:00:00Z",
			}, row.number); err != nil {
				t.Fatalf("record the cut envelope of #%d: %v", row.number, err)
			}
			var complete, checked bool
			var credited *string
			var source string
			if err := pool.QueryRow(ctx, `
				select attribution_complete, checked_at is not null, issue_key, attribution_source
				from pull_request_heads where repo = 'acme/widgets' and number = $1
			`, row.number).Scan(&complete, &checked, &credited, &source); err != nil {
				t.Fatalf("read #%d: %v", row.number, err)
			}
			if complete != row.complete || checked != row.complete || credited != nil || source != string(sourceNone) {
				t.Errorf("#%d, headed in %s, stores complete %v, read %v, issue %v, source %q; want complete and read %v, credited to nobody from %q",
					row.number, row.headRepo, complete, checked, creditedTo(credited), source, row.complete, sourceNone)
			}
		})
	}
}

// readIncompleteStamp is the stamp acme/widgets' pull request number stores of the read that left
// its attribution incomplete (attribution_incomplete_by, _cause and _at), zero for none.
func readIncompleteStamp(t *testing.T, ctx context.Context, pool *store.Pool, number int) EarlierRead {
	t.Helper()
	var by, cause *string
	var at *time.Time
	if err := pool.QueryRow(ctx, `
		select attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at
		from pull_request_heads where repo = 'acme/widgets' and number = $1
	`, number).Scan(&by, &cause, &at); err != nil {
		t.Fatalf("read the stamp of #%d: %v", number, err)
	}
	return earlierReadOf(by, cause, at)
}

// sameRead is whether two stamps name one read: its id, its cause and its moment, in whatever
// location each moment was read.
func sameRead(got, want EarlierRead) bool {
	return got.By == want.By && got.Cause == want.Cause && got.At.Equal(want.At)
}

// TestTheIncompleteReadStampFollowsTheStoredCompleteness: the row stores the stamp of the read
// that left its attribution incomplete (attribution_incomplete_by, _cause and _at) beside an
// incomplete attribution, and none beside a complete one. An incomplete write stores its own, on
// insert and over a complete row alike, and a later one replaces it with its own, one that names
// no read among them; a complete write clears it; a write the event-time guard refuses leaves it as
// it stands. A stamp of checked_at alone (MarkPullRequestHeadChecked) of an incomplete row keeps
// the row's stamp where GitHub's refusal names no cause, and writes the stamp of its own read where
// it does: the id ctx carries (ReadIDOf), its moment and the refusal; of a complete row it writes
// none.
func TestTheIncompleteReadStampFollowsTheStoredCompleteness(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 85)
	minute := func(n int) time.Time { return time.Date(2026, 3, 2, 0, n, 0, 0, time.UTC) }
	complete := func(number, at int) PullRequestHead {
		head := attributedHeadRow(number, &issue, sourceTitleBody)
		eventAt := minute(at)
		head.EventAt = &eventAt
		return head
	}
	incomplete := func(number, at int, read EarlierRead) PullRequestHead {
		head := attributedHeadRow(number, nil, sourceNone)
		eventAt := minute(at)
		head.AttributionComplete, head.EventAt, head.incomplete = false, &eventAt, read
		return head
	}
	write := func(why string, head PullRequestHead) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
	}
	stamp := func(why string, number, at int, by string, cause error) {
		t.Helper()
		if err := MarkPullRequestHeadChecked(WithReadID(ctx, by), silentLog, pool, "acme/widgets", number, minute(at), cause); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
	}
	expect := func(why string, number int, want EarlierRead) {
		t.Helper()
		if got := readIncompleteStamp(t, ctx, pool, number); !sameRead(got, want) {
			t.Fatalf("after %s, #%d stores the stamp %+v, want %+v", why, number, got, want)
		}
	}
	readA := EarlierRead{By: "read-a", At: minute(1), Cause: "status 502 for the comparison"}
	readB := EarlierRead{By: "read-b", At: minute(2), Cause: "status 500 for the commit list"}
	refused := errors.New("status 404 for the pull request")
	readD := EarlierRead{By: "read-d", At: minute(7), Cause: "the history does not add up"}

	write("the complete insert", complete(187, 0))
	expect("the complete insert", 187, EarlierRead{})
	write("the incomplete write over the complete row", incomplete(187, 1, readA))
	expect("the incomplete write over the complete row", 187, readA)
	write("an older incomplete write", incomplete(187, 0, readB))
	expect("an incomplete write the event-time guard refused", 187, readA)
	write("an older complete write", complete(187, 0))
	expect("a complete write the event-time guard refused", 187, readA)
	stamp("the stamp of a read that names no cause", 187, 5, "read-c", nil)
	expect("a stamp of the incomplete row by a read that names no cause", 187, readA)
	stamp("the stamp of a refused read", 187, 6, "read-c", refused)
	expect("a stamp of the incomplete row by a read GitHub refused", 187, EarlierRead{By: "read-c", At: minute(6), Cause: refused.Error()})
	write("a newer incomplete write", incomplete(187, 7, readD))
	expect("a newer incomplete write", 187, readD)
	write("the complete write over the incomplete row", complete(187, 8))
	expect("the complete write over the incomplete row", 187, EarlierRead{})
	stamp("the stamp of the complete row", 187, 9, "read-e", refused)
	expect("a stamp of the complete row by a read GitHub refused", 187, EarlierRead{})

	write("the incomplete insert", incomplete(188, 0, readB))
	expect("the incomplete insert", 188, readB)
	anonymous := EarlierRead{At: minute(1), Cause: errNoHeadRepository.Error()}
	write("an incomplete write that names no read", incomplete(188, 1, anonymous))
	expect("an incomplete write that names no read", 188, anonymous)
}

// TestARefusedReadNamesItselfOnTheIncompleteRowItStamps: where GitHub answers 404 for a pull
// request, the writer's refresh (RefreshPullRequestHead) stamps its row read, and an incomplete row
// also with the read: the id ctx carries, its moment and GitHub's refusal, in place of the stamp of
// the read that left the row incomplete; a complete row it stamps with none. A read-only caller's
// read (ReadPullRequestHead) answers each row as the writer's stamp leaves it, its own read named
// on the incomplete one, and its request's reads of the stored rows lay it so (HeadStoredAt).
func TestARefusedReadNamesItselfOnTheIncompleteRowItStamps(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 86)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()
	eventAt := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	complete := attributedHeadRow(190, &issue, sourceTitleBody)
	complete.EventAt = &eventAt
	incomplete := attributedHeadRow(191, nil, sourceNone)
	incomplete.AttributionComplete, incomplete.EventAt = false, &eventAt
	incomplete.incomplete = EarlierRead{By: "the intake's delivery", At: eventAt, Cause: errEnvelopeBodyCut.Error()}
	for _, head := range []PullRequestHead{complete, incomplete} {
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store #%d: %v", head.Number, err)
		}
	}
	now := eventAt.Add(time.Hour)

	var answers HeadAnswers
	for _, number := range []int{190, 191} {
		pulls, err := NewAttributor().ReadPullRequestHead(WithReadID(ctx, "the read-only read"), pool, client, nil, "acme/widgets", number, now, HeadAnswers{})
		if !errors.Is(err, ErrPullRequestNotFound) || len(pulls.Heads) != 1 {
			t.Fatalf("the read-only read of #%d answered %+v and %v, want the stored row's stamp and GitHub's refusal", number, pulls.Heads, err)
		}
		answers.Add(pulls)
	}
	laid, err := HeadStoredAt(ctx, pool, "acme/widgets", complete.HeadSHA, "", answers)
	if err != nil || len(laid) != 2 {
		t.Fatalf("the read-only read's stored heads at %s = %+v and %v, want #190 and #191", complete.HeadSHA, laid, err)
	}

	for _, number := range []int{190, 191} {
		if err := NewAttributor().RefreshPullRequestHead(WithReadID(ctx, "the writer's read"), pool, client, nil, nil, "acme/widgets", number, now); !errors.Is(err, ErrPullRequestNotFound) {
			t.Fatalf("the writer's refresh of #%d: %v, want GitHub's refusal", number, err)
		}
	}
	written := readIncompleteStamp(t, ctx, pool, 191)
	if written.By != "the writer's read" || !written.At.Equal(now) || !strings.Contains(written.Cause, "Not Found") {
		t.Errorf("the writer's stamp of the incomplete #191 names %+v, want the writer's read at %v and GitHub's refusal", written, now)
	}
	if got := readIncompleteStamp(t, ctx, pool, 190); got != (EarlierRead{}) {
		t.Errorf("the writer's stamp of the complete #190 names %+v, want none", got)
	}
	if laid[0].Number != 190 || laid[0].Incomplete != (EarlierRead{}) {
		t.Errorf("the read-only read lays #190 as %+v, want #190 naming no read", laid[0])
	}
	if want := (EarlierRead{By: "the read-only read", At: now, Cause: written.Cause}); laid[1].Number != 191 || !sameRead(laid[1].Incomplete, want) {
		t.Errorf("the read-only read lays #191 as %+v, want #191 naming %+v, as the writer's stamp names its own read", laid[1], want)
	}
}

// TestEachStampThatNamesAReadWritesItsLine: each write that stamps a pull request head with a read
// GitHub refused, or with the read that left its attribution incomplete, writes one line at Info
// through its caller's logger naming that read (read_id) and why (cause). A results read's refresh
// of a pull request GitHub answers 404 for writes it under the request's log_id, through the
// writer's stamp (MarkPullRequestHeadChecked), a merge window repository's stamp
// (stampRefusedWindowHead) and a read-only caller's stamp; a reconcile pass's refresh writes it
// through the reconcile's logger, and a merge window refresh's owed read through the window's, each
// under the id its pass or refresh mints; an intake writes it for an envelope whose body the
// listener cut and for one that names no head repository. A stamp that names no read writes none:
// of a complete row, by a read whose context names none, and an envelope's write the event-time
// guard refuses.
func TestEachStampThatNamesAReadWritesItsLine(t *testing.T) {
	t.Parallel()
	wantLine := func(t *testing.T, lines []map[string]any, named bool, number int, readID, cause, logID string) {
		t.Helper()
		var stamped []map[string]any
		for _, line := range lines {
			if line["msg"] == headStampMessage {
				stamped = append(stamped, line)
			}
		}
		if !named {
			if len(stamped) != 0 {
				t.Errorf("the read wrote %v, want no line %q: its stamp names no read", stamped, headStampMessage)
			}
			return
		}
		if len(stamped) != 1 {
			t.Errorf("the read wrote %d lines %q, want one; it wrote %v", len(stamped), headStampMessage, lines)
			return
		}
		line := stamped[0]
		text, _ := line["cause"].(string)
		if line["level"] != slog.LevelInfo.String() || line["repo"] != "acme/widgets" || line["number"] != float64(number) ||
			line["read_id"] != readID || !strings.Contains(text, cause) || (logID != "" && line["log_id"] != logID) {
			t.Errorf("the stamp's line is %v, want #%d at Info naming read_id %q and a cause holding %q, under log_id %q",
				line, number, readID, cause, logID)
		}
	}
	for _, row := range []struct {
		name             string
		window, readOnly bool
		// complete is whether the row is stored complete, and unnamed whether the read's context
		// names no read: either stamp names no read.
		complete, unnamed bool
	}{
		{name: "a results read's refresh"},
		{name: "a results read's refresh in a merge window's repository", window: true},
		{name: "a read-only caller's read", readOnly: true},
		{name: "a results read's refresh of a complete row", complete: true},
		{name: "a results read's refresh of a complete row in a merge window's repository", window: true, complete: true},
		{name: "a read-only caller's read of a complete row", readOnly: true, complete: true},
		{name: "a refresh whose context names no read", unnamed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 88)
			eventAt := time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC)
			head := attributedHeadRow(192, &issue, sourceTitleBody)
			head.EventAt = &eventAt
			if !row.complete {
				head = attributedHeadRow(192, nil, sourceNone)
				head.AttributionComplete, head.EventAt = false, &eventAt
				head.incomplete = EarlierRead{By: "the intake's delivery", At: eventAt, Cause: errEnvelopeBodyCut.Error()}
			}
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatalf("store #192: %v", err)
			}
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/pulls/192", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			})
			logged := &logtest.Buffer{}
			messages := &CommitMessageReads{Logger: slog.New(slog.NewJSONHandler(logged, nil)).With("log_id", "the request")}
			attributor := NewAttributor()
			if row.window {
				attributor = attributor.WithMergeWindow([]string{"acme/widgets"})
			}
			read, now := WithReadID(ctx, "the request"), eventAt.Add(time.Hour)
			if row.unnamed {
				read = ctx
			}
			var err error
			if row.readOnly {
				_, err = attributor.ReadPullRequestHead(read, pool, fake.newTestClient(), messages, "acme/widgets", 192, now, HeadAnswers{})
			} else {
				err = attributor.RefreshPullRequestHead(read, pool, fake.newTestClient(), nil, messages, "acme/widgets", 192, now)
			}
			named := !row.complete && !row.unnamed
			wantLine(t, logtest.JSONLines(t, logged.String()), named, 192, "the request", "Not Found", "the request")
			if !errors.Is(err, ErrPullRequestNotFound) {
				t.Errorf("the read of #192, which GitHub answers 404 for, answered %v, want GitHub's refusal", err)
			}
		})
	}
	for _, row := range []struct {
		name    string
		payload map[string]string
		cause   error
		// newer is whether the row holds an event newer than the envelope's, so the event-time guard
		// refuses its write.
		newer bool
	}{
		{"an intake's envelope whose body the listener cut", map[string]string{"body_truncated": "true", "head_repo": "acme/widgets"}, errEnvelopeBodyCut, false},
		{"an intake's envelope that names no head repository", map[string]string{}, errNoHeadRepository, false},
		{"an intake's cut envelope older than the row", map[string]string{"body_truncated": "true", "head_repo": "acme/widgets"}, errEnvelopeBodyCut, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 89)
			if row.newer {
				head := attributedHeadRow(193, &issue, sourceTitleBody)
				newer := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
				head.EventAt = &newer
				if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
					t.Fatalf("store #193 at a newer event: %v", err)
				}
			}
			lines := captureIntakeLogs(t)
			intake := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), nil, nil, NewAttributor())
			payload := map[string]string{
				"kind": "pr", "action": "edited", "merged": "false", "state": "open", "repo": "acme/widgets",
				"number": "193", "title": issue + " the work", "body": "The work, described at length.",
				"head_ref": "legion/" + issue, "head_sha": sha("9"), "base_ref": "main",
				"url": "https://github.com/acme/widgets/pull/193", "updated_at": "2026-03-03T00:00:00Z",
			}
			maps.Copy(payload, row.payload)
			if _, err := intake.recordPullRequestHead(withDeliveryID(ctx, "the delivery"), payload, 193); err != nil {
				t.Fatalf("record the envelope of #193: %v", err)
			}
			wantLine(t, lines(), !row.newer, 193, "the delivery", row.cause.Error(), "")
		})
	}
	// stored is an incomplete head row of pull request number, as an intake whose envelope's body
	// was cut left it, unread.
	stored := func(t *testing.T, ctx context.Context, pool *store.Pool, number int) PullRequestHead {
		t.Helper()
		head := attributedHeadRow(number, nil, sourceNone)
		head.AttributionComplete = false
		head.incomplete = EarlierRead{By: "the intake's delivery", At: time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC), Cause: errEnvelopeBodyCut.Error()}
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store #%d: %v", number, err)
		}
		return head
	}
	// mintedStamp is the id of the read the stamp of pool's row of pull request number names, which
	// must be one a pass or refresh minted.
	mintedStamp := func(t *testing.T, ctx context.Context, pool *store.Pool, number int) string {
		t.Helper()
		stamp := readIncompleteStamp(t, ctx, pool, number)
		if _, err := uuid.Parse(stamp.By); err != nil {
			t.Fatalf("the stamp of #%d names the read %q, want the id its pass or refresh mints: %v", number, stamp.By, err)
		}
		return stamp.By
	}
	t.Run("a reconcile pass's refresh", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		stored(t, ctx, pool, 194)
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/pulls/194", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		})
		logged := &logtest.Buffer{}
		reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
		reconcile.log = slog.New(slog.NewJSONHandler(logged, nil))
		reconcile.runOnce(ctx)
		wantLine(t, logtest.JSONLines(t, logged.String()), true, 194, mintedStamp(t, ctx, pool, 194), "Not Found", "")
	})
	t.Run("a merge window refresh's owed read", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		logged := &logtest.Buffer{}
		r.logger = slog.New(slog.NewJSONHandler(logged, nil))
		seedWindowRepository(t, ctx, r.pool)
		seedLinkIssues(t, ctx, r.pool, 1)
		// The fake holds no pull request #20, so GitHub answers 404 for it.
		head := stored(t, ctx, r.pool, 20)
		linkPull(t, ctx, r.pool, "LINK-1", head.URL)
		if err := r.Refresh(ctx); err != nil {
			t.Fatalf("the refresh that owes #20 its read: %v", err)
		}
		if got := windowRESTReads(fake)["acme/widgets#20"]; got != 1 {
			t.Fatalf("the refresh read #20 over REST %d times, want once", got)
		}
		id := mintedStamp(t, ctx, r.pool, 20)
		lines := logtest.JSONLines(t, logged.String())
		wantLine(t, lines, true, 20, id, "Not Found", "")
		refreshed := 0
		for _, line := range lines {
			// The refresh's own line is the one that counts the linked heads it read.
			if _, counts := line["heads_read"]; counts {
				refreshed++
				if line["read_id"] != id {
					t.Errorf("the refresh's line is %v, want it to name read_id %q, as the stamp does", line, id)
				}
			}
		}
		if refreshed != 1 {
			t.Errorf("the refresh wrote %d lines of its own, want one; it wrote %v", refreshed, lines)
		}
	})
}

// TestAFailedHistoryReadNamesItselfOnTheRowItLeavesIncomplete: a history read GitHub fails, past
// the 250 commits it lists, leaves the pull request's attribution incomplete, and the write names
// the read in its stamp: the id the read's context carries (ReadIDOf), the moment it read at and
// the history read's error, which the read's own line names under that id as read_id. A writer's
// results read-through stores it so; a read-only caller's read answers it so, and its request's
// reads of the stored rows lay it so (HeadStoredAt); a reconcile pass names the id it mints for
// itself. An intake names the GitHub delivery it handles, and for an envelope whose body the
// listener cut, the cut.
func TestAFailedHistoryReadNamesItselfOnTheRowItLeavesIncomplete(t *testing.T) {
	t.Parallel()
	failing := func(w http.ResponseWriter, _ *http.Request, _ *servedHistory) bool {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Server Error"}`)
		return true
	}
	wantStamp := func(t *testing.T, what string, got EarlierRead, by string, from, to time.Time, cause string) {
		t.Helper()
		if got.By != by || got.At.Before(from.Truncate(time.Microsecond)) || got.At.After(to) || !strings.Contains(got.Cause, cause) {
			t.Errorf("%s names the read %+v, want %q, made from %v to %v, its cause holding %q", what, got, by, from, to, cause)
		}
	}
	failedLine := func(t *testing.T, logged *logtest.Buffer) map[string]any {
		t.Helper()
		var failed []map[string]any
		for _, line := range logtest.JSONLines(t, logged.String()) {
			if line["msg"] == attributionReadLogMessage {
				failed = append(failed, line)
			}
		}
		if len(failed) != 1 {
			t.Fatalf("the read wrote %d lines %q, want one:\n%s", len(failed), attributionReadLogMessage, logged.String())
		}
		return failed[0]
	}
	t.Run("a writer's results read-through", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		fake := newFakeGitHub(t)
		commitPullsHistories(t, fake, deliveryRepo, failing, longHistory(deliveryRepo, 851, ""))
		now := time.Now().UTC().Truncate(time.Microsecond)
		if _, _, err := NewAttributor().ReadThroughCommitPulls(WithReadID(ctx, "the writer's read"), pool, fake.newTestClient(), nil, deliveryRepo, sha("e"), now); err != nil {
			t.Fatalf("the read-through: %v", err)
		}
		stamp := readIncompleteStamp(t, ctx, pool, 851)
		wantStamp(t, "#851's row", stamp, "the writer's read", now, now, "500")
		got, found, err := ResultsCommitPullFailure(ctx, pool, deliveryRepo, sha("e"))
		if err != nil || !found || got.By != stamp.By || !got.At.Equal(stamp.At) || got.Cause != stamp.Cause {
			t.Fatalf("commit discovery failure = %+v, %t, %v; want the same writer failure as #851's row: %+v", got, found, err, stamp)
		}
	})
	t.Run("a read-only caller's read", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		fake := newFakeGitHub(t)
		h := longHistory(deliveryRepo, 852, "")
		commitPullsHistories(t, fake, deliveryRepo, failing, h)
		logged := &logtest.Buffer{}
		messages := &CommitMessageReads{Logger: slog.New(slog.NewJSONHandler(logged, nil))}
		now := time.Now().UTC().Truncate(time.Microsecond)
		pulls, err := NewAttributor().ReadCommitPulls(WithReadID(ctx, "the read-only read"), pool, fake.newTestClient(), messages, HeadAnswers{}, deliveryRepo, sha("e"), now)
		if err != nil || len(pulls.Heads) != 1 || pulls.Heads[0].AttributionComplete {
			t.Fatalf("the read answered %+v and %v, want #852 alone, its attribution incomplete", pulls.Heads, err)
		}
		var answers HeadAnswers
		answers.Add(pulls)
		laid, err := HeadStoredAt(ctx, pool, deliveryRepo, h.headSHA(), "", answers)
		if err != nil || len(laid) != 1 {
			t.Fatalf("the read's stored heads at #852's head = %+v and %v, want #852", laid, err)
		}
		wantStamp(t, "#852's laid row", laid[0].Incomplete, "the read-only read", now, now, "500")
		if line := failedLine(t, logged); line["read_id"] != "the read-only read" {
			t.Errorf("the failed read's line is %v, want it to name read_id %q", line, "the read-only read")
		}
	})
	t.Run("a reconcile pass", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		fake := newFakeGitHub(t)
		h := longHistory(deliveryRepo, 853, "")
		commitPullsHistories(t, fake, deliveryRepo, failing, h)
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: deliveryRepo, Number: h.number, HeadSHA: h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatalf("store #853 unread: %v", err)
		}
		logged := &logtest.Buffer{}
		reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
		reconcile.log = slog.New(slog.NewJSONHandler(logged, nil))
		from := time.Now()
		reconcile.runOnce(ctx)
		stamp := readIncompleteStamp(t, ctx, pool, h.number)
		if _, err := uuid.Parse(stamp.By); err != nil {
			t.Errorf("the pass's stamp of #853 names the read %q, want the id the pass mints: %v", stamp.By, err)
		}
		wantStamp(t, "#853's row", stamp, stamp.By, from, time.Now(), "500")
		if line := failedLine(t, logged); line["read_id"] != stamp.By {
			t.Errorf("the failed read's line is %v, want it to name read_id %q, as the stamp does", line, stamp.By)
		}
	})
	t.Run("an intake's envelope whose body the listener cut", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		issue := seedHeadIssue(t, ctx, pool, 87)
		intake := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), nil, nil, NewAttributor())
		from := time.Now()
		if _, err := intake.recordPullRequestHead(withDeliveryID(ctx, "the delivery"), map[string]string{
			"kind": "pr", "action": "opened", "merged": "false", "repo": "acme/widgets",
			"number": "854", "title": issue + " the work", "body": "The work, described at length.", "body_truncated": "true",
			"head_ref": "legion/" + issue, "head_repo": "acme/widgets", "head_sha": sha("8"), "base_ref": "main",
			"url": "https://github.com/acme/widgets/pull/854", "updated_at": "2026-03-02T00:00:00Z",
		}, 854); err != nil {
			t.Fatalf("record the cut envelope of #854: %v", err)
		}
		wantStamp(t, "#854's row", readIncompleteStamp(t, ctx, pool, 854), "the delivery", from, time.Now(), errEnvelopeBodyCut.Error())
	})
}

func TestClosedUnmergedHistoryFailureDoesNotInvalidateResultsCoverage(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	history := longHistory(deliveryRepo, 853, "")
	history.closed = true
	commitPullsHistories(t, fake, deliveryRepo, func(w http.ResponseWriter, _ *http.Request, _ *servedHistory) bool {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"message":"Server Error"}`)
		return true
	}, history)
	now := time.Now()
	commit := sha("e")
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, deliveryRepo, commit, now); err != nil {
		t.Fatal(err)
	}
	if stamp := readIncompleteStamp(t, ctx, pool, history.number); !strings.Contains(stamp.Cause, "500") {
		t.Fatalf("the closed row lost its incomplete history cause: %+v", stamp)
	}
	proofs, err := ResultsAnsweredCommitPulls(ctx, pool, []string{commit}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, proved := proofs[[2]string{deliveryRepo, commit}]; !proved {
		t.Fatal("an unread history for a closed, unmerged pull request prevented complete results coverage")
	}
}
