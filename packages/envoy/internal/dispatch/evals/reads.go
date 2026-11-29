package evals

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// Entry is one eval as the registry read answers it: its newest definition and the newest
// version of each of its series, the primary series first, then by name.
type Entry struct {
	Definition Definition `json:"definition"`
	Series     []Series   `json:"series"`
}

// Page is one page of a read: its items, and how many the read's filter holds in all.
type Page[T any] struct {
	Items []T
	Total int
}

// Range is a span of time, From inclusive and To exclusive.
type Range struct {
	From time.Time
	To   time.Time
}

// Projects is ProjectsIn on the pool.
func (s *Store) Projects(ctx context.Context) ([]string, error) {
	return ProjectsIn(ctx, s.database.Pool)
}

// ProjectsIn is every project's key, in key order, read in q: the projects a cross-project read
// reads where its caller names none, in that read's one snapshot.
func ProjectsIn(ctx context.Context, q delivery.Querier) ([]string, error) {
	rows, err := q.Query(ctx, `select key from projects order by key`)
	if err != nil {
		return nil, fmt.Errorf("read the projects: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects: %w", err)
	}
	return keys, nil
}

// Current is CurrentIn in a snapshot of its own (BeginSnapshot).
func (s *Store) Current(ctx context.Context, projects []string, kind string, limit, offset int) (Page[Entry], error) {
	tx, err := s.BeginSnapshot(ctx)
	if err != nil {
		return Page[Entry]{}, fmt.Errorf("begin the read of the evals of %v: %w", projects, err)
	}
	defer tx.Rollback(ctx)
	return CurrentIn(ctx, tx, projects, kind, limit, offset)
}

// CurrentIn reads in tx one page of the evals of projects through evals_current, ordered by
// project in projects' order and then by slug byte by byte (`collate "C"`), so the order and each
// page of it are the same whatever collation the database was made with (en_US or ICU puts
// production-deploy before pr-open-to-merge), with each eval's current series: every eval of those
// projects, or those of one kind where kind is not "". The page runs across the projects: Total is
// every project's count, and offset counts from the first project's first eval. The count,
// page and series all read tx's one snapshot (BeginSnapshot). A concurrent registration could
// otherwise return a new eval under the total counted before it.
func CurrentIn(ctx context.Context, tx pgx.Tx, projects []string, kind string, limit, offset int) (Page[Entry], error) {
	if err := checkPage(limit, offset); err != nil {
		return Page[Entry]{}, err
	}
	filter, args := `project_key = any($1::text[])`, []any{projects}
	if kind != "" {
		filter, args = filter+` and kind = $2`, append(args, kind)
	}
	var total int
	if err := tx.QueryRow(ctx, `select count(*) from evals_current where `+filter, args...).Scan(&total); err != nil {
		return Page[Entry]{}, fmt.Errorf("count the evals of %v: %w", projects, err)
	}
	limitAt, offsetAt := strconv.Itoa(len(args)+1), strconv.Itoa(len(args)+2)
	rows, err := tx.Query(ctx, `
		select `+definitionColumns+` from evals_current where `+filter+`
		order by array_position($1::text[], project_key), slug collate "C" limit $`+limitAt+` offset $`+offsetAt, append(args, limit, offset)...)
	if err != nil {
		return Page[Entry]{}, fmt.Errorf("read the evals of %v: %w", projects, err)
	}
	definitions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Definition, error) { return scanDefinition(row) })
	if err != nil {
		return Page[Entry]{}, fmt.Errorf("read the evals of %v: %w", projects, err)
	}
	entries, err := entriesOf(ctx, tx, definitions, fmt.Sprint(projects))
	if err != nil {
		return Page[Entry]{}, err
	}
	return Page[Entry]{Items: entries, Total: total}, nil
}

// entriesOf is definitions, each as an entry with the newest version of each of its series, the
// primary series first and then by name, read in q (eval_series_current): the part of a read of
// evals that reads their series (CurrentIn). what names the evals in an error.
// The series read sends eval IDs in chunks at the statement byte bound.
func entriesOf(ctx context.Context, q delivery.Querier, definitions []Definition, what string) ([]Entry, error) {
	entries := make([]Entry, len(definitions))
	ids := make([]string, len(definitions))
	position := make(map[string]int, len(definitions))
	for index, definition := range definitions {
		entries[index] = Entry{Definition: definition, Series: []Series{}}
		ids[index] = definition.EvalID
		position[definition.EvalID] = index
	}
	for chunk := range statementChunks(ids, paramBytes(1), textBytes) {
		rows, err := q.Query(ctx, `
			select `+seriesColumns+` from eval_series_current where eval_id = any($1)
			order by eval_id, is_primary desc, series
		`, chunk)
		if err != nil {
			return nil, fmt.Errorf("read the series of the evals of %s: %w", what, err)
		}
		series, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Series, error) { return scanSeries(row) })
		if err != nil {
			return nil, fmt.Errorf("read the series of the evals of %s: %w", what, err)
		}
		for _, one := range series {
			entry := &entries[position[one.EvalID]]
			entry.Series = append(entry.Series, one)
		}
	}
	return entries, nil
}

