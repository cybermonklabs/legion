package telemetry_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// reviewRoundsMigration is the migration that makes events.review_rounds.
const reviewRoundsMigration = "schema/20261222150032_review_rounds.up.sql"

// reviewBodyCap is the runes of a review's body the GitHub lane keeps (contracts'
// maxEnvelopeBodyRunes, 48 Ki).
const reviewBodyCap = 48 << 10

// The heads of the review fixture: the commits GitHub took each review at, and the pull request's
// head when each was delivered.
var (
	headA  = strings.Repeat("a", 40)
	headB  = strings.Repeat("b", 40)
	headC  = strings.Repeat("c", 40)
	prHead = strings.Repeat("d", 40)
)

// reviewOf is GitHub's pull_request_review delivery of acme/widgets#<number> under the delivery id
// delivery, delivered at when: review id, with action (submitted, edited, dismissed), its state,
// author, body, the commit GitHub took it at, and its submitted_at.
func (f *timelineFixture) reviewOf(delivery, when string, number, id int, action, state, author, body, commit, submitted string) {
	f.t.Helper()
	f.githubAs("pull_request_review", delivery, when, map[string]any{"action": action,
		"review": map[string]any{"id": id, "state": state, "submitted_at": submitted, "commit_id": commit, "body": body,
			"user": map[string]any{"login": author}, "html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d#pullrequestreview-%d", number, id)},
		"pull_request": map[string]any{"number": number, "head": map[string]any{"sha": prHead}},
		"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": author}})
}

// legionFooter is a Legion reviewer's footer naming its session, phase, head and entry.
func legionFooter(session, head string, entry int) string {
	return fmt.Sprintf(`<!-- legion: {"session":%q,"phase":"review","head":%q,"entry":"%d"} -->`, session, head, entry)
}

func reviewRoundsFixture(t *testing.T) (f *timelineFixture, bodies map[int]string) {
	f = newTimelineFixture(t)
	f.event = 80000
	d := func(hm string) string { return "2026-12-10T" + hm + ":00Z" }
	f.dispatch("TL-1", "issue.pull_request_attribution_changed", d("12:00"), daemon, map[string]any{"repo": "acme/widgets", "number": 7, "from": "", "to": "TL-1"})
	f.dispatch("TL-1", "issue.pull_request_attribution_changed", d("12:00"), daemon, map[string]any{"repo": "acme/widgets", "number": 8, "from": "", "to": "TL-1"})
	f.dispatch("TL-2", "issue.pull_request_attribution_changed", d("12:10"), daemon, map[string]any{"repo": "acme/widgets", "number": 8, "from": "TL-1", "to": "TL-2"})

	bodies = map[int]string{
		601: "The parser misses the empty file. The last round said:\n\n> " + legionFooter("ses_quoted", headC, 2) +
			"\n\n" + legionFooter("ses_rev", headA, 3),
		602: strings.Repeat("A finding. ", reviewBodyCap/10) + "\n\n" + legionFooter("ses_rev2", headB, 4),
		600: "Approved.",
	}
	f.reviewOf("d-601", d("12:35"), 7, 601, "submitted", "commented", "legion-reviewer[bot]", bodies[601], headA, d("12:35"))
	f.reviewOf("d-601-edit", d("12:40"), 7, 601, "edited", "commented", "legion-reviewer[bot]", "Edited.", headA, d("12:35"))
	f.reviewOf("d-602", d("12:44"), 7, 602, "submitted", "changes_requested", "legion-reviewer[bot]", bodies[602], headB, d("12:44"))
	f.reviewOf("d-602-dismissed", d("13:00"), 7, 602, "dismissed", "dismissed", "legion-reviewer[bot]", bodies[602], headB, d("12:44"))
	f.reviewOf("d-600", d("13:30"), 7, 600, "submitted", "approved", "octo", bodies[600], headC, d("13:30"))
	f.reviewOf("d-699-dismissed", d("13:05"), 7, 699, "dismissed", "dismissed", "legion-reviewer[bot]", "", headB, d("11:00"))
	f.githubAs("issue_comment", "d-comment", d("13:10"), map[string]any{"action": "created",
		"issue":      map[string]any{"number": 7, "title": "t", "pull_request": map[string]any{"url": "https://api.github.com/repos/acme/widgets/pulls/7"}},
		"comment":    map[string]any{"id": 9101, "body": "APPROVE at " + headC, "user": map[string]any{"login": "legion-reviewer[bot]"}},
		"repository": map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "legion-reviewer[bot]"}})
	f.reviewOf("d-604", d("12:50"), 8, 604, "submitted", "approved", "legion-reviewer[bot]", "Fine.", headA, d("12:50"))
	f.reviewOf("d-605", d("12:55"), 9, 605, "submitted", "commented", "legion-reviewer[bot]", "Nit.", headA, d("12:55"))
	return f, bodies
}

