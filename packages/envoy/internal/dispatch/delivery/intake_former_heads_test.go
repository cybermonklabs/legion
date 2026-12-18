package delivery

//ci:reads packages/contracts/fixtures/github-envelopes/pull-request-opened.json TestCapturePullRequestEnvelopeFixtures reads it through capturedEnvelope (os.ReadFile of ../../../../contracts/fixtures/github-envelopes) and delivers its payload
//ci:reads packages/contracts/fixtures/github-envelopes/pull-request-synchronize.json TestCapturePullRequestEnvelopeFixtures reads it through capturedEnvelope (os.ReadFile of ../../../../contracts/fixtures/github-envelopes) and delivers its payload
//ci:reads packages/contracts/fixtures/github-envelopes/pull-request-closed-merged.json TestCapturePullRequestEnvelopeFixtures reads it through capturedEnvelope (os.ReadFile of ../../../../contracts/fixtures/github-envelopes) and delivers its payload

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// intake_former_heads_test.go holds the `pull_request` envelope's record of the heads a pull
// request's pushes replaced (pull_request_former_heads) and of its open lifetime (closed_at,
// opened_at): each envelope goes through the intake's own handler (handlePullRequestEnvelope), as
// the listener's normalizer makes it of a GitHub webhook (contracts.GithubEnvelope).

// updateFormerHeadFixtures makes TestCapturePullRequestEnvelopeFixtures write the normalized
// envelopes of testdata/former-heads from the raw webhooks beside them, before it checks them.
var updateFormerHeadFixtures = flag.Bool("update", false, "write testdata/former-heads' normalized envelopes from the raw webhooks beside them")

// The heads of the former-head cases: whole commits that are no zero commit, which no push names
// as a head.
var (
	formerH0 = sha("a")
	formerH1 = sha("b")
	formerH2 = sha("c")
	formerH3 = sha("d")
)

// formerHeadsAt is seconds seconds past 10:00 on 2026-11-21 in UTC, the times of the cases: GitHub's
// updated_at counts whole seconds, so each case's seconds are the ones the rule compares.
func formerHeadsAt(seconds int) time.Time {
	return time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC).Add(time.Duration(seconds) * time.Second)
}

// prEvent is one `pull_request` event of a case: its action, the pull request's state and head at
// the event, the `before` of a `synchronize`, and the event's updated_at.
type prEvent struct {
	action, state, head, before string
	at                          time.Time
}

func opened(head string, at time.Time) prEvent { return prEvent{"opened", "open", head, "", at} }
func pushed(before, head string, at time.Time) prEvent {
	return prEvent{"synchronize", "open", head, before, at}
}
func reopened(head string, at time.Time) prEvent { return prEvent{"reopened", "open", head, "", at} }
func closedUnmerged(head string, at time.Time) prEvent {
	return prEvent{"closed", "closed", head, "", at}
}
func labeled(head string, at time.Time) prEvent { return prEvent{"labeled", "open", head, "", at} }

func (e prEvent) String() string {
	if e.action == "synchronize" {
		return fmt.Sprintf("synchronize(%.4s→%.4s, %s)", e.before, e.head, e.at.Format(time.TimeOnly))
	}
	return fmt.Sprintf("%s(%.4s, %s)", e.action, e.head, e.at.Format(time.TimeOnly))
}

// formerHeadsRig is a database of its own, with issue HEAD-<n> of acme/widgets that each pull
// request's title names, and an intake whose `pull_request` handler the cases drive one envelope at
// a time. Its GitHub stand-in answers no read of a pull request but the ones a case adds: a title
// that names the issue needs no commit message, so the head writes read nothing from GitHub.
type formerHeadsRig struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	fake   *fakeGitHub
	intake *Intake
	issue  string
}

func newFormerHeadsRig(t *testing.T, issueNumber int) *formerHeadsRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	return &formerHeadsRig{
		t: t, ctx: ctx, pool: pool, fake: fake, issue: seedHeadIssue(t, ctx, pool, issueNumber),
		intake: newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor()),
	}
}

