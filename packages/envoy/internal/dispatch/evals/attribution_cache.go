package evals

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The attribution cache (dispatch://INFRA-2918, the naming at ten times the rate, which holds its
// figures; the architect's conditions,
// dispatch://INFRA-2918/comment/17575d24-37ac-440d-aede-e2674bb4df52): the walk of each pull
// request's candidates (delivery.Attributor.ResolvedCandidates) is most of a page's naming, and a
// page of job flips moves none of its inputs. So a page's reads of the delivery days keep each
// pull request's answer in delivery_attribution (migration 20261130071500) with a stamp of
// everything the walk read, and reuse it where the stamp stands:
//
//   - the statement: its stamp (ResolvedStamp), which holds the rename pairs and the rules;
//   - the pull request's inputs: the md5 of its row's url and six candidate sources, the columns
//     the statement reads of it;
//   - the external links its candidates can read (delivery.Attributor.PullRequestLinksSQL: a link
//     whose URL is the pull request's, or one of the GitHub issue URLs it cites), by issue, URL
//     and row version, as one md5: a link added, moved or deleted moves the candidates whatever
//     the issue rows hold;
//   - each issue the key sources name and each issue a matched link names, and each issue above
//     one up its parent chain, to the depth the walk reads (refs.IssueDepthCap and one more), by its
//     row version (xmin), '' for an issue no row holds: a candidate's project, its own repository
//     and every repository and parent it resolves through are columns of those rows, so a write of
//     any of them, by this release or the one before, moves a version, and an issue a source names
//     that is created, or a parent set above the chain's top, moves a stored '' or the top's
//     version;
//   - the default repository of the project of each of those issues, under `/` and the project's
//     key, '' for none: the walk holds a cited issue that names no repository of its own to its
//     project's default as it stands now before it chooses the first source
//     (delivery's attributionCitedHeld), so a move of that default moves the candidates.
//
// The published default repositories are not in the stamp: the candidates of every other source
// are the answer alone, which a reader holds to the defaults it reads by when it reads them
// (attributionListOf, counts).
// The pull request and issue rows stay the truth. resolvedCandidates is the only cache reader:
// it checks the stamp and walks a pull request again if its row is stale, missing or unreadable.
// The refresher reads stamps and walks cache misses in one read-only, repeatable-read snapshot.
// A stamp and its candidates must describe the same state, even if a hashed input changes and
// later returns to its old value. The refresher stores them after the snapshot ends. If the
// snapshot fails, it walks the misses without storing. A failed write costs the next page a walk.
// The narrowed eval read checks and walks in its existing snapshot and stores nothing.
// A row holds at most attributionCandidateBound candidates (delivery) and the issues its sources
// name and their chains, about 1 KiB at INFRA's rate. Each row goes with its pull request (on
// delete cascade), and each pull request has at most one cache row, so the table holds no more
// delivery_pull_requests.

// attributionCacheKey marks how a read uses the attribution cache.
type attributionCacheKey struct{}

type attributionCacheUse uint8

const (
	attributionCacheUnused attributionCacheUse = iota
	attributionCacheReads
	attributionCacheStores
)

// withAttributionCache lets the refresher read the cache and store the candidates it walks.
func withAttributionCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, attributionCacheKey{}, attributionCacheStores)
}

// withAttributionCacheReads lets the narrowed eval read reuse matching rows without storing
// anything.
func withAttributionCacheReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, attributionCacheKey{}, attributionCacheReads)
}

// afterAttributionStamps lets a test commit a change between the two reads.
var afterAttributionStamps func([]delivery.PullRequestKey)