// reviewRoundsStore is store, migrated, holding reviewRoundsFixture, and a second delivery of review
// 600 (13:31, under another delivery id) sent after it, so the reader inserts it in a block of its
// own; with no merge of events.pull_request_reviews, the two deliveries stay two rows of the table,
// and the view alone folds them. Each test starts on a fresh database, so the merges stay stopped.
func reviewRoundsStore(t *testing.T, store *telemetrytest.Store) (*telemetrytest.Store, map[int]string) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM STOP MERGES events.pull_request_reviews"); err != nil {
		t.Fatal(err)
	}
	f, bodies := reviewRoundsFixture(t)
	f.send(store)
	copied := newTimelineFixture(t)
	copied.reviewOf("d-600-copy", "2026-12-10T13:31:00Z", 7, 600, "submitted", "approved", "octo", bodies[600], headC, "2026-12-10T13:30:00Z")
	copied.send(store)
	return store, bodies
}

const roundsQuery = "SELECT round, repo, number, review_id, reviewer, state, head, pr_head, formatDateTime(submitted_at, '%H:%i'), " +
	"formatDateTime(dismissed_at, '%H:%i'), footer_state, session, phase, footer_head, entry, body_truncated, lengthUTF8(body) " +
	"FROM events.review_rounds WHERE project = 'TL' AND issue_key = '%s' ORDER BY round"