// webhook is GitHub's `pull_request` webhook of event for repo's pull request number, titled after
// the rig's issue, as pullRequestWebhook shapes one.
func (r *formerHeadsRig) webhook(repo string, number int, event prEvent) map[string]any {
	body := map[string]any{
		"action":     event.action,
		"number":     number,
		"repository": map[string]any{"full_name": repo},
		"pull_request": map[string]any{
			"number": number, "title": r.issue + " the work", "body": "",
			"html_url": "https://github.com/" + repo + "/pull/" + strconv.Itoa(number),
			"user":     map[string]any{"login": "author"},
			"state":    event.state, "merged": false, "updated_at": event.at.Format(time.RFC3339),
			"head": map[string]any{"sha": event.head, "ref": "legion/work", "repo": map[string]any{"full_name": repo}},
			"base": map[string]any{"ref": "main"},
		},
	}
	if event.action == "synchronize" {
		body["before"], body["after"] = event.before, event.head
	}
	return body
}

// deliver hands the intake the envelope the listener's normalizer makes of event's webhook.
func (r *formerHeadsRig) deliver(repo string, number int, event prEvent) {
	r.t.Helper()
	r.deliverPayload(envelopePayload(r.t, r.webhook(repo, number, event)))
}

// deliverPayload hands the intake one `pull_request` envelope's payload, as it decodes it.
func (r *formerHeadsRig) deliverPayload(payload map[string]string) {
	r.t.Helper()
	if _, err := r.intake.handlePullRequestEnvelope(r.ctx, nil, payload); err != nil {
		r.t.Fatalf("deliver the %s envelope of %s#%s: %v", payload["action"], payload["repo"], payload["number"], err)
	}
}

// formerHeads is every former head of repo's pull request number, under any spelling of repo, as
// sha@event time in the order of the commits.
func (r *formerHeadsRig) formerHeads(repo string, number int) []string {
	r.t.Helper()
	return formerHeadsOf(r.t, r.ctx, r.pool, repo, number)
}

// formerHeadsOf is every former head the pool holds of repo's pull request number, under any
// spelling of repo, as sha@event time (15:04:05 in UTC, "-" for none) in the order of the commits.
func formerHeadsOf(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select head_sha || '@' || coalesce(to_char(event_at at time zone 'UTC', 'HH24:MI:SS'), '-')
		from pull_request_former_heads where lower(repo) = lower($1) and number = $2 order by head_sha`, repo, number)
	if err != nil {
		t.Fatalf("read the former heads of %s#%d: %v", repo, number, err)
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the former heads of %s#%d: %v", repo, number, err)
	}
	return heads
}

// formerAt is how formerHeadsOf names a former head.
func formerAt(head string, at time.Time) string {
	return head + "@" + at.UTC().Format(time.TimeOnly)
}

// lifetimeRow is the row of one pull request as the former-head cases read it.
type lifetimeRow struct {
	repo, state, head  string
	headBefore         *string
	checkedAt          *time.Time
	closedAt, openedAt *time.Time
}

// lifetime is the one row the pool holds of repo's pull request number in any spelling of repo,
// failing the test where it holds none or more than one.
func lifetimeOf(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) lifetimeRow {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select repo, state, head_sha, head_before_sha, checked_at, closed_at, opened_at
		from pull_request_heads where lower(repo) = lower($1) and number = $2`, repo, number)
	if err != nil {
		t.Fatalf("read the row of %s#%d: %v", repo, number, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (lifetimeRow, error) {
		var held lifetimeRow
		err := row.Scan(&held.repo, &held.state, &held.head, &held.headBefore, &held.checkedAt, &held.closedAt, &held.openedAt)
		return held, err
	})
	if err != nil {
		t.Fatalf("read the row of %s#%d: %v", repo, number, err)
	}
	if len(found) != 1 {
		t.Fatalf("%s#%d is stored in %d rows, want one: %+v", repo, number, len(found), found)
	}
	return found[0]
}

func (r *formerHeadsRig) lifetime(repo string, number int) lifetimeRow {
	r.t.Helper()
	return lifetimeOf(r.t, r.ctx, r.pool, repo, number)
}

