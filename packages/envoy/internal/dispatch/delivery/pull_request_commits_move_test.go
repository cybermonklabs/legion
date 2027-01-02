package delivery

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type lifetimeWrites struct{ build, record, end string }

var (
	newerLifetimeWrites = lifetimeWrites{build: "the new build", record: recordFormerHead, end: endHeadLifetime}
	olderLifetimeWrites = lifetimeWrites{build: "the older build", record: `
	insert into pull_request_former_heads (repo, number, head_sha, event_at)
	select h.repo, h.number, $3, $4::timestamptz from pull_request_heads h
	where h.repo = $1 and h.number = $2 and h.state = 'open'
		and (greatest(h.closed_at, h.opened_at) is null or $4::timestamptz > greatest(h.closed_at, h.opened_at))
	on conflict (repo, number, head_sha) do update
		set event_at = greatest(pull_request_former_heads.event_at, excluded.event_at)`, end: `
	with bounds as (
		update pull_request_heads h set
			closed_at = case when $3::text <> 'open'
				then greatest(coalesce(h.closed_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.closed_at end,
			opened_at = case when $4::boolean
				then greatest(coalesce(h.opened_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.opened_at end,
			reopen_event_at = case when $4::boolean
				then greatest(h.reopen_event_at, $5::timestamptz)
				else h.reopen_event_at end
		where h.repo = $1 and h.number = $2
			and (h.state <> 'merged' or $3::text = 'merged')
		returning greatest(h.closed_at, h.opened_at) as cutoff
	)
	delete from pull_request_former_heads f using bounds
	where lower(f.repo) = any(check_states_repo_spellings($1)) and f.number = $2
		and $3::text <> 'merged'
		and bounds.cutoff is not null and (f.event_at is null or f.event_at <= bounds.cutoff)`}
)

type pullOfTwoBuilds struct {
	*testing.T
	ctx    context.Context
	pool   *store.Pool
	repo   string
	number int
}

func pushDay(day int) time.Time { return time.Date(2027, 1, day, 0, 0, 0, 0, time.UTC) }

func (p *pullOfTwoBuilds) exec(what, sql string, arguments ...any) {
	p.Helper()
	if _, err := p.pool.Exec(p.ctx, sql, arguments...); err != nil {
		p.Fatalf("%s: %v", what, err)
	}
}