// resolvedCandidates reuses only candidates with a matching stamp and walks the rest. It
// stores what it walks only for the refresher's pool reads, after reading both in one snapshot.
func resolvedCandidates(ctx context.Context, q delivery.Querier, attributor *delivery.Attributor,
	pulls []delivery.PullRequestKey) (map[delivery.PullRequestKey][]delivery.ResolvedCandidate, error) {
	use, _ := ctx.Value(attributionCacheKey{}).(attributionCacheUse)
	pool, isPool := q.(*store.Pool)
	tx, isTx := q.(pgx.Tx)
	readOnly := use == attributionCacheReads && isTx
	stores := use == attributionCacheStores && isPool
	if len(pulls) == 0 || (!readOnly && !stores) {
		return attributor.ResolvedCandidates(ctx, q, pulls)
	}
	var found map[delivery.PullRequestKey][]delivery.ResolvedCandidate
	var missed []delivery.PullRequestKey
	var err error
	if readOnly {
		// A failed SQL read aborts its transaction. Roll back only the lookup so the walk
		// can still run in the same snapshot.
		err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
			var readErr error
			found, missed, readErr = readCachedCandidates(ctx, savepoint, attributor, pulls)
			return readErr
		})
	} else {
		found, missed, err = readCachedCandidates(ctx, pool, attributor, pulls)
	}
	if err != nil {
		slog.Warn("dispatch: compute attribution without the unreadable cache", "error", err)
		found, missed = map[delivery.PullRequestKey][]delivery.ResolvedCandidate{}, pulls
	}
	if len(missed) == 0 {
		return found, nil
	}
	if readOnly {
		return walkedInto(ctx, tx, attributor, found, missed)
	}
	var stamps map[delivery.PullRequestKey]attributionStamp
	var walked map[delivery.PullRequestKey][]delivery.ResolvedCandidate
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		stamps, err = readAttributionStamps(ctx, tx, attributor, missed)
		if err != nil {
			return err
		}
		// A missing pull request has no candidates in this snapshot. Walk just the stamped ones.
		var stamped []delivery.PullRequestKey
		for _, pull := range missed {
			if _, held := stamps[pull]; held {
				stamped = append(stamped, pull)
			}
		}
		if len(stamped) == 0 {
			return nil
		}
		if afterAttributionStamps != nil {
			afterAttributionStamps(stamped)
		}
		walked, err = attributor.ResolvedCandidates(ctx, tx, stamped)
		return err
	})
	if err != nil {
		slog.Warn("dispatch: the eval day-row refresher stores no attribution of a read", "error", err)
		return walkedInto(ctx, pool, attributor, found, missed)
	}
	maps.Copy(found, walked)
	if err := writeCachedCandidates(ctx, pool, attributor.ResolvedStamp(), stamps, walked); err != nil {
		slog.Warn("dispatch: the eval day-row refresher stores no attribution of a read", "error", err)
	}
	return found, nil
}

// walkedInto adds candidates for cache misses to the answers already found.
func walkedInto(ctx context.Context, q delivery.Querier, attributor *delivery.Attributor,
	found map[delivery.PullRequestKey][]delivery.ResolvedCandidate, missed []delivery.PullRequestKey) (map[delivery.PullRequestKey][]delivery.ResolvedCandidate, error) {
	walked, err := attributor.ResolvedCandidates(ctx, q, missed)
	if err != nil {
		return nil, err
	}
	maps.Copy(found, walked)
	return found, nil
}

// attributionInputs is, in SQL, the md5 of what the candidates statement reads of pull request row
// pr itself: its url and its six candidate sources (delivery.AttributionInputColumns), and every
// external link its candidates can read (delivery.Attributor.PullRequestLinksSQL) by issue, URL and
// row version.
func attributionInputs(attributor *delivery.Attributor, pr string) string {
	return `md5(row(` + strings.Join(delivery.AttributionInputColumns(pr), ", ") + `)::text || coalesce((
		select string_agg(link.issue_key || ' ' || link.url || ' ' || link.version, ',' order by link.issue_key collate "C", link.url collate "C")
		from ` + attributor.PullRequestLinksSQL(pr) + ` link), ''))`
}