// orders is every order of the events, each a permutation of them.
func orders(events []prEvent) [][]prEvent {
	if len(events) <= 1 {
		return [][]prEvent{slices.Clone(events)}
	}
	var all [][]prEvent
	for index, first := range events {
		rest := append(slices.Clone(events[:index]), events[index+1:]...)
		for _, tail := range orders(rest) {
			all = append(all, append([]prEvent{first}, tail...))
		}
	}
	return all
}

// TestASynchronizeEnvelopeRecordsItsBeforeAsAFormerHead holds the intake's record of a pull
// request's former heads: a `synchronize` envelope's `before` is a former head of the pull request
// while the push belongs to its current open lifetime, which is
// while the push's updated_at is strictly after the later of the pull request's last close and its
// last reopen (closed_at, opened_at), in every order the events can arrive in. Each case delivers
// its events in each order that can differ, each order on a pull request of its own:
//
//  1. a push at second T before the close, the close at T and the reopen at T leave no former head;
//  2. a push H1→H2 at the second T of reopened(H1, T), with an unmerged closed(H1, T) before it,
//     records no former head (the documented limit) and leaves the row open at H2, unread, in
//     every order: a same-second copy of the head the push replaced does not put it back;
//  3. a push at T+1 s after the reopen at T keeps its former head in any order, and so does a
//     push delivered before the reopen while a delayed earlier push is still to come;
//  4. `opened` at T and a push at T of a pull request that never closed keep the former head;
//  5. a same-second force push back H1→H2 then H2→H1 keeps H2 as a former head while H2 stays the
//     row's head, and after the delivery reconcile reads H1 as the head;
//  6. a same-second copy whose head no stored push names as its `before` writes its head and
//     leaves the row unread, as at main;
//  7. a push after a reopen that was never delivered, delivered before the close it followed,
//     keeps the row open at its head, advances closed_at to the close, and keeps only the former
//     head after the close;
//  8. TestACaseOnlySpellingPushUpdatesTheExistingRow: a push under another letter case of the
//     repository the row is stored under lands on that row and records its former head there;
//  9. a reopen delivered before its close clears the former heads before it and keeps a push
//     after it, and the late close leaves the row open.
//
// Each fails at main, where a push records no former head and no column bounds a lifetime.
func TestASynchronizeEnvelopeRecordsItsBeforeAsAFormerHead(t *testing.T) {
	t.Parallel()
	const repo = deliveryRepo
	at := formerHeadsAt

	t.Run("1 a push, the close and the reopen of one second leave no former head", func(t *testing.T) {
		t.Parallel()
		rig := newFormerHeadsRig(t, 401)
		for index, order := range orders([]prEvent{pushed(formerH0, formerH1, at(10)), closedUnmerged(formerH1, at(10)), reopened(formerH1, at(10))}) {
			number := 100 + index
			rig.deliver(repo, number, opened(formerH0, at(0)))
			for _, event := range order {
				rig.deliver(repo, number, event)
			}
			if got := rig.formerHeads(repo, number); len(got) != 0 {
				t.Errorf("%v: #%d keeps the former heads %v, want none: the push of the close's own second is not of the reopened lifetime", order, number, got)
			}
			row := rig.lifetime(repo, number)
			if want := at(10); row.state != "open" || row.head != formerH1 || !sameMoment(row.closedAt, &want) || !sameMoment(row.openedAt, &want) {
				t.Errorf("%v: #%d = %s at %.4s closed %v opened %v, want open at %.4s, closed and reopened at %s",
					order, number, row.state, row.head, row.closedAt, row.openedAt, formerH1, want.Format(time.TimeOnly))
			}
		}
	})

	t.Run("2 a push in the reopen's own second keeps its head and records no former head", func(t *testing.T) {
		t.Parallel()
		rig := newFormerHeadsRig(t, 402)
		for index, order := range orders([]prEvent{reopened(formerH1, at(10)), pushed(formerH1, formerH2, at(10)), closedUnmerged(formerH1, at(10))}) {
			number := 100 + index
			rig.deliver(repo, number, opened(formerH1, at(0)))
			for _, event := range order {
				rig.deliver(repo, number, event)
			}
			if got := rig.formerHeads(repo, number); len(got) != 0 {
				t.Errorf("%v: #%d keeps the former heads %v, want none: a push in the reopen's own second is the documented limit", order, number, got)
			}
			row := rig.lifetime(repo, number)
			if row.state != "open" || row.head != formerH2 || row.checkedAt != nil {
				t.Errorf("%v: #%d = %s at %.4s read %v, want open at %.4s and unread: a same-second copy of %.4s, the head the push replaced, put it back",
					order, number, row.state, row.head, row.checkedAt, formerH2, formerH1)
			}
			if row.headBefore == nil || *row.headBefore != formerH1 {
				t.Errorf("%v: #%d holds head_before_sha %v, want %.4s, the head its push replaced", order, number, row.headBefore, formerH1)
			}
		}
	})

	t.Run("3 a push a second after the reopen keeps its former head in any order", func(t *testing.T) {
		t.Parallel()
		rig := newFormerHeadsRig(t, 403)
		for index, order := range orders([]prEvent{closedUnmerged(formerH1, at(5)), reopened(formerH1, at(10)), pushed(formerH1, formerH2, at(11))}) {
			number := 100 + index
			rig.deliver(repo, number, opened(formerH1, at(0)))
			for _, event := range order {
				rig.deliver(repo, number, event)
			}
			if got, want := rig.formerHeads(repo, number), []string{formerAt(formerH1, at(11))}; !slices.Equal(got, want) {
				t.Errorf("%v: #%d keeps the former heads %v, want %v", order, number, got, want)
			}
			if row := rig.lifetime(repo, number); row.state != "open" || row.head != formerH2 {
				t.Errorf("%v: #%d = %s at %.4s, want open at %.4s", order, number, row.state, row.head, formerH2)
			}
		}
		t.Run("a later push delivered before the reopen, and the delayed push after it", func(t *testing.T) {
			const number = 200
			rig.deliver(repo, number, opened(formerH1, at(0)))
			for _, event := range []prEvent{
				closedUnmerged(formerH1, at(5)), pushed(formerH2, formerH3, at(12)), reopened(formerH1, at(10)), pushed(formerH1, formerH2, at(11)),
			} {
				rig.deliver(repo, number, event)
			}
			if got, want := rig.formerHeads(repo, number), []string{formerAt(formerH1, at(11)), formerAt(formerH2, at(12))}; !slices.Equal(got, want) {
				t.Errorf("#%d keeps the former heads %v, want %v: both pushes came after the reopen", number, got, want)
			}
			if row := rig.lifetime(repo, number); row.state != "open" || row.head != formerH3 {
				t.Errorf("#%d = %s at %.4s, want open at %.4s", number, row.state, row.head, formerH3)
			}
		})
	})

	t.Run("4 opened and a push of one second keep the former head of a pull request never closed", func(t *testing.T) {
		t.Parallel()
		rig := newFormerHeadsRig(t, 404)
		for index, order := range orders([]prEvent{opened(formerH1, at(10)), pushed(formerH1, formerH2, at(10))}) {
			number := 100 + index
			for _, event := range order {
				rig.deliver(repo, number, event)
			}
			if got, want := rig.formerHeads(repo, number), []string{formerAt(formerH1, at(10))}; !slices.Equal(got, want) {
				t.Errorf("%v: #%d keeps the former heads %v, want %v", order, number, got, want)
			}
			if row := rig.lifetime(repo, number); row.state != "open" || row.head != formerH2 {
				t.Errorf("%v: #%d = %s at %.4s, want open at %.4s", order, number, row.state, row.head, formerH2)
			}
		}
	})

	t.Run("5 a same-second force push back keeps both heads it replaced", func(t *testing.T) {
		t.Parallel()
		rig := newFormerHeadsRig(t, 405)
		const number = 105
		rig.deliver(repo, number, opened(formerH1, at(0)))
		rig.deliver(repo, number, pushed(formerH1, formerH2, at(10)))
		rig.deliver(repo, number, pushed(formerH2, formerH1, at(10)))
		want := []string{formerAt(formerH1, at(10)), formerAt(formerH2, at(10))}
		if got := rig.formerHeads(repo, number); !slices.Equal(got, want) {
			t.Fatalf("#%d keeps the former heads %v after the push back, want %v", number, got, want)
		}
		if row := rig.lifetime(repo, number); row.head != formerH2 || row.checkedAt != nil {
			t.Fatalf("#%d is at %.4s read %v after the push back, want %.4s and unread: the copy names the head the stored push replaced",
				number, row.head, row.checkedAt, formerH2)
		}
		rig.fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
			body := rig.webhook(repo, number, opened(formerH1, at(20)))
			mustEncode(t, w, body["pull_request"])
		})
		if err := NewAttributor().RefreshPullRequestHead(rig.ctx, rig.pool, rig.fake.newTestClient(), nil, nil, repo, number, time.Now()); err != nil {
			t.Fatalf("the delivery reconcile's read of #%d: %v", number, err)
		}
		if row := rig.lifetime(repo, number); row.head != formerH1 || row.headBefore != nil {
			t.Fatalf("#%d is at %.4s with head_before_sha %v after the reconcile's read, want %.4s and none", number, row.head, row.headBefore, formerH1)
		}
		if got := rig.formerHeads(repo, number); !slices.Equal(got, want) {
			t.Fatalf("#%d keeps the former heads %v after the reconcile read %.4s, want %v", number, got, formerH1, want)
		}
	})

	t.Run("6 a same-second copy at a head no push names writes its head and leaves the row unread", func(t *testing.T) {
		t.Parallel()
		rig := newFormerHeadsRig(t, 406)
		const number = 106
		rig.deliver(repo, number, opened(formerH1, at(10)))
		rig.deliver(repo, number, labeled(formerH2, at(10)))
		if row := rig.lifetime(repo, number); row.head != formerH2 || row.checkedAt != nil || row.headBefore != nil {
			t.Fatalf("#%d = %.4s read %v before %v, want %.4s, unread and no head_before_sha, as at main", number, row.head, row.checkedAt, row.headBefore, formerH2)
		}
		if got := rig.formerHeads(repo, number); len(got) != 0 {
			t.Fatalf("#%d keeps the former heads %v, want none: no push was delivered", number, got)
		}
	})

	t.Run("7 a push after an undelivered reopen, delivered before the close, keeps only its own former head", func(t *testing.T) {
		t.Parallel()
		rig := newFormerHeadsRig(t, 407)
		const number = 107
		rig.deliver(repo, number, opened(formerH0, at(0)))
		rig.deliver(repo, number, pushed(formerH0, formerH1, at(10)))
		rig.deliver(repo, number, pushed(formerH2, formerH3, at(30)))
		rig.deliver(repo, number, closedUnmerged(formerH1, at(20)))
		row := rig.lifetime(repo, number)
		if want := at(20); row.state != "open" || row.head != formerH3 || !sameMoment(row.closedAt, &want) || row.openedAt != nil {
			t.Fatalf("#%d = %s at %.4s closed %v opened %v, want open at %.4s, closed at %s and never reopened",
				number, row.state, row.head, row.closedAt, row.openedAt, formerH3, want.Format(time.TimeOnly))
		}
		if got, want := rig.formerHeads(repo, number), []string{formerAt(formerH2, at(30))}; !slices.Equal(got, want) {
			t.Fatalf("#%d keeps the former heads %v, want %v: %.4s is of the lifetime the close ended", number, got, want, formerH0)
		}
	})

	t.Run("8 TestACaseOnlySpellingPushUpdatesTheExistingRow", func(t *testing.T) {
		t.Parallel()
		rig := newFormerHeadsRig(t, 408)
		const number = 70
		rig.deliver("Acme/Widgets", number, opened(formerH1, at(0)))
		rig.deliver("acme/widgets", number, pushed(formerH1, formerH2, at(10)))
		if repos := headRepos(t, rig.ctx, rig.pool, number); len(repos) != 1 || repos[0] != "Acme/Widgets" {
			t.Fatalf("#%d is stored under %v, want one row under Acme/Widgets: a push under another case of the name made a second row", number, repos)
		}
		if row := rig.lifetime("Acme/Widgets", number); row.head != formerH2 {
			t.Fatalf("Acme/Widgets#%d is at %.4s, want %.4s", number, row.head, formerH2)
		}
		var keyed []string
		rows, err := rig.pool.Query(rig.ctx, `select repo || '@' || head_sha from pull_request_former_heads where number = $1`, number)
		if err == nil {
			keyed, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil || !slices.Equal(keyed, []string{"Acme/Widgets@" + formerH1}) {
			t.Fatalf("the former heads of #%d = %v, %v; want %.4s under Acme/Widgets, the key the row is stored under", number, keyed, err, formerH1)
		}
	})

	t.Run("9 a reopen delivered before its close clears the former heads before it", func(t *testing.T) {
		t.Parallel()
		rig := newFormerHeadsRig(t, 409)
		const number = 109
		rig.deliver(repo, number, opened(formerH0, at(0)))
		rig.deliver(repo, number, pushed(formerH0, formerH1, at(10)))
		rig.deliver(repo, number, reopened(formerH1, at(30)))
		if got := rig.formerHeads(repo, number); len(got) != 0 {
			t.Fatalf("#%d keeps the former heads %v after the reopen, want none", number, got)
		}
		rig.deliver(repo, number, pushed(formerH1, formerH2, at(40)))
		rig.deliver(repo, number, closedUnmerged(formerH1, at(20)))
		row := rig.lifetime(repo, number)
		if closed, reopen := at(20), at(30); row.state != "open" || row.head != formerH2 || !sameMoment(row.closedAt, &closed) || !sameMoment(row.openedAt, &reopen) {
			t.Fatalf("#%d = %s at %.4s closed %v opened %v, want open at %.4s, closed at %s and reopened at %s: the late close is older than the reopen",
				number, row.state, row.head, row.closedAt, row.openedAt, formerH2, closed.Format(time.TimeOnly), reopen.Format(time.TimeOnly))
		}
		if got, want := rig.formerHeads(repo, number), []string{formerAt(formerH1, at(40))}; !slices.Equal(got, want) {
			t.Fatalf("#%d keeps the former heads %v, want %v", number, got, want)
		}
	})
}