// EvalVersionsIn reads in tx one eval as EvalIn does and one page of the versions of its definition,
// newest first, with how many versions it holds, all in tx's one snapshot (BeginSnapshot), as
// CurrentIn reads its statements: a register write committing between the reads would otherwise
// answer a newest version that is not the definition read, which the eval's read states the
// window's values for. The count and the page are one round trip, and the page reads the versions
// it answers alone. found is false where no version holds evalID.
func EvalVersionsIn(ctx context.Context, tx pgx.Tx, evalID string, limit, offset int) (Entry, Page[Definition], bool, error) {
	if err := checkPage(limit, offset); err != nil {
		return Entry{}, Page[Definition]{}, false, err
	}
	entry, found, err := EvalIn(ctx, tx, evalID)
	if err != nil || !found {
		return Entry{}, Page[Definition]{}, found, err
	}
	versions := Page[Definition]{Items: []Definition{}}
	batch := &pgx.Batch{}
	batch.Queue(`select count(*) from eval_versions where eval_id = $1`, evalID).QueryRow(func(row pgx.Row) error {
		return row.Scan(&versions.Total)
	})
	batch.Queue(`
		select `+definitionColumns+` from eval_versions where eval_id = $1 order by version desc limit $2 offset $3
	`, evalID, limit, offset).Query(func(rows pgx.Rows) error {
		page, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Definition, error) { return scanDefinition(row) })
		versions.Items = append(versions.Items, page...)
		return err
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return Entry{}, Page[Definition]{}, false, fmt.Errorf("read the versions of %s: %w", evalID, err)
	}
	return entry, versions, true, nil
}

// BeginSnapshot begins a read-only repeatable-read transaction, whose statements read one
// snapshot: the one database moment of an answer whose every read runs in it (ProjectsIn,
// CurrentIn, EvalVersionsIn, EvalIn, FirstDaysIn, BuiltIn, DayWindowIn, EvalDaysIn, CountedIn,
// ItemsIn, DeployRepoIn, and the delivery and Legion reads beside them). Its caller commits it once
// those reads are done.
func (s *Store) BeginSnapshot(ctx context.Context) (pgx.Tx, error) {
	return s.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
}

// EvalIn reads in tx one eval as CurrentIn reads each: its newest definition, through
// evals_current, and the newest version of each of its series, the primary series first, then by
// name, the two in tx's one snapshot (BeginSnapshot), as an answer reads its eval in the answer's
// one snapshot. found is false where no version holds evalID.
func EvalIn(ctx context.Context, tx pgx.Tx, evalID string) (Entry, bool, error) {
	definition, err := scanDefinition(tx.QueryRow(ctx, `
		select `+definitionColumns+` from evals_current where eval_id = $1
	`, evalID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, fmt.Errorf("read eval %s: %w", evalID, err)
	}
	rows, err := tx.Query(ctx, `
		select `+seriesColumns+` from eval_series_current where eval_id = $1 order by is_primary desc, series
	`, evalID)
	if err != nil {
		return Entry{}, false, fmt.Errorf("read the series of %s: %w", evalID, err)
	}
	series, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Series, error) { return scanSeries(row) })
	if err != nil {
		return Entry{}, false, fmt.Errorf("read the series of %s: %w", evalID, err)
	}
	return Entry{Definition: definition, Series: nonNil(series)}, true, nil
}

// FirstDaysIn reads in q, for each series of entries' evals that holds a day row of all its
// project's repositories (repo the empty string), the first day it holds one, by eval id and then
// by series: the day its input begins. From that day on a series has a row of every day its writer
// has written, an explicit zero row on a day with no input, so a range that starts
// before it reads "no data" and names it (R12). A project's rows are its own and those of the
// owner keys it reads under the published defaults (eval_project_owners, owners.go), whose
// first day is the first of any of them: each owner writes its zero rows from its own first day,
// so the project holds a row of every day from the first on. Each series is one probe of
// eval_days' primary key for each owner, its first day, under its own eval's slug and among its
// own writer's rows (Definition.writer) of the deploy repository its read reads where the rows are
// recorded under deployRepo ("" where none is set; DeployRepoIn, DeployRepoOf), so the evals of
// many projects are one read, a row the other writer made moves no eval's first day, and an eval
// that reads the deploy repository begins on that repository's own first day.
// A repository filter still names the project's first day. Of a computed Legion eval, every series
// its zero day builds (zeroLegionParts) has a project row on every day the eval has input, so its
// first day is the eval's own, on or before the eval's first day in any repository's cut, and a
// range of a repository's cut that starts on or after that day does not read "no data" for a
// series with no row of its own. A repository's day that holds no row of the eval reads no data,
// not zero, and one that holds a row of it reads each such series it holds no row of as its zero
// part (cutZeros).
func FirstDaysIn(ctx context.Context, q delivery.Querier, entries []Entry, deployRepo string) (map[string]map[string]time.Time, error) {
	firsts := map[string]map[string]time.Time{}
	if len(entries) == 0 {
		return firsts, nil
	}
	projects, evalIDs, writers := make([]string, len(entries)), make([]string, len(entries)), make([]string, len(entries))
	deployRepos := make([]string, len(entries))
	for index, entry := range entries {
		projects[index], evalIDs[index], writers[index] = entry.Definition.ProjectKey, entry.Definition.EvalID, entry.Definition.writer()
		deployRepos[index] = DeployRepoOf(entry.Definition, deployRepo)
	}
	rows, err := q.Query(ctx, `
		select given.eval_id, s.series, min(first.day)
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as given(project_key, eval_id, writer, deploy_repo)
		cross join lateral (select series from eval_series_current s where s.eval_id = given.eval_id) s
		join eval_project_owners o on o.project_key = given.project_key
		cross join lateral (
			select d.day from eval_days d
			where d.project_key = o.owner and d.eval_id = `+evalIDAs("o.owner", "given.eval_id", "given.project_key")+`
			  and d.writer = given.writer and d.deploy_repo = given.deploy_repo and d.series = s.series and d.repo = ''
			order by d.day
			limit 1
		) first
		group by given.eval_id, s.series
	`, projects, evalIDs, writers, deployRepos)
	if err != nil {
		return nil, fmt.Errorf("read the first days of %d evals: %w", len(evalIDs), err)
	}
	defer rows.Close()
	for rows.Next() {
		var evalID, series string
		var day time.Time
		if err := rows.Scan(&evalID, &series, &day); err != nil {
			return nil, fmt.Errorf("read the first days of %d evals: %w", len(evalIDs), err)
		}
		if firsts[evalID] == nil {
			firsts[evalID] = map[string]time.Time{}
		}
		firsts[evalID][series] = day.UTC()
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the first days of %d evals: %w", len(evalIDs), err)
	}
	return firsts, nil
}

