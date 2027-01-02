package store

import (
	"cmp"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	pullFactsMoveVersion   = 20270102050000
	pullFactsSharedVersion = 20270102050012
	pullFactsDropVersion   = 20270102070000
)

const (
	factsRepo      = "Acme/Widgets"
	factsPresent   = "bbbb"
	factsEarlier   = "aaaa"
	factsPullIDs   = "7, 1"
	factsPresentAt = "'2027-01-02T00:00:00Z'"
	factsEarlierAt = "'2027-01-01T00:00:00Z'"
)

const seedFactsPull = `
	insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at, pull_repository_id, pull_request_id)
	values ($1, $2, $3, 'branch', 'main', $4, 'A change', 'https://github.com/' || $1 || '/pull/' || $2::int, $5, 7, 1)`

const factsOfAConfirmed = `cross_repository = %[1]t, verified_cross_repository = %[2]t, verified_pull_repository_id = %[3]d, verified_pull_request_id = 1,
	verified_repository_head_sha = 'bbbb', verified_repository_event_at = ` + factsPresentAt + `, verified_repository_received_at = now()`

const factsOfTheRow = `
	select format('%s; seen closed at %s; names %s',
		array_to_string(array[quote_nullable(verified_head_repository), verified_repository_head_sha, to_char(verified_repository_event_at at time zone 'UTC', 'DD'),
			verified_repository_pull_repository_id::text, verified_repository_pull_request_id::text], ' ', '-'),
		coalesce(closed_seen_head_sha, '-'),
		array_to_string(array[quote_nullable(named_issue_key), named_issue_head_sha, to_char(named_issue_event_at at time zone 'UTC', 'DD')], ' ', '-'))
	from pull_request_heads where repo = $1 and number = $2`

// requireTheOldPlacesAgree says that the window's facts and the claims hold what the row of each pull request holds.
func requireTheOldPlacesAgree(t *testing.T, db *Store, after string) {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `
		select format('%s#%s: the row %s / %s / %s, the window %s (confirmed %s) / %s, the claims %s / %s', h.repo, h.number,
			lower(h.verified_head_repository) <> lower(h.repo), h.closed_seen_head_sha, h.named_issue_key, f.cross_repository, f.verified_cross_repository, f.closed_head,
			not c.head_in_repo, c.body_issue_key)
		from pull_request_heads h
		left join pull_request_window_facts f on f.repo = lower(h.repo) and f.number = h.number
		left join merge_bot_pull_request_claims c on c.repo = h.repo and c.number = h.number
		where f.number is not null and ((lower(h.verified_head_repository) <> lower(h.repo)) is distinct from f.cross_repository or h.closed_seen_head_sha is distinct from f.closed_head)
			or (lower(h.verified_head_repository) <> lower(h.repo)) is distinct from f.verified_cross_repository
				and (f.verified_repository_head_sha, f.verified_repository_event_at, f.verified_pull_repository_id, f.verified_pull_request_id)
					= (h.head_sha, h.event_at, h.pull_repository_id, h.pull_request_id)
			or c.number is not null and ((lower(h.verified_head_repository) = lower(h.repo)) is distinct from c.head_in_repo
				or (h.named_issue_key, h.named_issue_head_sha, h.named_issue_event_at) is distinct from (c.body_issue_key, c.head_sha, c.updated_at))`)
	if err != nil {
		t.Fatal(err)
	}
	apart, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, pull := range apart {
		t.Errorf("after %s the places differ: %s", after, pull)
	}
}