// A push to a pull request of a SHA-256 repository names its before and its head by 64 digits: the
// `synchronize` envelope moves the row to its head, keeps its before as head_before_sha and records
// it as a former head, as a SHA-1 repository's 40-digit push does (case 4 above).
func TestASynchronizeAtASHA256HeadKeepsItsBefore(t *testing.T) {
	t.Parallel()
	const (
		before = "4a6c0d2b9e8f71356b0a2c4e6f8d1a3b5c7e9f0a2b4c6d8e0f1a3b5c7d9e1f23"
		head   = "5b7d1e3c0f9a82467c1b3d5f7a9e2b4c6d8f0a1b3c5d7e9f1a2b4c6d8e0f2a34"
		number = 120
	)
	rig := newFormerHeadsRig(t, 420)
	rig.deliver(deliveryRepo, number, opened(before, formerHeadsAt(0)))
	rig.deliver(deliveryRepo, number, pushed(before, head, formerHeadsAt(10)))
	row := rig.lifetime(deliveryRepo, number)
	if row.state != "open" || row.head != head || row.headBefore == nil || *row.headBefore != before {
		t.Fatalf("#%d = %s at %s with head_before_sha %v, want open at %s with head_before_sha %s", number, row.state, row.head, row.headBefore, head, before)
	}
	if got, want := rig.formerHeads(deliveryRepo, number), []string{formerAt(before, formerHeadsAt(10))}; !slices.Equal(got, want) {
		t.Fatalf("#%d keeps the former heads %v, want %v", number, got, want)
	}
}