// The families of eval_days_serving (migration 20261117100021) whose records say how far the
// computed evals' day rows are whole through (builtWalk, BuiltIn): the delivery and CI rows of
// every project, whose record's project is the empty string, and the Legion rows of one project.
const (
	walkDelivery = "delivery"
	walkLegion   = "legion"
)

// walkKey names one record of eval_days_serving: its family (walkDelivery, walkLegion) and its
// project (the empty string for the delivery family).
type walkKey struct {
	family  string
	project string
}

// Built is how far the stored rows of each family of computed evals are whole through, as one
// answer reads them (BuiltIn), and that answer's UTC day, today: the rule each read of a computed
// eval's window and compare range states its values by (Withhold), until a day row is built its
// windows reading "no data" (R12). A walk builds its family's days in day order, each day of every
// key a project reads in one commit that moves the family's serving record (eval_days_serving)
// past it (refresh.walkWrite), and a rebuild's flip moves the record in the commit that makes its
// rows visible, never back, so a family a rebuild rebuilds keeps serving. A day on or after the
// record is one the stored rows are not whole through: a family's first walk has not reached it,
// or a walk a stopped server left behind has not caught up to it, and a window that holds it would
// fold the days the walk has built as if they were all of the window's. A family no walk has
// built a day of and no rebuild has flipped is whole through no day.
type Built struct {
	today time.Time
	next  map[walkKey]time.Time
}

// builtWalk is the family whose serving record says how far definition's day rows are whole
// through: the delivery family's for a computed delivery or CI eval (deliveryDaySlugs), its
// project's Legion family's for a computed Legion eval (legionDaySlugs), and false for every other
// eval, whose rows no record covers: a logged eval's readings write writes its rows, and the zero
// rows they leave owed through today, in its own transaction (writeLoggedZeros); unowned-p0's rows
// are written for that day alone (WriteUnownedP0Day); change-fail-rate and failed-deploy-recovery
// get no rows at all. So no day of theirs waits for a later write to build it from input it holds.
func builtWalk(definition Definition) (walkKey, bool) {
	switch {
	case !definition.Computed():
		return walkKey{}, false
	case slices.Contains(deliveryDaySlugs, definition.Slug):
		return walkKey{family: walkDelivery}, true
	case slices.Contains(legionDaySlugs, definition.Slug):
		return walkKey{family: walkLegion, project: definition.ProjectKey}, true
	}
	return walkKey{}, false
}

// BuiltIn reads in q the serving records (eval_days_serving) of the families whose rows entries'
// computed evals fold (builtWalk), as of now's UTC day: the delivery rows' record and each Legion
// project's, in one statement by the table's key; and none where no entry is such an eval. It runs
// in the snapshot the answer's rows are read in (BeginSnapshot), so the records and the rows are
// one moment.
func BuiltIn(ctx context.Context, q delivery.Querier, entries []Entry, now time.Time) (Built, error) {
	built := Built{today: measures.Midnight(now), next: map[walkKey]time.Time{}}
	walked := false
	var legion []string
	for _, entry := range entries {
		key, held := builtWalk(entry.Definition)
		walked = walked || held
		if held && key.family == walkLegion && !slices.Contains(legion, key.project) {
			legion = append(legion, key.project)
		}
	}
	if !walked {
		return built, nil
	}
	rows, err := q.Query(ctx, `
		select family, project_key, next_day from eval_days_serving
		where (family = $1 and project_key = '') or (family = $2 and project_key = any($3::text[]))
	`, walkDelivery, walkLegion, legion)
	if err != nil {
		return Built{}, fmt.Errorf("read how far the day rows of %d evals are built: %w", len(entries), err)
	}
	var key walkKey
	var next time.Time
	if _, err := pgx.ForEachRow(rows, []any{&key.family, &key.project, &next}, func() error {
		built.next[key] = measures.Midnight(next)
		return nil
	}); err != nil {
		return Built{}, fmt.Errorf("read how far the day rows of %d evals are built: %w", len(entries), err)
	}
	return built, nil
}

