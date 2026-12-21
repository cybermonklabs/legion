package delivery

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A clean pass clears unread ordinary facts and advances the repository clock. A failed list
// node, alias, or entire batch must not hide other pull requests or advance that clock. A numbered
// failed node must not be fetched again, but a null node has no number and gets its first read
// through the retained path. initialReads counts list and direct reads, not REST head repair.
func TestWindowReconcilePassReadsEachUnreadFactAgain(t *testing.T) {
	t.Parallel()
	priorReadAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seedPriorReadAt := func(t *testing.T, r *WindowReconcile) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, complete_read_at)
			values ('acme/widgets', 'main', 'base', '{CodeQL,ci-ok}', $1, $1)
			on conflict (repo) do update set read_at = excluded.read_at, complete_read_at = excluded.complete_read_at`, priorReadAt); err != nil {
			t.Fatalf("seed the prior complete-read timestamp: %v", err)
		}
	}
	requireRepositoryClock := func(t *testing.T, r *WindowReconcile, complete bool) {
		t.Helper()
		var readAt, completeAt time.Time
		if err := r.pool.QueryRow(t.Context(), `select read_at, complete_read_at from merge_window_repositories
			where repo = 'acme/widgets'`).Scan(&readAt, &completeAt); err != nil {
			t.Fatalf("read the repository's complete-read clocks: %v", err)
		}
		if complete {
			if !readAt.After(priorReadAt) || !completeAt.Equal(readAt) {
				t.Errorf("the clean pass recorded read_at=%s, complete_read_at=%s; want the same time after %s", readAt, completeAt, priorReadAt)
			}
		} else if !readAt.Equal(priorReadAt) || !completeAt.Equal(priorReadAt) {
			t.Errorf("the failed pass recorded read_at=%s, complete_read_at=%s; want both unchanged at %s", readAt, completeAt, priorReadAt)
		}
	}
	type row struct {
		windowUnreadWay
		failing      []int // reads that fail in the pass that answers the others
		writeFailure bool  // a database constraint rejects ordinary facts for the named neighbour
		closed       int   // a retained neighbour GitHub reports closed
		notRetained  int   // a neighbour whose observed review keeps it out of retained reads
	}
	var rows []row
	for _, way := range windowUnreadWays() {
		rows = append(rows, row{windowUnreadWay: way})
	}
	// beside is a direct read's pull request, #number, marked by GitHub's answer of no pull request,
	// with prepare run after its own; then answer has GitHub answer it, and run its own.
	beside := func(number int, name string, prepare func(*testing.T, *WindowReconcile, *windowTestGitHub, *windowTestCI),
		answer func(*windowTestGitHub, *windowTestCI)) windowUnreadWay {
		direct := windowDirectNotFoundWay(number)
		direct.name = name
		directPrepare, directAnswer := direct.prepare, direct.answer
		direct.prepare = func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
			directPrepare(t, r, fake, ci)
			if prepare != nil {
				prepare(t, r, fake, ci)
			}
		}
		direct.answer = func(fake *windowTestGitHub, ci *windowTestCI) {
			directAnswer(fake, ci)
			answer(fake, ci)
		}
		return direct
	}
	approved26 := func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
		seedObservedWindowPulls(t, r, fake, "APPROVED", 26)
		fake.pulls, fake.direct[26] = append(fake.pulls, windowTestPull(26, "main")), windowTestPull(26, "main")
	}
	// A successful GitHub answer can still fail to save. Reject only the neighbour's draft
	// write, so the pass must continue after its ordinary write fails.
	rejectDraft := func(t *testing.T, r *WindowReconcile, number int) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), fmt.Sprintf(`alter table pull_request_window_facts add constraint reject_draft
			check (number <> %d or draft is not true)`, number)); err != nil {
			t.Fatal(err)
		}
	}
	none := windowDirectNotFoundWay(24)
	none.name = "a retained pull request whose observed review decision is NONE"
	none.prepare = func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
		seedObservedWindowPulls(t, r, fake, nil, 24)
		seedObservedWindowPulls(t, r, fake, "REVIEW_REQUIRED", 27)
	}
	var batch []int
	for n := 100; n <= 119; n++ {
		batch = append(batch, n)
	}
	rows = append(rows,
		row{windowUnreadWay: none, notRetained: 27},
		row{windowUnreadWay: beside(21, "a direct read's pull request beside a listed one whose state cannot be saved",
			func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, ci *windowTestCI) {
				approved26(t, r, fake, ci)
				rejectDraft(t, r, 26)
			},
			func(fake *windowTestGitHub, _ *windowTestCI) {
				listed := windowTestPull(26, "main")
				listed["isDraft"] = true
				fake.pulls, fake.direct[26] = []map[string]any{listed, windowTestPull(7, "main")}, listed
			}), failing: []int{26}, writeFailure: true},
		row{windowUnreadWay: beside(21, "a direct read's pull request beside a listed one whose review decision GitHub refuses", approved26,
			func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.nodeRefused = map[int]string{26: "reviewDecision"}
			}), failing: []int{26}},
		row{windowUnreadWay: beside(21, "a direct read's pull request beside a listed one whose node GitHub answers null", approved26,
			func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.nodeRefused = map[int]string{26: "mergeable"}
			}), failing: []int{26}},
		row{windowUnreadWay: beside(21, "a direct read's pull request after one in its batch whose state cannot be saved",
			func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedObservedWindowPulls(t, r, fake, "APPROVED", 19)
				rejectDraft(t, r, 19)
			},
			func(fake *windowTestGitHub, _ *windowTestCI) {
				pull := windowTestPull(19, "main")
				pull["isDraft"] = true
				fake.direct[19] = pull
			}), failing: []int{19}, writeFailure: true},
		row{windowUnreadWay: beside(21, "a direct read's pull request beside one in its batch whose node GitHub refuses",
			func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedObservedWindowPulls(t, r, fake, "APPROVED", 19)
				fake.direct[19] = windowTestPull(19, "main")
			},
			func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.nodeRefused = map[int]string{19: "mergeable"}
			}), failing: []int{19}},
		// GitHub refuses #19 at its alias, as a whole and with no NOT_FOUND: a failed read, not an
		// answer that no such pull request exists.
		row{windowUnreadWay: beside(21, "a direct read's pull request beside one in its batch GitHub refuses whole",
			func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedObservedWindowPulls(t, r, fake, "APPROVED", 19)
				fake.direct[19] = windowTestPull(19, "main")
			},
			func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.nodeRefused = map[int]string{19: "."}
			}), failing: []int{19}},
		row{windowUnreadWay: beside(21, "a direct read's pull request beside one in its batch GitHub says is closed",
			func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedObservedWindowPulls(t, r, fake, "APPROVED", 19)
			},
			func(fake *windowTestGitHub, _ *windowTestCI) {
				pull := windowTestPull(19, "main")
				pull["state"] = "CLOSED"
				rest := windowRESTPullAt(19, "the work", "main", "head-19")
				rest["state"] = "closed"
				fake.direct[19], fake.rest[19] = pull, rest
			}), closed: 19},
		// #121 is the second batch's: the twenty retained pull requests before it fill the first.
		row{windowUnreadWay: beside(121, "a direct read's pull request in the batch after one GitHub refuses whole",
			func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedObservedWindowPulls(t, r, fake, "APPROVED", batch...)
				for _, n := range batch {
					fake.direct[n] = windowTestPull(n, "main")
				}
			},
			func(fake *windowTestGitHub, _ *windowTestCI) { fake.refuseDirectReads = 1 }), failing: batch},
		// A queued pull request with no approval, which the list does not record, whose head row
		// a refused repair leaves behind its facts: only the arm of queued pull requests reaches it.
		row{windowUnreadWay: windowUnreadWay{name: "a refused repair of a queued pull request with no approval", number: 25,
			prepare: func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, _ *windowTestCI) {
				seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 25, "main")
				pull := windowUnapproved(25)
				pull["headRefOid"] = "head-25b"
				fake.direct[25], fake.queue, fake.restForbidden = pull, []any{queueEntryAt(25, "head-25b", "group-25")}, true
			},
			facts: map[string]string{mergewindow.UnreadState: "the read of its head row failed: fetch acme/widgets PR #25: the GitHub App cannot read the repository: acme/widgets: status 403: {\"message\":\"Resource not accessible by integration\"}\n"},
			answer: func(fake *windowTestGitHub, _ *windowTestCI) {
				fake.restForbidden = false
				fake.rest[25] = windowRESTPullAt(25, "the work", "main", "head-25b")
			}}},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, ci, _ := row.start(t)
			row.leave(t, r)
			for fact, cause := range row.facts {
				requireWindowUnread(t, r, row.number, fact, true, cmp.Or(row.stored[fact], cause))
			}
			fake.mu.Lock()
			row.answer(fake, ci)
			clear(fake.initialReads)
			fake.mu.Unlock()
			seedPriorReadAt(t, r)
			err := r.Pass(t.Context())
			if (err != nil) != (len(row.failing) > 0) {
				t.Fatalf("the pass whose reads GitHub answers = %v; want an error only for the reads of %v", err, row.failing)
			}
			if row.writeFailure {
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.ConstraintName != "reject_draft" {
					t.Fatalf("the answering pass did not hit the neighbour's rejected write: %v", err)
				}
			}
			fake.mu.Lock()
			reads := maps.Clone(fake.initialReads)
			fake.mu.Unlock()
			for number, n := range reads {
				if n > 1 {
					t.Errorf("the pass read #%d %d times from the list and directly, want once", number, n)
				}
			}
			for _, number := range row.failing {
				if reads[number] != 1 {
					t.Errorf("the pass read #%d, whose read fails, %d times from the list and directly, want once", number, reads[number])
				}
			}
			wantReads := 1
			if _, queue := row.facts[mergewindow.UnreadQueue]; queue {
				wantReads = 0 // A complete queue read can answer a dequeued pull without fetching it.
			}
			if reads[row.number] != wantReads {
				t.Errorf("the answering pass read #%d %d times, want %d", row.number, reads[row.number], wantReads)
			}
			if row.notRetained != 0 && reads[row.notRetained] != 0 {
				t.Errorf("the answering pass read #%d without a retained review or queue place", row.notRetained)
			}
			if row.closed != 0 {
				if reads[row.closed] != 1 || readHead(t, t.Context(), r.pool, "acme/widgets", row.closed).State != "closed" {
					t.Errorf("the answering pass did not read and close #%d", row.closed)
				}
			}
			requireRepositoryClock(t, r, len(row.failing) == 0)
			all, err := readWindowPullRequests(t.Context(), r.pool, windowPullRequests, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range all {
				if slices.Contains(row.failing, p.Head.Number) || p.Facts == nil {
					continue
				}
				if unread := slices.DeleteFunc(slices.Clone(p.Facts.Unread), func(fact string) bool {
					return !slices.Contains(windowGitHubFacts, fact)
				}); len(unread) > 0 {
					t.Errorf("#%d after the pass that answers every read = %v unread (%v), want none", p.Head.Number, unread, p.Facts.UnreadCauses)
				}
			}
			for fact := range row.facts {
				requireWindowUnread(t, r, row.number, fact, false, "")
			}
		})
	}
	t.Run("a rate-limited listed neighbour starts no retained read", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		seedRankedWindowPair(t, ctx, r.pool, 44, 45, "main")
		fake.mu.Lock()
		seedObservedWindowPulls(t, r, fake, "APPROVED", 21)
		fake.pulls = append(fake.pulls, windowTestPull(21, "main"))
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		if facts := windowOpenFactsOf(t, r, 21); len(facts.Unread) != 0 || len(facts.UnreadCauses) != 0 {
			t.Fatalf("#21's facts are not clear before the rate limit: %+v", facts)
		}
		fake.mu.Lock()
		fake.pulls = []map[string]any{windowTestPullAt(44, "main", "head-44b"), windowTestPull(45, "main")}
		fake.direct[21] = windowTestPull(21, "main")
		fake.restRateLimited = true
		fake.directReads = 0
		fake.mu.Unlock()
		seedPriorReadAt(t, r)
		if err := r.Pass(ctx); err == nil {
			t.Fatal("the rate-limited repository read succeeded")
		} else if _, limited := githubapp.AsRateLimit(err); !limited {
			t.Fatalf("the repository read failed without GitHub's rate limit: %v", err)
		}
		requireRepositoryClock(t, r, false)
		fake.mu.Lock()
		directReads := fake.directReads
		fake.mu.Unlock()
		if directReads != 0 {
			t.Errorf("the rate-limited repository started %d retained direct reads, want none", directReads)
		}
		if facts := windowOpenFactsOf(t, r, 21); len(facts.Unread) != 0 || len(facts.UnreadCauses) != 0 {
			t.Errorf("the rate-limited neighbour changed #21's facts: %+v", facts)
		}
	})
	t.Run("only an unread queue place retains a pull request after a failed queue read", func(t *testing.T) {
		t.Parallel()
		const number = 27
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		seedWindowHead(t, ctx, r.pool, "acme/widgets", number, "main")
		recordWindowPayload(t, ctx, r.pool, map[string]any{
			"kind": "pr", "action": "enqueued", "number": "27", "head_sha": "head-27", "base_ref": "main",
		})
		fake.mu.Lock()
		fake.queueRefused = true
		pull := windowUnapproved(number)
		pull["isDraft"] = true
		fake.direct[number] = pull
		fake.mu.Unlock()
		if err := r.Pass(ctx); err == nil {
			t.Fatal("the queue read was not refused")
		}
		requireWindowUnread(t, r, number, mergewindow.UnreadQueue, true,
			"the read of the merge queue failed: window GraphQL INTERNAL: "+windowInternalStored)
		if facts := windowOpenFactsOf(t, r, number); facts.Queued || facts.GitHubReadiness != nil || facts.Draft != nil {
			t.Fatalf("#%d before the retained read = %+v; want no queue place, review observation or draft answer", number, facts)
		}

		// A complete queue read would clear the mark before reading the retained pull requests.
		// Read the retained set directly to isolate the unread-queue arm.
		repo, err := settingRepo("acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.readRetained(ctx, repo, nil, &windowPassCost{}); err != nil {
			t.Fatal(err)
		}
		fake.mu.Lock()
		reads := fake.initialReads[number]
		fake.mu.Unlock()
		if facts := windowOpenFactsOf(t, r, number); reads != 1 || facts.Draft == nil || !*facts.Draft {
			t.Errorf("retained reads %d, facts %+v; want one read that records #%d as a draft", reads, facts, number)
		}

		fake.mu.Lock()
		fake.queueRefused = false
		fake.mu.Unlock()
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
		requireWindowUnread(t, r, number, mergewindow.UnreadQueue, false, "")
		fake.mu.Lock()
		reads = fake.initialReads[number]
		fake.mu.Unlock()
		if reads != 1 {
			t.Errorf("the clean queue read fetched #%d again, got %d total reads, want one", number, reads)
		}
	})
}