// formerHeadsFixtures is the directory of the envelopes the listener's normalizer makes of a
// `closed` webhook of a pull request that did not merge and of a `reopened` webhook, beside the raw
// webhooks they are made of: the two shapes packages/contracts/fixtures/github-envelopes does not
// hold.
const formerHeadsFixtures = "testdata/former-heads"

// githubEnvelopes is packages/contracts' directory of the normalized envelopes of GitHub webhooks.
const githubEnvelopes = "../../../../contracts/fixtures/github-envelopes"

// capturedEnvelope is one normalized envelope as a fixture file holds it.
type capturedEnvelope struct {
	Topic          string            `json:"topic"`
	PayloadSummary string            `json:"payload_summary"`
	Payload        map[string]string `json:"payload"`
}

// readCapturedEnvelope reads the fixture at path.
func readCapturedEnvelope(t *testing.T, path string) capturedEnvelope {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var envelope capturedEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return envelope
}

// normalizedFixture is the bytes of the fixture the listener's normalizer makes of the raw
// webhook raw-<name>.json, as contracts' TestGithubEnvelopeGoldens writes a golden: the envelope's
// topic, summary and payload, json.MarshalIndent's output and a newline.
func normalizedFixture(t *testing.T, name string) []byte {
	t.Helper()
	path := filepath.Join(formerHeadsFixtures, "raw-"+name+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: "fixture-" + name, Body: body})
	captured := capturedEnvelope{Topic: envelope.Topic, PayloadSummary: envelope.PayloadSummary}
	if err := json.Unmarshal([]byte(envelope.Payload), &captured.Payload); err != nil {
		t.Fatalf("decode the payload normalized from %s: %v", path, err)
	}
	encoded, err := json.MarshalIndent(captured, "", "  ")
	if err != nil {
		t.Fatalf("encode the envelope normalized from %s: %v", path, err)
	}
	return append(encoded, '\n')
}