// unbuilt reports whether of holds a day before b's today that the rows of key's family are not
// whole through: a UTC date d, From's date <= d < To's date (DayWindowIn's days), before today and
// on or after the family's serving record, any day where it has none.
func (b Built) unbuilt(key walkKey, of Range) bool {
	from, to := measures.Midnight(of.From), measures.Midnight(of.To)
	if next := b.next[key]; next.After(from) {
		from = next
	}
	if b.today.Before(to) {
		to = b.today
	}
	return from.Before(to)
}

// StoredRepos resolves each requested repository, without case, to the distinct spellings in
// listed day rows of the projects' owners or among the projects' published defaults. A name with
// no match stays as given. It returns a sorted list, without duplicates. Call it once in the read's
// snapshot before selecting the cut: the window, day and item reads can then compare keys exactly.
// With no repository filter there is nothing to resolve.
func StoredRepos(ctx context.Context, q delivery.Querier, projects, repos []string) ([]string, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	base, widest := paramBytes(2), 0
	for i := range repos {
		widest = max(widest, textBytes(&repos[i]))
	}
	matched, stored := make(map[string]bool, len(repos)), make(map[string]bool, len(repos))
	for keys := range statementChunks(projects, base+widest, textBytes) {
		bytes := base
		for i := range keys {
			bytes += textBytes(&keys[i])
		}
		for named := range statementChunks(repos, bytes, textBytes) {
			rows, err := q.Query(ctx, storedReposQuery, keys, named)
			if err != nil {
				return nil, fmt.Errorf("resolve repository spellings: %w", err)
			}
			var request, spelling string
			if _, err := pgx.ForEachRow(rows, []any{&request, &spelling}, func() error {
				matched[request], stored[spelling] = true, true
				return nil
			}); err != nil {
				return nil, fmt.Errorf("resolve repository spellings: %w", err)
			}
		}
	}
	for _, repo := range repos {
		if !matched[repo] {
			stored[repo] = true
		}
	}
	return slices.Sorted(maps.Keys(stored)), nil
}

// storedReposQuery walks the distinct repository keys of each owner through eval_days_window.
// Each probe stops at the first entry for the next key; no probe enumerates a repository's days.
// Comparing case only after that walk preserves the index bounds on every later read of the cut.
const storedReposQuery = `
	with owners as (
		select distinct owner from eval_project_owners where project_key = any($1::text[])
	), spellings as (
		select held.repo from owners o
		cross join lateral (
			with recursive held(repo) as (
				(select d.repo from eval_days d where d.project_key = o.owner and d.listed and d.repo > '' order by d.repo limit 1)
				union all
				select (select d.repo from eval_days d where d.project_key = o.owner and d.listed and d.repo > held.repo order by d.repo limit 1)
				from held where held.repo is not null
			)
			select held.repo from held where held.repo is not null
		) held
		union
		select repo from eval_project_repos where project_key = any($1)
	)
	select named.repo, spellings.repo
	from unnest($2::text[]) named(repo) join spellings on lower(spellings.repo) = lower(named.repo)
`

// cutOf is, in SQL, the repository of the cut a day row (alias) of an owner key or of the project
// the expression project names is read in, as that project reads it: the row's repo, the empty
// string for its all-repositories rows and a repository's name for that repository's; and for a
// row stored under legionfacts.DefaultRepo (a Legion row of an issue whose chain names no
// repository) the repository the project publishes as its default (eval_project_repos) where the
// row is the project's own, and null for an owner key's such row and where the project publishes
// none, which no cut reads. It is repoCut's rule read the other way: a read that names the one
// repository R reads exactly the rows whose cut is R, so no row's cut is legionfacts.DefaultRepo
// itself.
func cutOf(alias, project string) string {
	return `case when ` + alias + `.repo <> '` + legionfacts.DefaultRepo + `' then ` + alias + `.repo when ` + alias + `.project_key = ` + project +
		` then (select p.repo from eval_project_repos p where p.project_key = ` + project + `) end`
}