func TestTheFactsOfAPullRequestMoveToItsRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, pullFactsMoveVersion))
	const former = "Acme/Earlier"
	moves := []struct{ name, row, window, claim, want, repo string }{
		{
			name:   "the row knows the fork, and both others say ours",
			row:    "'fork/w', 'bbbb', " + factsPresentAt + ", " + factsPullIDs,
			window: "cross_repository = false",
			claim:  "head_in_repo = true",
			want:   `'fork/w' bbbb 02 7 1; seen closed at -; names '' bbbb 02`,
		},
		{
			name:  "the claims say ours, with GitHub's ids",
			claim: "head_in_repo = true, verified_pull_repository_id = 7, verified_pull_request_id = 1",
			want:  `'Acme/Widgets' bbbb 02 7 1; seen closed at -; names '' bbbb 02`,
		},
		{
			name:   "the window says a fork, with GitHub's ids, and ours without them",
			window: fmt.Sprintf(factsOfAConfirmed, false, true, 7),
			want:   `'' bbbb 02 - -; seen closed at -; names NULL - -`,
		},
		{
			name:  "the row says ours without GitHub's ids, and the claims have them",
			row:   "'Acme/Widgets', 'bbbb', " + factsPresentAt + ", null, null",
			claim: "head_in_repo = true, verified_pull_repository_id = 7, verified_pull_request_id = 1",
			want:  `'Acme/Widgets' bbbb 02 7 1; seen closed at -; names '' bbbb 02`,
		},
		{
			name:   "the row says ours without GitHub's ids, and the window has them",
			row:    "'Acme/Widgets', 'bbbb', " + factsPresentAt + ", null, null",
			window: fmt.Sprintf(factsOfAConfirmed, false, false, 7),
			want:   `'Acme/Widgets' bbbb 02 7 1; seen closed at -; names NULL - -`,
		},
		{
			name:   "the row says ours, and the window a fork, both with GitHub's ids",
			row:    "'Acme/Widgets', 'bbbb', " + factsPresentAt + ", " + factsPullIDs,
			window: fmt.Sprintf(factsOfAConfirmed, true, true, 7),
			want:   `'' bbbb 02 - -; seen closed at -; names NULL - -`,
		},
		{
			name:   "the row says ours, and the window a fork, with the ids of another pull request",
			row:    "'Acme/Widgets', 'bbbb', " + factsPresentAt + ", " + factsPullIDs,
			window: fmt.Sprintf(factsOfAConfirmed, true, true, 8),
			want:   `'Acme/Widgets' bbbb 02 7 1; seen closed at -; names NULL - -`,
		},
		{
			name:   "the row and the claims say ours, and the window a fork, all with GitHub's ids",
			row:    "'Acme/Widgets', 'bbbb', " + factsPresentAt + ", " + factsPullIDs,
			window: fmt.Sprintf(factsOfAConfirmed, true, true, 7),
			claim:  "head_in_repo = true, verified_pull_repository_id = 7, verified_pull_request_id = 1",
			want:   `'' bbbb 02 - -; seen closed at -; names '' bbbb 02`,
		},
		{
			name:   "the row has a former name of the repository and says ours, and the window a fork, both with GitHub's ids",
			repo:   former,
			row:    "'Acme/Earlier', 'bbbb', " + factsPresentAt + ", " + factsPullIDs,
			window: fmt.Sprintf(factsOfAConfirmed, true, true, 7),
			want:   `'' bbbb 02 - -; seen closed at -; names NULL - -`,
		},
		{
			name:   "the row has the name of the fork without GitHub's ids, and the window has them",
			row:    "'fork/w', 'bbbb', " + factsPresentAt + ", null, null",
			window: fmt.Sprintf(factsOfAConfirmed, true, true, 7),
			want:   `'fork/w' bbbb 02 7 1; seen closed at -; names NULL - -`,
		},
		{
			name:   "the row knows an earlier commit, and the window the present one",
			row:    "'Acme/Widgets', 'aaaa', " + factsEarlierAt + ", " + factsPullIDs,
			window: "cross_repository = true",
			want:   `'' bbbb 02 - -; seen closed at -; names NULL - -`,
		},
		{
			name:   "only the window knows, and only an earlier commit",
			window: "cross_repository = true, head_sha = 'aaaa', event_at = " + factsEarlierAt,
			want:   `'' aaaa 01 - -; seen closed at -; names NULL - -`,
		},
		{
			name:   "the window saw it closed, and the text names no issue",
			window: "cross_repository = false, closed_head = 'bbbb'",
			claim:  "head_in_repo = true",
			want:   `'Acme/Widgets' bbbb 02 - -; seen closed at bbbb; names '' bbbb 02`,
		},
		{
			name:  "the text of an earlier commit names an issue",
			claim: "head_in_repo = false, body_issue_key = 'MOVE-1', head_sha = 'aaaa', updated_at = " + factsEarlierAt,
			want:  `'' aaaa 01 - -; seen closed at -; names 'MOVE-1' aaaa 01`,
		},
		{name: "nobody knows anything", want: `NULL - - - -; seen closed at -; names NULL - -`},
	}
	states := []string{"open", "merged"}
	number := func(move, state int) int { return 1 + move*len(states) + state }
	for i, move := range moves {
		for j, state := range states {
			n := number(i, j)
			execFixture(t, ctx, db, "store the row", seedFactsPull, cmp.Or(move.repo, factsRepo), n, factsPresent, state, strings.Trim(factsPresentAt, "'"))
			if move.row != "" {
				execFixture(t, ctx, db, "store what the row knows", `update pull_request_heads set (verified_head_repository, verified_repository_head_sha,
					verified_repository_event_at, verified_repository_pull_repository_id, verified_repository_pull_request_id) = (`+move.row+`) where number = $1`, n)
			}
			if move.window != "" {
				execFixture(t, ctx, db, "store the window's facts", `insert into pull_request_window_facts (repo, number, head_sha, event_at)
					values (lower($1), $2, $3, $4)`, factsRepo, n, factsPresent, strings.Trim(factsPresentAt, "'"))
				execFixture(t, ctx, db, "store what the window knows", `update pull_request_window_facts set `+move.window+` where number = $1`, n)
			}
			if move.claim != "" {
				execFixture(t, ctx, db, "store the claim", `insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
					values ($1, $2, $3, $4, '', true)`, factsRepo, n, factsPresent, strings.Trim(factsPresentAt, "'"))
				execFixture(t, ctx, db, "store what the claim says", `update merge_bot_pull_request_claims set `+move.claim+` where number = $1`, n)
			}
		}
	}
	migrateThrough(t, db, migrationBefore(t, pullFactsDropVersion))
	for i, move := range moves {
		for j, state := range states {
			var got string
			if err := db.Pool.QueryRow(ctx, factsOfTheRow, cmp.Or(move.repo, factsRepo), number(i, j)).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != move.want {
				t.Errorf("%s (%s): the row holds\n%s\nwant\n%s", move.name, state, got, move.want)
			}
		}
	}
	execFixture(t, ctx, db, "write the window's rows that do not know the repository", `update pull_request_window_facts set updated_at = clock_timestamp() where cross_repository is null`)
	requireTheOldPlacesAgree(t, db, "the move and the next write")
}