// readCachedCandidates is the cached candidates of each of pulls whose row's statement, inputs and
// issue versions stand (the comment above), and every other of pulls.
func readCachedCandidates(ctx context.Context, q delivery.Querier, attributor *delivery.Attributor, pulls []delivery.PullRequestKey) (
	map[delivery.PullRequestKey][]delivery.ResolvedCandidate, []delivery.PullRequestKey, error) {
	repos, numbers := pullKeyColumns(pulls)
	rows, err := q.Query(ctx, `
		select cached.repo, cached.number, cached.candidates
		from unnest($1::text[], $2::int[]) as given(repo, number)
		join delivery_attribution cached on cached.repo = given.repo and cached.number = given.number
		join delivery_pull_requests pr on pr.repo = given.repo and pr.number = given.number
		where cached.statement = $3 and cached.inputs = `+attributionInputs(attributor, "pr")+`
			and not exists (
				select 1 from jsonb_each_text(cached.issues) as held(key, version)
				left join issues issue on issue.key = held.key
				left join projects project on held.key like '/%' and project.key = substr(held.key, 2)
				where case when held.key like '/%' then coalesce(project.default_repo, '') else coalesce(issue.xmin::text, '') end
					<> held.version)
	`, repos, numbers, attributor.ResolvedStamp())
	if err != nil {
		return nil, nil, fmt.Errorf("read the cached attribution of %d pull requests: %w", len(pulls), err)
	}
	found, none := map[delivery.PullRequestKey][]delivery.ResolvedCandidate{}, map[delivery.PullRequestKey]bool{}
	var key delivery.PullRequestKey
	var number int32
	var encoded []byte
	if _, err := pgx.ForEachRow(rows, []any{&key.Repo, &number, &encoded}, func() error {
		key.Number = int(number)
		if encoded == nil {
			none[key] = true
			return nil
		}
		var candidates []delivery.ResolvedCandidate
		if err := json.Unmarshal(encoded, &candidates); err != nil {
			return fmt.Errorf("decode the cached attribution of %s#%d: %w", key.Repo, key.Number, err)
		}
		found[key] = candidates
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the cached attribution of %d pull requests: %w", len(pulls), err)
	}
	// A pull request the statement answered nothing of is cached as none (SQL null), which
	// ResolvedCandidates answers by leaving it out, and the cache too; one it answered with no
	// candidate is in the answer, as the statement's.
	var missed []delivery.PullRequestKey
	for _, pull := range pulls {
		if _, held := found[pull]; !held && !none[pull] {
			missed = append(missed, pull)
		}
	}
	return found, missed, nil
}

// attributionStamp describes a pull request in the snapshot the walk reads: its inputs' md5
// and the versions of the issues its sources and their parent chains name.
type attributionStamp struct {
	inputs string
	issues []byte
}

// readAttributionStamps is the stamp of each of pulls a row holds (attributionStamp): the issues the
// key sources name and those the matched links name, each walked up its parent chain to one past
// the depth the walk reads, and the default repository of each such issue's project, gathered once
// for each pull request (stamped). attribution_cited_issues holds URLs, which only the links
// resolve.
func readAttributionStamps(ctx context.Context, tx pgx.Tx, attributor *delivery.Attributor, pulls []delivery.PullRequestKey) (
	map[delivery.PullRequestKey]attributionStamp, error) {
	repos, numbers := pullKeyColumns(pulls)
	rows, err := tx.Query(ctx, `
		with recursive given as (
			select * from unnest($1::text[], $2::int[]) as given(repo, number)
		), named as (
			select given.repo, given.number, source.key
			from given join delivery_pull_requests pr on pr.repo = given.repo and pr.number = given.number
			cross join lateral unnest(coalesce(`+strings.Join(delivery.AttributionKeyColumns("pr"), `, '{}') || coalesce(`)+`, '{}')) as source(key)
			union
			select given.repo, given.number, link.issue_key
			from given join delivery_pull_requests pr on pr.repo = given.repo and pr.number = given.number
			cross join lateral `+attributor.PullRequestLinksSQL("pr")+` link
		), walk as (
			select repo, number, key, 0 as depth from named
			union all
			select walk.repo, walk.number, issue.parent_key, walk.depth + 1
			from walk join issues issue on issue.key = walk.key
			where issue.parent_key is not null and walk.depth <= $3
		), held as (
			select distinct walk.repo, walk.number, walk.key, coalesce(issue.xmin::text, '') as version
			from walk left join issues issue on issue.key = walk.key
			union
			select walk.repo, walk.number, '/' || project.key, coalesce(project.default_repo, '')
			from walk join issues issue on issue.key = walk.key join projects project on project.key = issue.project_key
		), stamped as (
			select repo, number, jsonb_object_agg(key, version) as issues from held group by repo, number
		)
		select given.repo, given.number, `+attributionInputs(attributor, "pr")+`, coalesce(stamped.issues, '{}')
		from given join delivery_pull_requests pr on pr.repo = given.repo and pr.number = given.number
		left join stamped on stamped.repo = given.repo and stamped.number = given.number
	`, repos, numbers, refs.IssueDepthCap)
	if err != nil {
		return nil, fmt.Errorf("read the attribution stamps of %d pull requests: %w", len(pulls), err)
	}
	stamps := map[delivery.PullRequestKey]attributionStamp{}
	var key delivery.PullRequestKey
	var number int32
	var stamp attributionStamp
	if _, err := pgx.ForEachRow(rows, []any{&key.Repo, &number, &stamp.inputs, &stamp.issues}, func() error {
		key.Number = int(number)
		stamps[key] = stamp
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the attribution stamps of %d pull requests: %w", len(pulls), err)
	}
	return stamps, nil
}

// writeCachedCandidates stores, under statement, each stamped pull request's walked candidates
// (none where walked answers none of it) with its stamp from the same snapshot.
func writeCachedCandidates(ctx context.Context, pool *store.Pool, statement string, stamps map[delivery.PullRequestKey]attributionStamp,
	walked map[delivery.PullRequestKey][]delivery.ResolvedCandidate) error {
	var repos, inputs []string
	var numbers []int32
	var issues, candidates [][]byte
	for pull, stamp := range stamps {
		var encoded []byte
		if held, answered := walked[pull]; answered {
			var err error
			if encoded, err = json.Marshal(held); err != nil {
				return fmt.Errorf("encode the attribution of %s#%d: %w", pull.Repo, pull.Number, err)
			}
		}
		repos, numbers, inputs = append(repos, pull.Repo), append(numbers, int32(pull.Number)), append(inputs, stamp.inputs)
		issues, candidates = append(issues, stamp.issues), append(candidates, encoded)
	}
	if len(repos) == 0 {
		return nil
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_attribution (repo, number, statement, inputs, issues, candidates)
		select given.repo, given.number, $3, given.inputs, given.issues, given.candidates
		from unnest($1::text[], $2::int[], $4::text[], $5::jsonb[], $6::jsonb[]) as given(repo, number, inputs, issues, candidates)
		order by given.repo collate "C", given.number
		on conflict (repo, number) do update
		set statement = excluded.statement, inputs = excluded.inputs, issues = excluded.issues, candidates = excluded.candidates
	`, repos, numbers, statement, inputs, issues, candidates); err != nil {
		return fmt.Errorf("store the attribution of %d pull requests: %w", len(repos), err)
	}
	return nil
}

// pullKeyColumns is pulls as two arrays, their repositories and their numbers.
func pullKeyColumns(pulls []delivery.PullRequestKey) ([]string, []int32) {
	repos, numbers := make([]string, len(pulls)), make([]int32, len(pulls))
	for index, pull := range pulls {
		repos[index], numbers[index] = pull.Repo, int32(pull.Number)
	}
	return repos, numbers
}