// EvalDaysIn reads in q every day row of definition's eval on the days of window, listed or not
// (pr-ci's per-job series are not), among its own writer's rows (Definition.writer) of the deploy
// repository its read reads where the rows are recorded under deployRepo ("" where none is set;
// DeployRepoIn, DeployRepoOf): the rows of all its project's repositories, or those of repos
// where repos names any, and of one series where series is not ""; newest day first, then by
// series and repository. A project's rows are its own and those of the owner keys it reads under
// the published defaults (eval_project_owners, owners.go), each read under the project's key and
// its eval id of the row's slug. Rows of one series, day and cut are added into one (addOwnedRows),
// including a Legion row read through the published default. Only the computed pr-ci job rows
// send samples, which a fold of job timings reads (measures.FoldSlowestJobs); no other row's are.
// Each owner's read is a range of eval_days' primary key, bounded by the owner keys (ownedKeys).
func EvalDaysIn(ctx context.Context, q delivery.Querier, definition Definition, deployRepo, series string, repos []string, window Range) ([]DayRow, error) {
	cut := `d.repo = any($5)`
	repo, samples := `d.repo`, `null::double precision[]`
	if len(repos) == 0 {
		repos = []string{""}
	} else {
		cut = repoCut("d", "$5", "$1")
		repo = cutOf("d", "$1")
	}
	if definition.Computed() && definition.Slug == SlugPRCI {
		samples = `case when starts_with(d.series, '` + measures.JobSeriesPrefix + `') then d.samples end`
	}
	filter := `o.project_key = $1 and ` + ownedKeys("d", "= $1") + ` and d.eval_id = o.owner || substr($2, length($1) + 1)
		and d.writer = $3 and d.deploy_repo = $4 and ` + cut + ` and d.day >= $6::date and d.day < $7::date`
	args := []any{definition.ProjectKey, definition.EvalID, definition.writer(), DeployRepoOf(definition, deployRepo), repos, window.From.UTC(), window.To.UTC()}
	if series != "" {
		args = append(args, series)
		filter += ` and d.series = $8`
	}
	rows, err := q.Query(ctx, `
		select `+ownedDayColumns(repo, samples)+` from eval_project_owners o join eval_days d on d.project_key = o.owner
		where `+filter+` order by d.day desc, d.series, cut_repo
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the day rows of %s: %w", definition.EvalID, err)
	}
	days, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (DayRow, error) { return scanDay(row) })
	if err != nil {
		return nil, fmt.Errorf("read the day rows of %s: %w", definition.EvalID, err)
	}
	return addOwnedRows(days), nil
}

// Counted is one item a family of a project's day rows counted (Member), with the day
// eval_day_members says it was last counted on.
type Counted struct {
	Member
	Day time.Time
}

// CountedIn reads in q the items family's day rows of project counted on the days of window,
// under deployRepo ("" for the items counted whatever the deploy repository is, a repository's
// name for those the evals that read it counted with it as the deploy repository; DeployRepoOf),
// those of repos where repos names any, by day and then by row key, through eval_day_members_day:
// the pull requests and deploy runs the delivery evals' rows of those days count, or the runs the
// CI evals' rows do, the project's own and those of the owner keys it reads under the published
// defaults (eval_project_owners, owners.go): the items the window's numbers fold.
func CountedIn(ctx context.Context, q delivery.Querier, project, family, deployRepo string, repos []string, window Range) ([]Counted, error) {
	filter := ownedKeys("m", "= $1") + ` and m.family = $2 and m.deploy_repo = $3 and m.day >= $4::date and m.day < $5::date`
	args := []any{project, family, deployRepo, window.From.UTC(), window.To.UTC()}
	if len(repos) > 0 {
		args = append(args, repos)
		filter += ` and ` + repoCut("m", "$6", "$1")
	}
	rows, err := q.Query(ctx, `
		select m.row_key, m.repo, m.shipped_by, m.day
		from eval_project_owners o join eval_day_members m on m.project_key = o.owner
		where o.project_key = $1 and `+filter+` order by m.day, m.row_key
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the %s items of %s: %w", family, project, err)
	}
	defer rows.Close()
	var items []Counted
	for rows.Next() {
		item := Counted{Member: Member{Family: family, DeployRepo: deployRepo}}
		if err := rows.Scan(&item.RowKey, &item.Repo, &item.ShippedBy, &item.Day); err != nil {
			return nil, fmt.Errorf("read the %s items of %s: %w", family, project, err)
		}
		item.Day = item.Day.UTC()
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the %s items of %s: %w", family, project, err)
	}
	return items, nil
}