const (
	olderClaim = `
	with written as (
		insert into merge_bot_pull_request_claims as claim (
			repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
			verified_pull_repository_id, verified_pull_request_id)
		select h.repo, h.number, h.head_sha, h.event_at, $3, $4,
			case when $8::bigint > 0 and $9::bigint > 0 then $8::bigint end,
			case when $8::bigint > 0 and $9::bigint > 0 then $9::bigint end
		from pull_request_heads h where h.repo = $1 and h.number = $2 and h.state = 'open'
			and h.head_sha = $5 and h.event_at is not distinct from $6::timestamptz
		on conflict (repo, number) do update set
			(head_sha, updated_at, body_issue_key, head_in_repo, verified_pull_repository_id, verified_pull_request_id) =
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo,
			 excluded.verified_pull_repository_id, excluded.verified_pull_request_id)
		where (claim.head_sha, claim.updated_at, claim.body_issue_key, claim.head_in_repo,
		       claim.verified_pull_repository_id, claim.verified_pull_request_id) is distinct from
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo,
			 excluded.verified_pull_repository_id, excluded.verified_pull_request_id)
		returning 1
	)
	select pg_notify($7, '') from written`
	olderWindowInsert = `insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3) on conflict do nothing`
	olderWindowEvent  = `
			with stamp as materialized (select clock_timestamp() as written_at)
			update pull_request_window_facts f
			set head_sha = case when $3 <> '' then $3 else f.head_sha end,
				draft = coalesce($4, f.draft),
				cross_repository = coalesce($5, f.cross_repository),
				stack_head = case when $6 then $3 else f.stack_head end,
				stack_base = case when $6 then $7 else f.stack_base end,
				stack_number = case when $6 then $8 else f.stack_number end,
				stack_base_ref = case when $6 then $9 else f.stack_base_ref end,
				event_at = greatest(f.event_at, $10),
				closed_head = case when $12 and $10::timestamptz is not null and (f.event_at is null or $10 > f.event_at)
					then null else f.closed_head end,
				updated_at = stamp.written_at,
				unread = array(select distinct u from unnest(f.unread || '{}'::text[]) u where not (u = any($11::text[])) order by u),
				unread_causes = (coalesce(f.unread_causes, '{}'::jsonb) - ('{}'::text[] || $11::text[]
					|| (case when $3 <> '' and $3 <> f.head_sha then $13::text[] else '{}'::text[] end)::text[])) || coalesce(null::jsonb, '{}'::jsonb)
			from stamp
			where f.repo = $1 and f.number = $2 and ($10::timestamptz is null or f.event_at is null or $10 >= f.event_at)`
	olderWindowObservation = `
		with observation as materialized (select coalesce($7::timestamptz, clock_timestamp()) as received_at)
		update pull_request_window_facts f
		set verified_repository_head_sha = $3, verified_pull_repository_id = $4, verified_pull_request_id = $5,
		    verified_repository_event_at = $6, verified_repository_received_at = observation.received_at,
		    verified_cross_repository = $8
		from observation where f.repo = $1 and f.number = $2
		    and case when f.verified_cross_repository is not null
		             and f.verified_cross_repository <> $8
		             and (f.verified_repository_head_sha, f.verified_pull_repository_id,
		                  f.verified_pull_request_id, f.verified_repository_event_at)
		                 is not distinct from ($3, $4, $5, $6)
		        then $8
		        else f.verified_repository_received_at is null
		          or (coalesce($6::timestamptz, '-infinity'), observation.received_at)
		             > (coalesce(f.verified_repository_event_at, '-infinity'), f.verified_repository_received_at)
		    end`
	olderWindowPass = `
		with stamp as materialized (select clock_timestamp() as written_at)
		update pull_request_window_facts
		set head_sha = $3, draft = $4, updated_at = stamp.written_at,
			event_at = greatest(event_at, $5),
			stack_head = case when $6 then stack_head else $3 end,
			stack_base = case when $6 then stack_base else $7 end,
			stack_number = case when $6 then stack_number else $8 end,
			stack_base_ref = case when $6 then stack_base_ref else $9 end,
			queue_request = case when $13 then nextval('merge_window_queue_requests') else queue_request end,
			cross_repository = coalesce($10, cross_repository),
			closed_head = case when $14 then null else $3 end,
			review_decision = case when $14 then $16 else review_decision end,
			review_decision_head = case when $14 then $3 else review_decision_head end,
			labels = coalesce($17::text[], labels),
			unread = array(select distinct u from unnest(unread || $11::text[]) u where not (u = any($12::text[])) order by u),
			unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ($11::text[] || $12::text[] || '{}'::text[])) || coalesce($15::jsonb, '{}'::jsonb)
		from stamp where repo = $1 and number = $2`
)