// TestCapturePullRequestEnvelopeFixtures holds testdata/former-heads' normalized `closed` and
// `reopened` envelopes to what the listener's real normalizer (contracts.GithubEnvelope) makes of
// the raw webhooks beside them, byte for byte; with -update it writes them first:
//
//	go -C packages/envoy test -count=1 -run '^TestCapturePullRequestEnvelopeFixtures$' ./internal/dispatch/delivery/ -update
//
// Then it delivers the five normalized `pull_request` envelopes of one pull request through the
// intake's handler: `opened`, `synchronize` and the merged `closed` of
// packages/contracts/fixtures/github-envelopes, and this directory's unmerged `closed` and
// `reopened`. In the order GitHub sent them, the push records its `before` as a former head, the
// close sets closed_at and ends it, the reopen sets opened_at, the push delivered again after the
// reopen records nothing, and the merge ends the lifetime again; with the reopen delivered before
// the close, the reopen ends the former head and the late close leaves the row open. It fails at
// main, where no envelope records a former head or bounds a lifetime.
func TestCapturePullRequestEnvelopeFixtures(t *testing.T) {
	// Not parallel: under -update it writes testdata/former-heads, which its own read follows.
	for _, name := range []string{"pull-request-closed", "pull-request-reopened"} {
		normalized := normalizedFixture(t, name)
		path := filepath.Join(formerHeadsFixtures, name+".json")
		if *updateFormerHeadFixtures {
			if err := os.WriteFile(path, normalized, 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
		}
		saved, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if string(saved) != string(normalized) {
			t.Fatalf("%s is not what the listener's normalizer makes of raw-%s.json; write it again with -update:\nsaved %s\nmade  %s",
				path, name, saved, normalized)
		}
	}

	envelope := func(path string) map[string]string {
		t.Helper()
		return readCapturedEnvelope(t, path).Payload
	}
	openedEnvelope := envelope(filepath.Join(githubEnvelopes, "pull-request-opened.json"))
	synchronized := envelope(filepath.Join(githubEnvelopes, "pull-request-synchronize.json"))
	merged := envelope(filepath.Join(githubEnvelopes, "pull-request-closed-merged.json"))
	closed := envelope(filepath.Join(formerHeadsFixtures, "pull-request-closed.json"))
	reopenedEnvelope := envelope(filepath.Join(formerHeadsFixtures, "pull-request-reopened.json"))
	repo := openedEnvelope["repo"]
	number, err := strconv.Atoi(openedEnvelope["number"])
	if err != nil {
		t.Fatalf("the opened envelope names pull request %q: %v", openedEnvelope["number"], err)
	}
	for _, payload := range []map[string]string{synchronized, merged, closed, reopenedEnvelope} {
		if payload["repo"] != repo || payload["number"] != openedEnvelope["number"] {
			t.Fatalf("an envelope names %s#%s, want %s#%d: the five envelopes are of one pull request", payload["repo"], payload["number"], repo, number)
		}
	}
	before, head := synchronized["before"], synchronized["head_sha"]
	if before == "" || before == head || closed["head_sha"] != head || reopenedEnvelope["head_sha"] != head ||
		closed["merged"] != "false" || closed["state"] != "closed" || reopenedEnvelope["state"] != "open" {
		t.Fatalf("the fixtures are not the pull request's push from %.7s to %.7s then its unmerged close and reopen at %.7s: %v %v %v",
			before, head, head, synchronized, closed, reopenedEnvelope)
	}
	moment := func(payload map[string]string) time.Time {
		t.Helper()
		at, err := time.Parse(time.RFC3339, payload["updated_at"])
		if err != nil {
			t.Fatalf("the %s envelope's updated_at: %v", payload["action"], err)
		}
		return at
	}
	pushedAt, closedAt, reopenedAt, mergedAt := moment(synchronized), moment(closed), moment(reopenedEnvelope), moment(merged)
	if !(pushedAt.Before(closedAt) && closedAt.Before(reopenedAt) && reopenedAt.Before(mergedAt)) {
		t.Fatalf("the fixtures' times are %s, %s, %s and %s; want the push, the close, the reopen and the merge in that order", pushedAt, closedAt, reopenedAt, mergedAt)
	}
	type wanted struct {
		state, head        string
		former             []string
		closedAt, openedAt *time.Time
	}
	newRig := func(t *testing.T) *formerHeadsRig {
		rig := newFormerHeadsRig(t, 410)
		rig.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", repo, number), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, []any{})
		})
		return rig
	}
	check := func(t *testing.T, rig *formerHeadsRig, step string, want wanted) {
		t.Helper()
		row := rig.lifetime(repo, number)
		if row.state != want.state || row.head != want.head || !sameMoment(row.closedAt, want.closedAt) || !sameMoment(row.openedAt, want.openedAt) {
			t.Fatalf("after %s, %s#%d = %s at %.7s closed %v opened %v; want %s at %.7s closed %v opened %v",
				step, repo, number, row.state, row.head, row.closedAt, row.openedAt, want.state, want.head, want.closedAt, want.openedAt)
		}
		if got := rig.formerHeads(repo, number); !slices.Equal(got, want.former) {
			t.Fatalf("after %s, %s#%d keeps the former heads %v, want %v", step, repo, number, got, want.former)
		}
	}
	t.Run("in the order GitHub sent them", func(t *testing.T) {
		rig := newRig(t)
		rig.deliverPayload(openedEnvelope)
		check(t, rig, "opened", wanted{state: "open", head: before})
		rig.deliverPayload(synchronized)
		check(t, rig, "synchronize", wanted{state: "open", head: head, former: []string{formerAt(before, pushedAt)}})
		rig.deliverPayload(closed)
		check(t, rig, "the unmerged close", wanted{state: "closed", head: head, closedAt: &closedAt})
		rig.deliverPayload(reopenedEnvelope)
		check(t, rig, "the reopen", wanted{state: "open", head: head, closedAt: &closedAt, openedAt: &reopenedAt})
		rig.deliverPayload(synchronized)
		check(t, rig, "the push delivered again", wanted{state: "open", head: head, closedAt: &closedAt, openedAt: &reopenedAt})
		rig.deliverPayload(merged)
		check(t, rig, "the merge", wanted{state: "merged", head: head, closedAt: &mergedAt, openedAt: &reopenedAt})
	})
	t.Run("the reopen delivered before its close", func(t *testing.T) {
		rig := newRig(t)
		rig.deliverPayload(openedEnvelope)
		rig.deliverPayload(synchronized)
		rig.deliverPayload(reopenedEnvelope)
		check(t, rig, "the reopen", wanted{state: "open", head: head, openedAt: &reopenedAt})
		rig.deliverPayload(closed)
		check(t, rig, "the late close", wanted{state: "open", head: head, closedAt: &closedAt, openedAt: &reopenedAt})
		rig.deliverPayload(merged)
		check(t, rig, "the merge", wanted{state: "merged", head: head, closedAt: &mergedAt, openedAt: &reopenedAt})
	})
}
