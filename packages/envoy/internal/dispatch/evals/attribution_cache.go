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
// page of job flips moves none of its inputs; nor does a live view's recompute between two moves
// of them. So the reads of the delivery days (the refresher's naming, and the attribution the
// project timeline, the deploy-run read and the evals freshness read, Store.ReadAttribution) keep
// each pull request's answer in delivery_attribution (migration 20261130071500) with a stamp of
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
// (attributionListOf, counts). Every reader takes the candidates through attributionListOf alone
// (readAttributionIn), so the stamp covers every input any of them takes from the walk.
// The pull request and issue rows stay the truth: a row whose stamp differs, a pull request no row
// holds, and a failed read of the table are computed again. No reader queries the table: every
// read of it is resolvedCandidates', the one function that checks the stamp
// (readCachedCandidates), for a context that turns the cache on (withAttributionCache,
// withAttributionCacheReads). Only a read that may write stores what it computed: the refresher's
// naming (readDays) and the project timeline's population (Store.ReadAttributionStoring, a GET
// that writes). The deploy-run read and the evals freshness are reads a read-only credential may
// call, which write nothing but the closed list of api/read_classes.go (Store.ReadAttribution),
// so they read the rows the others stored and compute again where none stands. The stamp is read
// before the walk, so a write between the two leaves a stamp older than the answer, which the
// next read finds moved and computes again; never the other way round. A write of the table that
// fails is logged and costs the next page a walk. A row holds at most
// attributionCandidateBound candidates (delivery) and the issues its sources name and their
// chains, about 1 KiB at INFRA's rate; there is one row per stored pull request at most, and a row
// goes with its pull request (on delete cascade), so the table holds no more rows than
// delivery_pull_requests.

// attributionCacheKey marks a context whose delivery day reads use the cache; its value is how
// (attributionCacheUse).
type attributionCacheKey struct{}

// attributionCacheUse is how a read uses the cache.
type attributionCacheUse uint8

const (
	// attributionCacheUnused is a read that walks every pull request's candidates: the zero
	// value, which a context that carries no use has.
	attributionCacheUnused attributionCacheUse = iota
	// attributionCacheReads is a read that takes each answer whose stamp stands, walks the rest
	// and stores nothing.
	attributionCacheReads
	// attributionCacheStores is a read that takes each answer whose stamp stands, walks the rest
	// and stores what it walked.
	attributionCacheStores
)

// withAttributionCache is ctx with the attribution cache on for the reads in it, which store what
// they walk: the refresher's reads of its delivery days (readDays) and the project timeline's
// (Store.ReadAttributionStoring).
func withAttributionCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, attributionCacheKey{}, attributionCacheStores)
}

// withAttributionCacheReads is ctx with the attribution cache on for the reads in it, which store
// nothing: those of a route a read-only credential may call (Store.ReadAttribution).
func withAttributionCacheReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, attributionCacheKey{}, attributionCacheReads)
}

// attributionCacheUseOf is how ctx's reads use the cache.
func attributionCacheUseOf(ctx context.Context) attributionCacheUse {
	use, _ := ctx.Value(attributionCacheKey{}).(attributionCacheUse)
	return use
}

// resolvedCandidates is attributor's candidates of pulls read through q, from the cache where
// ctx turns it on and q is a pool (attributionCacheUseOf), each stamp it found standing reused and
// every other pull request walked, and then, where ctx's reads store (attributionCacheStores),
// stored with the stamp read before the walk; else walked. It is the one reader of the table.
func resolvedCandidates(ctx context.Context, q delivery.Querier, attributor *delivery.Attributor,
	pulls []delivery.PullRequestKey) (map[delivery.PullRequestKey][]delivery.ResolvedCandidate, error) {
	pool, isPool := q.(*store.Pool)
	use := attributionCacheUseOf(ctx)
	if use == attributionCacheUnused || !isPool || len(pulls) == 0 {
		return attributor.ResolvedCandidates(ctx, q, pulls)
	}
	statement := attributor.ResolvedStamp()
	found, missed, err := readCachedCandidates(ctx, pool, attributor, pulls)
	if err != nil {
		slog.Warn("dispatch: a read of the delivery days computes every attribution, its cache unread", "error", err)
		found, missed = map[delivery.PullRequestKey][]delivery.ResolvedCandidate{}, pulls
	}
	if len(missed) == 0 {
		return found, nil
	}
	if use == attributionCacheReads {
		return walkedInto(ctx, pool, attributor, found, missed)
	}
	stamps, err := readAttributionStamps(ctx, pool, attributor, missed)
	if err != nil {
		slog.Warn("dispatch: a read of the delivery days stores no attribution", "error", err)
		return walkedInto(ctx, pool, attributor, found, missed)
	}
	// A pull request no row holds has no candidates: the statement reads its row
	// (delivery's resolvedCandidatesQuery joins delivery_pull_requests), so only the stamped ones,
	// each a row the stamp read found, are walked.
	var stamped []delivery.PullRequestKey
	for _, pull := range missed {
		if _, held := stamps[pull]; held {
			stamped = append(stamped, pull)
		}
	}
	if len(stamped) == 0 {
		return found, nil
	}
	walked, err := attributor.ResolvedCandidates(ctx, pool, stamped)
	if err != nil {
		return nil, err
	}
	maps.Copy(found, walked)
	if err := writeCachedCandidates(ctx, pool, statement, stamps, walked); err != nil {
		slog.Warn("dispatch: a read of the delivery days stores no attribution", "error", err)
	}
	return found, nil
}

// walkedInto is found with the candidates of missed, which the cache held no answer of, walked and
// added to it.
func walkedInto(ctx context.Context, pool *store.Pool, attributor *delivery.Attributor,
	found map[delivery.PullRequestKey][]delivery.ResolvedCandidate, missed []delivery.PullRequestKey) (map[delivery.PullRequestKey][]delivery.ResolvedCandidate, error) {
	walked, err := attributor.ResolvedCandidates(ctx, pool, missed)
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
func readCachedCandidates(ctx context.Context, pool *store.Pool, attributor *delivery.Attributor, pulls []delivery.PullRequestKey) (
	map[delivery.PullRequestKey][]delivery.ResolvedCandidate, []delivery.PullRequestKey, error) {
	repos, numbers := pullKeyColumns(pulls)
	rows, err := pool.Query(ctx, `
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

// attributionStamp is one pull request's stamp as it stood before the walk: its inputs' md5 and
// each issue its sources and their chains name, with its version.
type attributionStamp struct {
	inputs string
	issues []byte
}

// readAttributionStamps is the stamp of each of pulls a row holds (attributionStamp): the issues the
// key sources name and those the matched links name, each walked up its parent chain to one past
// the depth the walk reads, and the default repository of each such issue's project, gathered once
// for each pull request (stamped). attribution_cited_issues holds URLs, which only the links
// resolve.
func readAttributionStamps(ctx context.Context, pool *store.Pool, attributor *delivery.Attributor, pulls []delivery.PullRequestKey) (
	map[delivery.PullRequestKey]attributionStamp, error) {
	repos, numbers := pullKeyColumns(pulls)
	rows, err := pool.Query(ctx, `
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
// (none where walked answers none of it), its stamp as read before the walk.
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