// headWriterNamesTheBranch is the rule of upsertHeadQuery for an answer with GitHub's ids, which both builds share.
const headWriterNamesTheBranch = `
	update pull_request_heads stored
	set verified_head_repository = $3, verified_repository_head_sha = stored.head_sha, verified_repository_event_at = stored.event_at,
		verified_repository_pull_repository_id = 7, verified_repository_pull_request_id = 1
	where stored.repo = $1 and stored.number = $2 and (stored.verified_head_repository is distinct from ''
		or (stored.head_sha, stored.event_at, 7::bigint, 1::bigint) is distinct from
			(stored.verified_repository_head_sha, stored.verified_repository_event_at,
			 stored.verified_repository_pull_repository_id, stored.verified_repository_pull_request_id))`

const (
	newClaim = `
	with written as (
		update pull_request_heads h
		set named_issue_key = $3, named_issue_head_sha = h.head_sha, named_issue_event_at = h.event_at
		where h.repo = $1 and h.number = $2 and h.state = 'open'
			and h.head_sha = $4 and h.event_at is not distinct from $5::timestamptz
			and (h.named_issue_key, h.named_issue_head_sha, h.named_issue_event_at) is distinct from ($3, h.head_sha, h.event_at)
		returning 1
	)
	select pg_notify($6, '') from written`
	newSight       = `update pull_request_heads h set closed_seen_head_sha = nullif($3, '') where lower(h.repo) = lower($1) and h.number = $2`
	newWindowEvent = `update pull_request_window_facts set head_sha = $3, event_at = greatest(event_at, $4), updated_at = clock_timestamp() where repo = lower($1) and number = $2`
)