// Each review GitHub took on a pull request credited to an issue is one of its review rounds, in
// order of submission, with its reviewer, state, the commit GitHub took it at, its dismissal, and
// what its Legion footer names where the stored body holds it (reviewRoundsFixture). TL-1 has
// three rounds: 601 with its footer read, 602 with its footer cut off by the GitHub lane's cap and
// dismissed, and 600, two deliveries of one review, last though its id is the smallest. TL-2 has
// 604, from the pull request moved to it; #9's review is no issue's. Nothing GitHub did not take
// as a review is a round: no dismissal of a review the store holds no submission of, no edit and no
// comment. Each rule's control is the view made again with it broken, which gives a different
// answer: the dismissal-only review counted, the two deliveries of 600 counted apart, the rounds
// ordered by review id, and a cut footer read as none.
func TestTheReviewRoundsOfAnIssue(t *testing.T) {
	store, bodies := reviewRoundsStore(t, migratedStore(t))
	runes := func(id int) int { return utf8.RuneCountInString(bodies[id]) }
	if runes(602) <= reviewBodyCap {
		t.Fatalf("review 602's body is %d runes, want more than the GitHub lane's cap of %d on a review's body", runes(602), reviewBodyCap)
	}
	want := strings.Join([]string{
		fmt.Sprintf("1\tacme/widgets\t7\t601\tlegion-reviewer[bot]\tcommented\t%s\t%s\t12:35\t\\N\tread\tses_rev\treview\t%s\t3\t0\t%d", headA, prHead, headA, runes(601)),
		fmt.Sprintf("2\tacme/widgets\t7\t602\tlegion-reviewer[bot]\tchanges_requested\t%s\t%s\t12:44\t13:00\tcut\t\t\t\t0\t1\t%d", headB, prHead, reviewBodyCap),
		fmt.Sprintf("3\tacme/widgets\t7\t600\tocto\tapproved\t%s\t%s\t13:30\t\\N\tnone\t\t\t\t0\t0\t%d", headC, prHead, runes(600)),
	}, "\n")
	if got := timelineRows(t, store, on(roundsQuery, "TL-1")); got != want {
		t.Errorf("events.review_rounds of TL-1:\n got %s\nwant %s", got, want)
	}
	wantTL2 := fmt.Sprintf("1\tacme/widgets\t8\t604\tlegion-reviewer[bot]\tapproved\t%s\t%s\t12:50\t\\N\tnone\t\t\t\t0\t0\t5", headA, prHead)
	if got := timelineRows(t, store, on(roundsQuery, "TL-2")); got != wantTL2 {
		t.Errorf("events.review_rounds of TL-2:\n got %s\nwant %s", got, wantTL2)
	}
	if got := timelineRows(t, store, "SELECT count() FROM events.review_rounds WHERE review_id IN (605, 699, 9101)"); got != "0" {
		t.Errorf("events.review_rounds holds %s rows of the uncredited pull request's review, the dismissal-only review or the comment, want none", got)
	}
	// The control of the fold: both deliveries of review 600 reached the table as rows of their own.
	if got := timelineRows(t, store, "SELECT count() FROM events.pull_request_reviews WHERE review_id = 600"); got != "2" {
		t.Errorf("events.pull_request_reviews holds %s rows of review 600, want its two deliveries' rows unmerged", got)
	}

	for _, control := range []struct {
		what         string
		replacements []string
	}{
		{"counts a review with no submission", []string{"        HAVING countIf(r.action = 'submitted') > 0\n", ""}},
		{"counts each delivery of a review apart", []string{"GROUP BY project, issue_key, repo, number, review_id\n", "GROUP BY project, issue_key, repo, number, review_id, r.fact_key\n"}},
		{"orders the rounds by review id", []string{"arraySort(x -> (x.8, x.3)", "arraySort(x -> (x.3, x.8)"}},
		{"reads a cut footer as none", []string{"multiIf(v.12 != '', 'read', v.11 = 1, 'cut', 'none')", "multiIf(v.12 != '', 'read', 'none')"}},
	} {
		restore := changedReviewView(t, store, "review_rounds", control.replacements...)
		if got := timelineRows(t, store, on(roundsQuery, "TL-1")); got == want {
			t.Errorf("control: events.review_rounds that %s still gives TL-1's rounds", control.what)
		}
		restore()
	}
}

// One issue's review rounds read its own pull requests' reviews from the narrow table: on a store
// of 200,000 other review deliveries of 20,000 pull requests, the read of TL-1 as
// legion_dispatch_reader answers within its limits and reads under a tenth of the bytes of the same
// join over events.github_deliveries (its control), which a view of the raw deliveries would read.
// ClickHouse filters the table by the join's keys as it reads: it reads the repository column of
// every row, a byte a review, and the other columns only of the issue's own pull requests.
// The store runs on 2 GiB, with a room of 512 MiB in /dev/shm
// (//bazel/clickhouse:server_volume_timeline): the fill, one insert into events.github_deliveries,
// went past the 819 MiB cap of a 1 GiB server in CI (run 51155846925), and ClickHouse refuses it
// where 361 MiB are not free.
func TestOneIssuesReviewRoundsReadItsOwnPullRequests(t *testing.T) {
	store, _ := reviewRoundsStore(t, migratedStoreWith(t, telemetrytest.EnvOptions()))
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), `INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, project_key, written_at)
SELECT concat('github.r', toString(number)), toString(number), '', concat('example/proofs-', toString(number % 50)), 'review', 'submitted',
    1 + intDiv(number, 50) % 400, toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalSecond(number),
    concat('{"review_id":"', toString(100000 + number), '","author":"legion-reviewer[bot]","state":"commented","submitted_at":"2026-11-02T00:00:00Z","body":"', repeat('review text ', 50), '"}'),
    '', '', now64(3)
FROM numbers(200000)`); err != nil {
		t.Fatalf("fill the store: %v", err)
	}
	if got := count(t, store, "SELECT count() FROM events.pull_request_reviews"); got < 200_000 {
		t.Fatalf("events.pull_request_reviews holds %d rows, want the fill's 200,000 and more", got)
	}
	const query = "SELECT * FROM events.review_rounds WHERE project = 'TL' AND issue_key = 'TL-1'"
	pruned := timedRead(t, store, telemetrytest.DispatchReader, query)
	t.Logf("events.review_rounds of TL-1: median %d ms, %d rows and %d bytes read", pruned.median, pruned.rows, pruned.bytes)
	raw := timedRead(t, store, telemetrytest.Admin, "SELECT d.* FROM events.github_deliveries AS d "+
		"INNER JOIN events.pull_request_credits AS c ON c.repo = d.repository AND c.number = d.number WHERE c.project = 'TL' AND c.issue_key = 'TL-1'")
	t.Logf("control: TL-1's pull requests from events.github_deliveries: median %d ms, %d rows and %d bytes read", raw.median, raw.rows, raw.bytes)
	if pruned.bytes*10 >= raw.bytes {
		t.Errorf("events.review_rounds of TL-1 read %d bytes, the join over the raw deliveries %d: want under a tenth", pruned.bytes, raw.bytes)
	}
}