func (p *pullOfTwoBuilds) lines(what, sql string, arguments ...any) []string {
	p.Helper()
	rows, err := p.pool.Query(p.ctx, sql, arguments...)
	if err != nil {
		p.Fatalf("read %s: %v", what, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		p.Fatalf("read %s: %v", what, err)
	}
	return lines
}

func (p *pullOfTwoBuilds) store(repo string) {
	p.Helper()
	p.exec("store the pull request", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at)
		values ($1, $2, 'now', 'branch', 'main', 'open', 'A change', 'https://github.com/' || $1 || '/pull/' || $2::int, $3)`, repo, p.number, pushDay(1))
}

func (p *pullOfTwoBuilds) leaves(by lifetimeWrites, head string, day int) {
	p.Helper()
	p.exec(by.build+" stores a replaced commit", by.record, p.repo, p.number, head, pushDay(day))
}

func (p *pullOfTwoBuilds) turns(by lifetimeWrites, state string, day int) {
	p.Helper()
	p.exec("the head row gets its state", `update pull_request_heads set state = $3, event_at = $4 where repo = $1 and number = $2`, p.repo, p.number, state, pushDay(day))
	p.exec(by.build+" ends the open time", by.end, p.repo, p.number, state, state == "open", pushDay(day))
}

func (p *pullOfTwoBuilds) want(after string, want ...string) {
	p.Helper()
	item := p.lines("the commits of the item", `
		select distinct head_sha || '@' || to_char(left_event_at at time zone 'UTC', 'DD')
		from pull_request_item_heads where repo = lower($1) and number = $2 and left_at is not null order by 1`, p.repo, p.number)
	former := p.lines("the older build's table", `
		select head_sha || '@' || to_char(event_at at time zone 'UTC', 'DD') from pull_request_former_heads where repo = $1 and number = $2 order by 1`, p.repo, p.number)
	if !slices.Equal(item, want) || !slices.Equal(former, want) {
		p.Errorf("after %s, the replaced commits are %q in the item and %q in the older build's table, want %q", after, item, former, want)
	}
	if apart := p.lines("what the two places say", `select a::text from pull_request_former_heads_apart() a where a.number = $1`, p.number); len(apart) != 0 {
		p.Errorf("after %s the two places disagree about %q", after, apart)
	}
}

func (p *pullOfTwoBuilds) commits() []string {
	p.Helper()
	return p.lines("every commit", `select distinct head_sha from pull_request_item_heads where number = $1 order by 1`, p.number)
}

func TestBothBuildsShareTheEarlierCommitsOfAPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	builds := []lifetimeWrites{olderLifetimeWrites, newerLifetimeWrites}
	number := 0
	run := func(name string, share func(p *pullOfTwoBuilds)) {
		number++
		p := &pullOfTwoBuilds{ctx: ctx, pool: pool, repo: "acme/widgets", number: number}
		t.Run(name, func(t *testing.T) {
			p.T = t
			p.store(p.repo)
			share(p)
		})
	}
	for i, first := range builds {
		second := builds[1-i]
		run(fmt.Sprintf("%s stores a commit and %s its later event", first.build, second.build), func(p *pullOfTwoBuilds) {
			const firstLeft = `select distinct left_at::text from pull_request_item_heads where number = $1 and left_at is not null
				union select left_at::text from pull_request_former_heads where number = $1`
			p.leaves(first, "a1", 2)
			p.want("the first event", "a1@02")
			before := p.lines("when the commit was left", firstLeft, p.number)
			p.leaves(second, "a1", 3)
			p.want("the later event", "a1@03")
			if after := p.lines("when the commit was left", firstLeft, p.number); len(before) != 1 || !slices.Equal(before, after) {
				p.Errorf("the commit was left at %q, and after the later event at %q, want one and the same time", before, after)
			}
			p.leaves(first, "a1", 2)
			p.want("the first event again", "a1@03")
		})
		run(first.build+" closes the pull request and opens it again", func(p *pullOfTwoBuilds) {
			p.leaves(first, "a1", 2)
			p.leaves(second, "a2", 3)
			p.turns(first, "closed", 4)
			p.want("the close")
			p.turns(first, "open", 5)
			p.want("the new opening")
			p.leaves(second, "a1", 3)
			p.want("a push from before the close")
			p.leaves(second, "a2", 6)
			p.want("a push of the new open time", "a2@06")
			if got := p.commits(); !slices.Equal(got, []string{"a1", "a2"}) {
				p.Errorf("the rows of the commits are %q, want a1 and a2", got)
			}
		})
		run(first.build+" opens the pull request again and nobody saw the close", func(p *pullOfTwoBuilds) {
			p.leaves(first, "a1", 2)
			p.leaves(second, "a2", 6)
			p.exec(first.build+" ends the open time", first.end, p.repo, p.number, "open", true, pushDay(5))
			p.want("the new opening", "a2@06")
		})
		run(first.build+" merges the pull request", func(p *pullOfTwoBuilds) {
			p.leaves(first, "a1", 2)
			p.leaves(second, "a2", 3)
			p.turns(first, "merged", 4)
			p.want("the merge", "a1@02", "a2@03")
		})
	}
	run("the repository gets another name and the head row goes", func(p *pullOfTwoBuilds) {
		p.leaves(olderLifetimeWrites, "a1", 2)
		p.leaves(newerLifetimeWrites, "a2", 3)
		p.exec("rename the repository", `update pull_request_heads set repo = 'acme/gadgets' where repo = $1 and number = $2`, p.repo, p.number)
		p.want("the rename, under the old name")
		p.repo = "acme/gadgets"
		p.want("the rename", "a1@02", "a2@03")
		p.exec("delete the head row", `delete from pull_request_heads where repo = $1 and number = $2`, p.repo, p.number)
		p.want("the deletion")
		if got := p.commits(); !slices.Equal(got, []string{"a1", "a2"}) {
			p.Errorf("the rows of the commits are %q, want a1 and a2", got)
		}
	})
	run("two names of one repository become one", func(p *pullOfTwoBuilds) {
		p.leaves(olderLifetimeWrites, "a0", 2)
		p.leaves(newerLifetimeWrites, "a1", 3)
		p.leaves(newerLifetimeWrites, "a2", 4)
		was := p.repo
		p.repo = "acme/gizmos"
		p.store(p.repo)
		p.leaves(newerLifetimeWrites, "a1", 5)
		p.exec("open the surviving name", `update pull_request_heads set opened_at = $3 where repo = $1 and number = $2`, p.repo, p.number, pushDay(2))
		p.exec("join the two names", `select check_states_rekey_former_heads($1, $2, $3)`, was, p.repo, p.number)
		p.want("the two names became one", "a1@05", "a2@04")
		p.exec("delete the old name", `delete from pull_request_heads where repo = $1 and number = $2`, was, p.number)
		p.want("the old name went", "a1@05", "a2@04")
		p.repo = was
		p.want("the old name went, under that name")
	})
	run("a replaced commit gets a second row", func(p *pullOfTwoBuilds) {
		p.leaves(newerLifetimeWrites, "a1", 2)
		p.exec("store the commit with its branch", `insert into pull_request_item_heads (repo, number, head_sha, head_ref) values ($1, $2, 'a1', 'renamed')`, p.repo, p.number)
		if got := p.lines("the rows of the commit", `select head_ref || '@' || to_char(left_event_at at time zone 'UTC', 'DD') from pull_request_item_heads where number = $1 order by 1`, p.number); !slices.Equal(got, []string{"@02", "renamed@02"}) {
			p.Errorf("the rows of the commit say %q, want the same time in both", got)
		}
	})
}