// pullOfTwoBuilds is one pull request that the older and the newer build write on one database.
type pullOfTwoBuilds struct {
	*testing.T
	db     *Store
	number int
}

func factsDay(day int) time.Time { return time.Date(2027, 1, day, 0, 0, 0, 0, time.UTC) }

func (p pullOfTwoBuilds) write(what, sql string, arguments ...any) {
	p.Helper()
	execFixture(p.T, p.Context(), p.db, what, sql, append([]any{factsRepo, p.number}, arguments...)...)
}

func (p pullOfTwoBuilds) writeWindow(what, sql string, arguments ...any) {
	p.Helper()
	execFixture(p.T, p.Context(), p.db, what, sql, append([]any{strings.ToLower(factsRepo), p.number}, arguments...)...)
}

func (p pullOfTwoBuilds) store(head string, day int) {
	p.Helper()
	p.write("store the row", seedFactsPull, head, "open", factsDay(day))
}

func (p pullOfTwoBuilds) olderEvent(head string, day int, fork *bool, open bool) {
	p.Helper()
	p.writeWindow("the older build makes the window's row", olderWindowInsert, head)
	p.writeWindow("the older build writes an event", olderWindowEvent, head, nil, fork, false, "main", nil, nil, factsDay(day), []string{}, open, []string{})
	if fork != nil {
		p.writeWindow("the older build confirms the repository", olderWindowObservation, head, 7, 1, factsDay(day), nil, *fork)
	}
}

func (p pullOfTwoBuilds) olderPass(head string, day int, fork, open bool) {
	p.Helper()
	p.writeWindow("the older build makes the window's row", olderWindowInsert, head)
	p.writeWindow("the older build writes what it read", olderWindowPass, head, false, factsDay(day), false, "main", nil, nil, fork, []string{}, []string{}, false, open,
		map[string]string{}, "NONE", []string{})
	p.writeWindow("the older build confirms the repository", olderWindowObservation, head, 7, 1, factsDay(day), nil, fork)
}

func (p pullOfTwoBuilds) olderClaims(issue, head string, day int, fork bool) {
	p.Helper()
	p.write("the older build writes the claim", olderClaim, issue, !fork, head, factsDay(day), "merge_window", 7, 1)
}

func (p pullOfTwoBuilds) newClaims(issue, head string, day int) {
	p.Helper()
	p.write("the new build writes the named issue", newClaim, issue, head, factsDay(day), "merge_window")
}