// DayWindowIn reads in q the listed day rows of entries, evals of projects, for a window of days
// and, where compare is not nil, for a compare range too: the `union all` of one read of each range,
// each an index range of eval_days_window for each project, so the compare range is a second
// windowed read of the same rows and never one read with two windows (R2, R12), and the evals of
// many projects are one statement where its parameters fit in statementBytes (below, how it cuts
// them where they do not). Each row says which range it answers for (RangeWindow, RangeCompare). A
// range's days are the UTC dates d with From's date <= d < To's date. repos empty reads the
// projects' own rows (repo is the empty string); repos named reads those repositories' rows, a
// repository filter's fold. Each eval's rows are its own writer's (Definition.writer, R3): a
// computed eval's the computation's, a logged eval's the readings write's, so an eval whose source
// changed folds none of the rows the other writer made. And they are those of the deploy
// repository its read reads, where the rows are recorded under deployRepo ("" where none is set;
// DeployRepoIn, DeployRepoOf): of an eval keyed by the deploy repository that repository's rows,
// and of every other the rows of none, so a move of the deploy repository is this selection
// (deploy_repos.go). A project's rows are its own and those of the owner keys it reads under the
// published defaults, less those it shares (eval_project_owners, owners.go), each under the
// project's eval id of its slug and its via_repository as the project reads it (viaAsRead): a
// selection at read time too, which a move of a default repository rewrites no row for. A project
// and an owner key can each hold a row of one series and day, and the folds add the two as they
// add two days' (WindowRow is a part, not a day). Each index range is bounded by the keys the
// projects read (ownedKeys), and a read that names repositories reads, besides their rows, the
// projects' own rows stored under the Legion default where they publish one of them (repoCut).
//
// The statement is planned with its values each time it runs (pgx.QueryExecModeDescribeExec), as
// refs' read of several blocks is: a connection's prepared statement takes a generic plan from its
// sixth run where Postgres prices it no dearer, and that plan knows neither the projects nor the
// evals the read joins, nor how many.
//
// The subquery that reads the projects' rows (owned) cuts each row's slug from its stored eval id
// (the key it is stored under, '/' and the slug) and ends in `offset 0`, which keeps Postgres from
// pulling it up into the outer query: pulled up, the planner joined the evals read to the rows
// first, put that join at one row and read eval_project_owners, a view of three unions, again for
// every row. Measured in a builds Job (Postgres 18, an 84-day read with a compare range of a
// project's own cut of 30,480 rows, 100 evals), the read took 390 ms of execution without the
// fence and 54 ms with it. Its rows then join the evals read in one hash join (dayWindowArgs: each
// eval's project, slug, writer and deploy repository, numbered from 1), which keeps each eval's
// rows of its own writer and deploy repository and names the eval by its number, so no row's eval
// id is built; and each row's pair (its eval's number, its series) is looked up, a hashed subplan,
// in the pairs whose samples the read sends and, in a read that names more than one repository,
// in those whose last write it sends. Measured in a builds Job (Postgres 18, the read of one range
// of a cut of 15,240 or 9,420 rows, 1 to 100 evals, 21 runs each), it executes in the time of the
// statement before it, which built each row's eval id and tested it against arrays of the evals,
// the computed and the keyed evals, within 5 %, and sends 5 to 9 % fewer bytes. A left join to
// those pairs instead was planned as a nested loop, its rows put at one, and took 4 to 6 times as
// long over 41 or 100 evals; and a filter of the scan by the slugs read, which drops the rows of
// the evals not read before any join, took 14 to 33 % less where a read keeps 2 to 12 % of a cut's
// rows and 6 to 15 % more where it keeps 69 to 100 %, so the scan reads the cut's rows whole.
//
// A row answers what the folds and the answer read and nothing more (WindowRow), since what the
// read costs is the bytes it sends and the server's reading of them: no project, listing or build;
// its eval by its number, and the owner it is stored under only where that is an owner key, null
// for the project's own, each of which the scan names by the strings of the evals read
// (scanWindowRows); in a read that names repositories, the repository it is stored under, which
// the folds order a day's rows by with the owner (sortWindowRows), where a read that names none
// reads the rows stored under "" alone and sends no repository; and its counts only where it holds
// some, which the scan reads without encoding/json's reflection where it can (windowCounts). And a
// sample list only for a series whose fold reads one (readsSamples), so a logged series folded by
// anything but a quantile, whose rows keep every value of their day, sends none. The write that
// stored a row's last value (last_recorded_at, last_reading), which the `last` fold breaks a tie of
// two rows' last_at by (aggStatistics), comes only with a row of a `last` series in a read that
// names more than one repository: only that read folds two rows of one series and day, which can
// tie, and the order the folds take its rows in (sortWindowRows) says nothing of which was written
// later. Every other row answers no write: null and the empty string.
//
// q is the pool; a transaction that writes the rows it reads, so a fold of the rows a write left
// reads them; or a snapshot of BeginSnapshot. The read names each eval, and each series whose
// samples or last write it reads by the eval's number (dayWindowArgs), which at MaxEvalSeries
// series of the largest names is about 124 KB of one eval: so entries go in runs whose parameters
// aim for statementBytes (statementChunks, paramBytes and dayWindowEntryBytes). An eval's rows all
// come from one run: when that eval alone plus the shared parameters exceeds the budget, it is
// sent whole in its own statement. For example, a maximal eval and 300 maximal repository names
// take about 279 KB together. A read that fits sends one statement. Each
// statement reads q's snapshot: in a snapshot of BeginSnapshot, as in any transaction at repeatable
// read, every run reads the one moment the answer's other reads read, as one statement would; on
// the pool, or in a transaction at read committed, each reads the rows that stand when it runs.
func DayWindowIn(ctx context.Context, q delivery.Querier, projects []string, entries []Entry, deployRepo string, repos []string, window Range, compare *Range) ([]WindowRow, error) {
	named := len(repos) > 0
	cut, storedRepo, ownedRepo := `d.repo = any($2)`, "", ""
	if named {
		cut, storedRepo, ownedRepo = repoCut("d", "$2", "o.project_key"), ", repo", ", d.repo"
	} else {
		repos = []string{""}
	}
	lastPairs := len(repos) > 1
	// arrays is how many of the statement's parameters are arrays: the projects, the repositories,
	// the four of the evals, and the pairs whose samples it sends and, where lastPairs, those whose
	// last write it sends; the days of the ranges follow them. lastWrite is the columns of the write
	// that stored a row's last value.
	arrays, lastWrite := 8, `null::timestamptz, ''`
	if lastPairs {
		arrays, lastWrite = 10, `case when (eval, series) in (select * from unnest($9::int8[], $10::text[])) then last_recorded_at end,
				case when (eval, series) in (select * from unnest($9::int8[], $10::text[])) then coalesce(last_reading::text, '') else '' end`
	}
	ranged := func(inWindow string, from, to int) string {
		return `select ` + inWindow + `, eval, series, day, n, sum, num, den, max,
				case when (eval, series) in (select * from unnest($7::int8[], $8::text[])) then samples end,
				last_value, last_at, ` + lastWrite + `,
				nullif(counts, '{}'), via_repository, updated_at, nullif(owner, project_key)` + storedRepo + `
			from (
				select o.project_key, o.owner, substr(d.eval_id, length(d.project_key) + 2) as slug, d.writer, d.deploy_repo, d.series, d.day,
					d.n, d.sum, d.num, d.den, d.max, d.samples, d.last_value, d.last_at, d.last_recorded_at, d.last_reading, d.counts,
					` + viaAsRead("d.via_repository") + ` as via_repository, d.updated_at` + ownedRepo + `
				from eval_project_owners o join eval_days d on d.project_key = o.owner
				where o.project_key = any($1::text[]) and ` + ownedKeys("d", "= any($1::text[])") + ` and d.listed
				  and ` + cut + `
				  and d.day >= $` + strconv.Itoa(from) + `::date and d.day < $` + strconv.Itoa(to) + `::date
				offset 0
			) owned
			join unnest($3::text[], $4::text[], $5::text[], $6::text[]) with ordinality as e(project_key, slug, writer, deploy_repo, eval)
			  using (project_key, slug, writer, deploy_repo)`
	}
	query, times := ranged("true", arrays+1, arrays+2), 2
	if compare != nil {
		query, times = query+"\n\t\tunion all\n\t\t"+ranged("false", arrays+3, arrays+4), 4
	}
	// base is the statement's parameters with no eval: its arrays, the days of the ranges and the
	// projects and repositories it reads.
	base := paramBytes(arrays) + (4+8)*times
	for _, names := range [][]string{projects, repos} {
		for _, name := range names {
			base += 4 + len(name)
		}
	}
	days := []WindowRow{}
	for run := range statementChunks(entries, base, func(entry *Entry) int { return dayWindowEntryBytes(entry, deployRepo, lastPairs) }) {
		evals, evalArgs := dayWindowArgs(run, deployRepo, lastPairs)
		args := append(append([]any{pgx.QueryExecModeDescribeExec, projects, repos}, evalArgs...), window.From.UTC(), window.To.UTC())
		if compare != nil {
			args = append(args, compare.From.UTC(), compare.To.UTC())
		}
		rows, err := q.Query(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("read the day rows of %v: %w", projects, err)
		}
		if days, err = pgx.AppendRows(days, rows, scanWindowRows(evals, named)); err != nil {
			return nil, fmt.Errorf("read the day rows of %v: %w", projects, err)
		}
	}
	return days, nil
}