// legion_reader reads the review rounds only through events.review_rounds_public, which keeps a
// project marked public and keeps out one that is not, and keeps out every review until Dispatch's
// first snapshot and a review of a repository a private project names after it. In order: before
// TL is marked public it reads none of TL-1's rounds; once a stream event marks TL public, still
// none, as no snapshot says which repositories are private; once a snapshot names acme/widgets as
// public TL's alone, its three (the control, which shows the guard lets them through); and once a
// newer snapshot names acme/widgets as private PV's too, none again. legion_reader is refused the
// view and the table themselves.
func TestLegionReaderReadsTheReviewRoundsOfAPublicProjectAlone(t *testing.T) {
	store, _ := reviewRoundsStore(t, migratedStore(t))
	const rounds = "SELECT count() FROM events.review_rounds_public WHERE project = 'TL' AND issue_key = 'TL-1'"
	if got := store.Query(t, telemetrytest.Reader, rounds); got != "0" {
		t.Errorf("legion_reader reads %s review rounds of TL-1 before TL is marked public, want none", got)
	}
	for _, table := range []string{"review_rounds", "pull_request_reviews"} {
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events."+table); !eventstoreaccess.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", table, err)
		}
	}
	f := newTimelineFixture(t)
	f.event = 90000
	f.dispatch("", "project.access_changed", "2026-12-13T00:00:00Z", person, map[string]any{"visibility": "public"})
	f.send(store)
	if got := store.Query(t, telemetrytest.Reader, rounds); got != "0" {
		t.Errorf("legion_reader reads %s review rounds of TL-1 before any snapshot, want none", got)
	}
	snapshot := func(projects ...telemetry.Visibility) {
		t.Helper()
		if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), projects); err != nil {
			t.Fatal(err)
		}
	}
	snapshot(telemetry.Visibility{Project: "TL", EventID: 90001, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}})
	if got := store.Query(t, telemetrytest.Reader, rounds); got != "3" {
		t.Errorf("control: legion_reader reads %s review rounds of TL-1 once a snapshot names its repository public, want 3", got)
	}
	footers := newTimelineFixture(t)
	footers.dispatch("TL-1", "handoff.recorded", "2026-12-10T14:00:00Z",
		model.Actor{Kind: "session", ID: "legion-daemon:TL", Project: new("TL"), Proven: true},
		map[string]any{"handoff_id": "fixture-review-handoff", "phase": "review"})
	footers.reviewOf("fixture-review-a", "2026-12-10T14:01:00Z", 7, 701, "submitted", "commented", "fixture-reviewer",
		"Fixture review.\n\n"+legionFooter("ses_fixture_unproved", headA, 1), headA, "2026-12-10T14:01:00Z")
	footers.reviewOf("fixture-review-b", "2026-12-10T14:02:00Z", 7, 702, "submitted", "commented", "fixture-reviewer",
		"Fixture review.\n\n"+legionFooter("legion-daemon:TL", headA, 2), headA, "2026-12-10T14:02:00Z")
	commentFooters := map[string]string{}
	for i, event := range []string{"issue_comment", "pull_request_review_comment"} {
		for j, session := range []string{"ses_fixture_unproved", "legion-daemon:TL"} {
			delivery := fmt.Sprintf("fixture-comment-%d-%d", i, j)
			footer := legionFooter(session, headA, 3)
			footers.githubAs(event, delivery, "2026-12-10T14:03:00Z", map[string]any{
				"action":       "created",
				"issue":        map[string]any{"number": 7, "title": "Fixture issue"},
				"pull_request": map[string]any{"number": 7, "title": "Fixture change"},
				"comment":      map[string]any{"id": 9200 + 2*i + j, "body": "Fixture comment.\n\n" + footer, "user": map[string]any{"login": "fixture-reviewer"}},
				"repository":   map[string]any{"full_name": "acme/widgets"},
			})
			commentFooters[delivery] = "Fixture comment.\\n\\n"
			if j == 1 {
				commentFooters[delivery] += footer
			}
		}
	}
	footers.send(store)
	const attribution = `SELECT review_id, reviewer, session, entry, body FROM events.review_rounds_public
		WHERE project = 'TL' AND issue_key = 'TL-1' AND review_id IN (701, 702) ORDER BY review_id`
	if got, want := store.Query(t, telemetrytest.Reader, attribution),
		"701\tfixture-reviewer\t\t0\tFixture review.\\n\\n\n702\tfixture-reviewer\tlegion-daemon:TL\t2\tFixture review.\\n\\n"; got != want {
		t.Errorf("the public review attribution is %q, want %q", got, want)
	}
	const deliveries = `SELECT delivery_id, JSONExtractString(payload, 'body')
		FROM events.github_deliveries_public WHERE delivery_id IN ('fixture-review-a', 'fixture-review-b')
		ORDER BY delivery_id`
	if got, want := store.Query(t, telemetrytest.Reader, deliveries),
		"fixture-review-a\tFixture review.\\n\\n\nfixture-review-b\tFixture review.\\n\\n"+legionFooter("legion-daemon:TL", headA, 2); got != want {
		t.Errorf("the public review deliveries give %q, want %q", got, want)
	}
	for delivery, want := range commentFooters {
		query := "SELECT JSONExtractString(payload, 'body') FROM events.github_deliveries_public WHERE delivery_id = '" + delivery + "'"
		if got := store.Query(t, telemetrytest.Reader, query); got != want {
			t.Errorf("comment delivery %s gives %q, want %q", delivery, got, want)
		}
	}
	snapshot(telemetry.Visibility{Project: "TL", EventID: 90002, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
		telemetry.Visibility{Project: "PV", EventID: 90002, Visibility: "private", Repositories: []string{"acme/widgets"}})
	if got := store.Query(t, telemetrytest.Reader, rounds); got != "0" {
		t.Errorf("legion_reader reads %s review rounds of TL-1 once a private project names the repository, want none", got)
	}
}