func (p pullOfTwoBuilds) newSees(sight, head string, day int) {
	p.Helper()
	p.write("the new build writes the sight", newSight, sight)
	p.write("the new build writes the window's facts", newWindowEvent, head, factsDay(day))
}

func (p pullOfTwoBuilds) want(after, facts string) {
	p.Helper()
	var got string
	if err := p.db.Pool.QueryRow(p.Context(), factsOfTheRow, factsRepo, p.number).Scan(&got); err != nil {
		p.Fatal(err)
	}
	if got != facts {
		p.Errorf("after %s the row holds\n%s\nwant\n%s", after, got, facts)
	}
	requireTheOldPlacesAgree(p.T, p.db, after)
}

func TestBothBuildsShareTheFactsOfAPullRequest(t *testing.T) {
	t.Parallel()
	for name, share := range map[string]func(p pullOfTwoBuilds){
		"the row comes with the name of a fork": func(p pullOfTwoBuilds) {
			p.olderEvent(factsPresent, 2, nil, true)
			p.write("store the row with its repository", `
				insert into pull_request_heads (repo, number, head_sha, state, event_at, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
					verified_repository_pull_repository_id, verified_repository_pull_request_id)
				values ($1, $2, 'bbbb', 'open', $3, 'fork/w', 'bbbb', $3, 7, 1)`, factsDay(2))
			p.want("the row came with the name", `'fork/w' bbbb 02 7 1; seen closed at -; names NULL - -`)
		},
		"the name of a fork comes after the row": func(p pullOfTwoBuilds) {
			p.olderEvent(factsPresent, 2, nil, true)
			p.store(factsPresent, 2)
			p.want("the row came without a name", `NULL - - - -; seen closed at -; names NULL - -`)
			p.write("name the branch's repository", headWriterNamesTheBranch, "fork/w")
			p.want("the name came", `'fork/w' bbbb 02 7 1; seen closed at -; names NULL - -`)
		},
		"the older build says fork before its name is known": func(p pullOfTwoBuilds) {
			p.store(factsPresent, 2)
			p.olderEvent(factsPresent, 2, new(true), true)
			p.want("the older build said that it is a fork", `'' bbbb 02 - -; seen closed at -; names NULL - -`)
			p.write("name the branch's repository", headWriterNamesTheBranch, "fork/w")
			p.want("the name came for the same event", `'fork/w' bbbb 02 7 1; seen closed at -; names NULL - -`)
		},
		"the older build confirms a fork where the row says ours": func(p pullOfTwoBuilds) {
			p.store(factsPresent, 2)
			p.write("name the branch's repository", headWriterNamesTheBranch, factsRepo)
			p.olderEvent(factsPresent, 2, new(true), true)
			p.want("the older build confirmed the fork", `'' bbbb 02 - -; seen closed at -; names NULL - -`)
		},
		"the older build brings GitHub's ids for a fork with a name": func(p pullOfTwoBuilds) {
			p.store(factsPresent, 2)
			p.write("name the fork without GitHub's ids", `update pull_request_heads set (verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
				= ('fork/w', head_sha, event_at) where repo = $1 and number = $2`)
			p.olderEvent(factsPresent, 2, new(true), true)
			p.want("the older build confirmed the fork", `'fork/w' bbbb 02 7 1; seen closed at -; names NULL - -`)
		},
		"the older build brings GitHub's ids": func(p pullOfTwoBuilds) {
			p.store(factsPresent, 2)
			p.write("say ours without GitHub's ids", `update pull_request_heads set (verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
				= (repo, head_sha, event_at) where repo = $1 and number = $2`)
			p.olderPass(factsPresent, 2, false, true)
			p.want("the older build confirmed the repository", `'Acme/Widgets' bbbb 02 7 1; seen closed at -; names NULL - -`)
		},
		"both write the issue that the text names": func(p pullOfTwoBuilds) {
			p.store(factsPresent, 2)
			p.olderClaims("MOVE-1", factsPresent, 2, false)
			p.want("the older build's claim", `'Acme/Widgets' bbbb 02 - -; seen closed at -; names 'MOVE-1' bbbb 02`)
			p.newClaims("MOVE-2", factsPresent, 2)
			p.want("the new build's claim", `'Acme/Widgets' bbbb 02 - -; seen closed at -; names 'MOVE-2' bbbb 02`)
			p.olderClaims("", factsPresent, 2, false)
			p.want("the older build's claim of no issue", `'Acme/Widgets' bbbb 02 - -; seen closed at -; names '' bbbb 02`)
		},
		"a claim waits until the repository is known": func(p pullOfTwoBuilds) {
			held := func(after, want string) {
				p.Helper()
				var claims string
				if err := p.db.Pool.QueryRow(p.Context(), `select coalesce(string_agg(format('%s in the repository: %s', body_issue_key, head_in_repo), ', '), 'none')
					from merge_bot_pull_request_claims where repo = $1 and number = $2`, factsRepo, p.number).Scan(&claims); err != nil || claims != want {
					p.Errorf("after %s the older build reads the claims %q, want %q: %v", after, claims, want, err)
				}
			}
			p.store(factsPresent, 2)
			p.newClaims("MOVE-1", factsPresent, 2)
			held("the new build's claim", "none")
			p.write("name the branch's repository", headWriterNamesTheBranch, "fork/w")
			held("the name came", "MOVE-1 in the repository: f")
			p.want("the name came", `'fork/w' bbbb 02 7 1; seen closed at -; names 'MOVE-1' bbbb 02`)
		},
		"each clears the sight that the other wrote": func(p pullOfTwoBuilds) {
			p.store(factsPresent, 2)
			p.olderPass(factsPresent, 2, false, false)
			p.want("the older build saw it closed", `'Acme/Widgets' bbbb 02 7 1; seen closed at bbbb; names NULL - -`)
			p.newSees("", factsPresent, 3)
			p.want("the new build saw it open", `'Acme/Widgets' bbbb 02 7 1; seen closed at -; names NULL - -`)
			p.newSees(factsPresent, factsPresent, 4)
			p.want("the new build saw it closed", `'Acme/Widgets' bbbb 02 7 1; seen closed at bbbb; names NULL - -`)
			p.olderEvent(factsPresent, 5, nil, true)
			p.want("the older build saw it open", `'Acme/Widgets' bbbb 02 7 1; seen closed at -; names NULL - -`)
		},
		"the older build sees it closed before the row exists": func(p pullOfTwoBuilds) {
			p.olderPass(factsPresent, 2, true, false)
			p.store(factsPresent, 2)
			p.write("name the branch's repository", headWriterNamesTheBranch, "fork/w")
			p.want("the row came", `'fork/w' bbbb 02 7 1; seen closed at bbbb; names NULL - -`)
		},
		"the row is renamed and deleted": func(p pullOfTwoBuilds) {
			p.store(factsPresent, 2)
			p.olderClaims("MOVE-1", factsPresent, 2, false)
			claims := func(after, repo string, want int) {
				p.Helper()
				var held int
				if err := p.db.Pool.QueryRow(p.Context(), `select count(*) from merge_bot_pull_request_claims where repo = $1 and number = $2 and body_issue_key = 'MOVE-1'`, repo, p.number).
					Scan(&held); err != nil || held != want {
					p.Errorf("after %s, %s holds %d claims, want %d: %v", after, repo, held, want, err)
				}
			}
			p.write("rename the repository", `update pull_request_heads set repo = 'Acme/Gadgets', verified_head_repository = 'Acme/Gadgets' where repo = $1 and number = $2`)
			claims("the rename", "Acme/Gadgets", 1)
			claims("the rename", factsRepo, 0)
			requireTheOldPlacesAgree(p.T, p.db, "the rename")
			execFixture(p.T, p.Context(), p.db, "delete the row", `delete from pull_request_heads where number = $1`, p.number)
			claims("the delete", "Acme/Gadgets", 0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			share(pullOfTwoBuilds{T: t, db: openMigratedTestStore(t, migrationBefore(t, pullFactsDropVersion)), number: 1})
		})
	}
}