// dayWindowArgs is the evals of run as one DayWindowIn statement sends them, its parameters from
// $3 on, and the evals its rows name by number, from 1 in that order (scanWindowRows). Each eval
// once: the project and the slug its id names (an eval id is a project's key, '/' and the slug, and
// no key holds '/'), the writer whose rows its fold reads (Definition.writer) and the deploy
// repository whose rows it reads (DeployRepoOf). Then the pairs (the eval's number, a series) of
// each series whose samples its fold reads (readsSamples) and, where lastPairs, of each `last`
// series, whose last write it reads. An eval run names twice is read once, with the writer and the
// deploy repository of either one that reads the computation's rows or a deploy repository's, and
// the pairs of both, as a test of each row against arrays of every id, computed id and keyed id
// would read it; an id with no '/' is no project's eval, and no row is read for it.
func dayWindowArgs(run []Entry, deployRepo string, lastPairs bool) ([]windowEval, []any) {
	evals := make([]windowEval, 0, len(run))
	var projects, slugs, writers, deployRepos, sampledSeries, lastSeries []string
	var sampledEvals, lastEvals []int64
	numbers := map[string]int{}
	for _, entry := range run {
		definition := entry.Definition
		project, slug, ok := strings.Cut(definition.EvalID, "/")
		if !ok {
			continue
		}
		number, held := numbers[definition.EvalID]
		if !held {
			number = len(evals)
			numbers[definition.EvalID] = number
			evals = append(evals, windowEval{id: definition.EvalID, project: project})
			projects, slugs = append(projects, project), append(slugs, slug)
			writers, deployRepos = append(writers, definition.writer()), append(deployRepos, DeployRepoOf(definition, deployRepo))
		}
		if definition.Computed() {
			writers[number] = writerComputation
		}
		if KeyedByDeployRepo(definition) {
			deployRepos[number] = deployRepo
		}
		for _, series := range entry.Series {
			if readsSamples(definition, series) {
				sampledEvals, sampledSeries = append(sampledEvals, int64(number+1)), append(sampledSeries, series.Series)
			}
			if lastPairs && series.Agg == AggLast {
				lastEvals, lastSeries = append(lastEvals, int64(number+1)), append(lastSeries, series.Series)
			}
		}
	}
	args := []any{projects, slugs, writers, deployRepos, sampledEvals, sampledSeries}
	if lastPairs {
		args = append(args, lastEvals, lastSeries)
	}
	return evals, args
}