// reviewDeliveriesFill is the agent's one-time fill of events.pull_request_reviews from the stored
// deliveries (REFERENCE.md, "Each issue's review rounds").
const reviewDeliveriesFill = "INSERT INTO events.pull_request_reviews (repository, number, review_id, action, fact_key, received_at, payload) " +
	"SELECT repository, number, toUInt64OrZero(JSONExtractString(payload, 'review_id')) AS review_id, action, fact_key, received_at, payload " +
	"FROM events.github_deliveries WHERE kind = 'review' AND action IN ('submitted', 'dismissed') AND number != 0 AND review_id != 0"

// A merge keeps each review's earliest delivery, whichever was inserted last. Review 602's dismissal
// is delivered at 13:00 and again at 14:00 (another delivery id, a later insert), review 600's
// submission at 13:30 and again at 13:31, and review 607's submission (on #9) at 1970-01-01
// 00:00:00.001 and then, in a later insert, at 1969-12-31 23:59:59.999, a time before the epoch,
// whose milliseconds are negative. Before the merge the table holds two rows of each; after
// OPTIMIZE ... FINAL it holds one, the earliest (13:00, 13:30, 1969-12-31 23:59:59.999), and
// events.review_rounds still gives 602's dismissal at 13:00. Each control is the table made again
// with one rule broken and filled by the agent's statement in two inserts. Without its version, the
// 13:00 dismissal in one insert and the 14:00 one in a later insert, its merge keeps the last
// inserted row, and the view then gives 14:00. With the version of the unsigned milliseconds,
// which wraps a negative count, the 1970 delivery in one insert and the 1969 one in a later insert,
// its merge keeps the 1970 delivery.
func TestAMergeKeepsTheEarliestDeliveryOfAReview(t *testing.T) {
	store, _ := reviewRoundsStore(t, migratedStore(t))
	for _, delivery := range []struct{ id, at string }{
		{"d-602-dismissed-again", "2026-12-10T14:00:00Z"},
		{"d-607-after-epoch", "1970-01-01T00:00:00.001Z"},
		{"d-607-before-epoch", "1969-12-31T23:59:59.999Z"},
	} {
		f := newTimelineFixture(t)
		if delivery.id == "d-602-dismissed-again" {
			f.reviewOf(delivery.id, delivery.at, 7, 602, "dismissed", "dismissed", "legion-reviewer[bot]", "Dismissed.", headB, "2026-12-10T12:44:00Z")
		} else {
			f.reviewOf(delivery.id, delivery.at, 9, 607, "submitted", "commented", "legion-reviewer[bot]", "Old.", headA, delivery.at)
		}
		f.send(store)
	}
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const kept = "SELECT review_id, action, count(), arrayStringConcat(arraySort(groupArray(toString(received_at))), ',') " +
		"FROM events.pull_request_reviews WHERE (review_id, action) IN ((600, 'submitted'), (602, 'dismissed'), (607, 'submitted')) " +
		"GROUP BY review_id, action ORDER BY review_id"
	const dismissed = "SELECT formatDateTime(dismissed_at, '%H:%i') FROM events.review_rounds WHERE project = 'TL' AND issue_key = 'TL-1' AND review_id = 602"
	const before = "600\tsubmitted\t2\t2026-12-10 13:30:00.000,2026-12-10 13:31:00.000\n" +
		"602\tdismissed\t2\t2026-12-10 13:00:00.000,2026-12-10 14:00:00.000\n" +
		"607\tsubmitted\t2\t1969-12-31 23:59:59.999,1970-01-01 00:00:00.001"
	if got := timelineRows(t, store, kept); got != before {
		t.Fatalf("events.pull_request_reviews before the merge:\n got %s\nwant %s", got, before)
	}
	exec("SYSTEM START MERGES events.pull_request_reviews")
	exec("OPTIMIZE TABLE events.pull_request_reviews FINAL")
	const after = "600\tsubmitted\t1\t2026-12-10 13:30:00.000\n602\tdismissed\t1\t2026-12-10 13:00:00.000\n607\tsubmitted\t1\t1969-12-31 23:59:59.999"
	if got := timelineRows(t, store, kept); got != after {
		t.Errorf("events.pull_request_reviews after OPTIMIZE FINAL:\n got %s\nwant %s", got, after)
	}
	if got := timelineRows(t, store, dismissed); got != "13:00" {
		t.Errorf("events.review_rounds gives review 602's dismissal at %q after the merge, want 13:00", got)
	}
	if got := timelineRows(t, store, "SELECT count() FROM events.review_rounds WHERE project = 'TL' AND issue_key = 'TL-1'"); got != "3" {
		t.Errorf("events.review_rounds gives TL-1 %s rounds after the merge, want 3", got)
	}

	// remade makes the table again with old replaced by new, fills it by the agent's statement with
	// each condition in its own insert, in order, merges it and answers what it keeps.
	table := reviewStatement(t, "CREATE TABLE IF NOT EXISTS events.pull_request_reviews (")
	remade := func(old, new string, conditions ...string) string {
		t.Helper()
		if !strings.Contains(table, old) {
			t.Fatalf("control: events.pull_request_reviews' statement holds no %q", old)
		}
		exec("DROP TABLE events.pull_request_reviews SYNC")
		exec(strings.Replace(table, old, new, 1))
		for _, condition := range conditions {
			exec(reviewDeliveriesFill + " AND " + condition)
		}
		exec("OPTIMIZE TABLE events.pull_request_reviews FINAL")
		return timelineRows(t, store, kept)
	}
	versionless := remade("ENGINE = ReplicatedReplacingMergeTree(version)\n", "ENGINE = ReplicatedReplacingMergeTree\n",
		"received_at < '2026-12-10 14:00:00'", "received_at >= '2026-12-10 14:00:00'")
	t.Logf("control: the versionless table keeps\n%s", versionless)
	if !strings.Contains(versionless, "602\tdismissed\t1\t") {
		t.Fatalf("control: the versionless table keeps %q after OPTIMIZE FINAL, want one row of review 602's dismissal", versionless)
	}
	if got := timelineRows(t, store, dismissed); got == "13:00" {
		t.Errorf("control: over a versionless table, events.review_rounds still gives review 602's dismissal at 13:00 after the merge")
	}
	unsigned := remade("bitNot(bitXor(reinterpretAsUInt64(toUnixTimestamp64Milli(received_at)), 9223372036854775808))",
		"bitNot(toUInt64(toUnixTimestamp64Milli(received_at)))",
		"received_at >= '1970-01-01 00:00:00'", "received_at < '1970-01-01 00:00:00'")
	t.Logf("control: the table of the unsigned version keeps\n%s", unsigned)
	if !strings.Contains(unsigned, "607\tsubmitted\t1\t") {
		t.Fatalf("control: the table of the unsigned version keeps %q after OPTIMIZE FINAL, want one row of review 607", unsigned)
	}
	if strings.Contains(unsigned, "607\tsubmitted\t1\t1969-12-31 23:59:59.999") {
		t.Errorf("control: the table of the unsigned version still keeps review 607's delivery before the epoch")
	}
}