func TestTheMoveTakesARowThatLeftItsFactsBehind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, pullFactsSharedVersion))
	execFixture(t, ctx, db, "store the row", seedFactsPull, factsRepo, 1, factsPresent, "closed", factsDay(2))
	execFixture(t, ctx, db, "store the window's sight", `insert into pull_request_window_facts (repo, number, head_sha, closed_head) values (lower($1), 1, $2, $2)`, factsRepo, factsPresent)
	execFixture(t, ctx, db, "copy the sight", `select copy_pull_request_facts(null)`)
	execFixture(t, ctx, db, "rename the row", `update pull_request_heads set repo = 'Acme/Gadgets' where number = 1`)
	migrateThrough(t, db, math.MaxInt)
	var got string
	if err := db.Pool.QueryRow(ctx, factsOfTheRow, "Acme/Gadgets", 1).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := `NULL - - - -; seen closed at bbbb; names NULL - -`; got != want {
		t.Errorf("the renamed row holds\n%s\nwant\n%s", got, want)
	}
}

func TestAnInsertOfTheFactsHoldsTheLockOfTheirHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, pullFactsDropVersion))
	const queueInsert = `insert into pull_request_window_facts (repo, number, head_sha, queued) values ($1, $2, $3, true)`
	for number, insert := range map[int]struct {
		name, sql    string
		stored, free bool
		rows         int
		fork, closed string
	}{
		1: {name: "the older build's insert", sql: olderWindowInsert, fork: "-", closed: "-"},
		2: {name: "the read of the merge queue", sql: queueInsert, free: true, fork: "-", closed: "-"},
		3: {name: "the older build's insert for a stored head", sql: olderWindowInsert, stored: true, free: true, fork: "true", closed: factsPresent},
		4: {name: "the read of the merge queue for a stored head", sql: queueInsert, stored: true, free: true, rows: 1, fork: "-", closed: factsPresent},
	} {
		if insert.stored {
			execFixture(t, ctx, db, "store the row", seedFactsPull, factsRepo, number, factsPresent, "closed", factsDay(2))
			execFixture(t, ctx, db, "name the fork and the sight", `update pull_request_heads set verified_head_repository = 'fork/w', verified_repository_head_sha = head_sha,
				verified_repository_event_at = event_at, closed_seen_head_sha = head_sha where number = $1`, number)
		}
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, insert.sql, strings.ToLower(factsRepo), number, factsPresent); err != nil {
			t.Fatalf("%s: %v", insert.name, err)
		}
		var free bool
		if err := db.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(`+PullRequestHeadLockKey+`) from (values ($2::bigint)) pr (number)`, factsRepo, number).Scan(&free); err != nil {
			t.Fatal(err)
		}
		if free != insert.free {
			t.Errorf("%s leaves the lock of the head free: %t, want %t", insert.name, free, insert.free)
		}
		var rows int
		if err := db.Pool.QueryRow(ctx, `select count(*) from (select from pull_request_heads where number = $1 for no key update skip locked) free`, number).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != insert.rows {
			t.Errorf("%s leaves %d rows of the head free, want %d", insert.name, rows, insert.rows)
		}
		var fork, closed string
		if err := tx.QueryRow(ctx, `select coalesce(cross_repository::text, '-'), coalesce(closed_head, '-') from pull_request_window_facts where number = $1`, number).Scan(&fork, &closed); err != nil {
			t.Fatal(err)
		}
		if fork != insert.fork || closed != insert.closed {
			t.Errorf("%s stores the fork %s and the sight %s, want %s and %s", insert.name, fork, closed, insert.fork, insert.closed)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