// dayWindowEntryBytes is the most bytes entry adds to the parameters of DayWindowIn's statement
// (dayWindowArgs), as pgx encodes them in binary, 4 bytes of length before each element: its
// project and its slug, its id less the '/', its writer and the deploy repository it reads; and for
// each series whose samples it reads and, where lastPairs (the read names more than one
// repository), for each `last` series, whose last write it reads, a pair of its number (8 bytes)
// and the series' name.
func dayWindowEntryBytes(entry *Entry, deployRepo string, lastPairs bool) int {
	bytes := 2*4 + len(entry.Definition.EvalID) + 4 + len(entry.Definition.writer()) + 4 + len(DeployRepoOf(entry.Definition, deployRepo))
	for _, series := range entry.Series {
		pair := 4 + 8 + 4 + len(series.Series)
		if readsSamples(entry.Definition, series) {
			bytes += pair
		}
		if lastPairs && series.Agg == AggLast {
			bytes += pair
		}
	}
	return bytes
}

// windowEntryBytes is the most bytes entry adds to the parameters of a statement that names it by
// its id, as pgx encodes them in binary, 4 bytes of length before each element: its id in an array
// of evals, and in arrays of the computed and the keyed evals where it is one of them, and its id
// and a series' name in arrays of pairs for each series whose samples it reads and, where
// lastPairs, for each `last` series. The read of a cut's moved figures (readFoldGroups), which
// sends such pairs, bounds its statements by it.
func windowEntryBytes(entry *Entry, lastPairs bool) int {
	id := 4 + len(entry.Definition.EvalID)
	bytes := id
	if entry.Definition.Computed() {
		bytes += id
	}
	if KeyedByDeployRepo(entry.Definition) {
		bytes += id
	}
	for _, series := range entry.Series {
		pair := id + 4 + len(series.Series)
		if readsSamples(entry.Definition, series) {
			bytes += pair
		}
		if lastPairs && series.Agg == AggLast {
			bytes += pair
		}
	}
	return bytes
}

// ItemsIn reads in q one page of a logged eval's standing readings (superseded_at is null)
// measured in window, newest first, through eval_readings_row: those of one series, row kind and
// row where each is not "", and those whose attributes.repo is one of repos where repos names any.
// A filter left "" is left out of the statement rather than written as a test that the parameter
// is empty, so the plan Postgres caches for the statement keeps the row index's columns that the
// read names. Its count and its page are two statements, so an answer reads them in one snapshot.
func ItemsIn(ctx context.Context, q delivery.Querier, evalID, series, rowKind, row string, repos []string, window Range, limit, offset int) (Page[Reading], error) {
	if err := checkPage(limit, offset); err != nil {
		return Page[Reading]{}, err
	}
	filter := `eval_id = $1 and superseded_at is null and measured_at >= $2 and measured_at < $3`
	args := []any{evalID, window.From.UTC(), window.To.UTC()}
	for _, named := range []struct{ column, value string }{{"row_kind", rowKind}, {"row_key", row}, {"series", series}} {
		if named.value != "" {
			args = append(args, named.value)
			filter += ` and ` + named.column + ` = $` + strconv.Itoa(len(args))
		}
	}
	if len(repos) > 0 {
		args = append(args, repos)
		filter += ` and attributes ->> 'repo' = any($` + strconv.Itoa(len(args)) + `)`
	}
	var total int
	if err := q.QueryRow(ctx, `select count(*) from eval_readings where `+filter, args...).Scan(&total); err != nil {
		return Page[Reading]{}, fmt.Errorf("count the readings of %s: %w", evalID, err)
	}
	limitAt, offsetAt := strconv.Itoa(len(args)+1), strconv.Itoa(len(args)+2)
	rows, err := q.Query(ctx, `
		select `+ReadingColumns+` from eval_readings where `+filter+`
		order by measured_at desc, id limit $`+limitAt+` offset $`+offsetAt, append(args, limit, offset)...)
	if err != nil {
		return Page[Reading]{}, fmt.Errorf("read the readings of %s: %w", evalID, err)
	}
	readings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Reading, error) { return scanReading(row) })
	if err != nil {
		return Page[Reading]{}, fmt.Errorf("read the readings of %s: %w", evalID, err)
	}
	return Page[Reading]{Items: readings, Total: total}, nil
}

func checkPage(limit, offset int) error {
	if limit < 1 || offset < 0 {
		return errors.New("evals: a page needs a limit of at least 1 and an offset of at least 0")
	}
	return nil
}