// reviewStatement is the review rounds migration's statement that holds start.
func reviewStatement(t *testing.T, start string) string {
	t.Helper()
	text, err := telemetry.SchemaFiles.ReadFile(reviewRoundsMigration)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(statements, func(s string) bool { return strings.Contains(s, start) })
	if index < 0 {
		t.Fatalf("the review rounds migration holds no statement %q", start)
	}
	return statements[index]
}

// changedReviewView makes the review rounds migration's view again with each old text replaced by
// its new one, as the schema login; each replacement must change the text, so a control cannot
// pass because its rule moved. restore makes the view as the migration writes it.
func changedReviewView(t *testing.T, store *telemetrytest.Store, view string, replacements ...string) (restore func()) {
	t.Helper()
	original := reviewStatement(t, "CREATE OR REPLACE VIEW events."+view+"\n")
	changed := original
	for i := 0; i+1 < len(replacements); i += 2 {
		if !strings.Contains(changed, replacements[i]) {
			t.Fatalf("control: events.%s's statement holds no %q", view, replacements[i])
		}
		changed = strings.ReplaceAll(changed, replacements[i], replacements[i+1])
	}
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), changed); err != nil {
		t.Fatalf("control: make events.%s with %q: %v", view, replacements, err)
	}
	return func() {
		t.Helper()
		if err := schema.Exec(t.Context(), original); err != nil {
			t.Fatalf("restore events.%s: %v", view, err)
		}
	}
}
