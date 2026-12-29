package legionfacts

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type projectStanding struct {
	whole   bool
	yielded bool
	taken   string
}

func legionProjects(ctx context.Context, q store.Queryer, self process, now, rollAt time.Time, lost bool) (projectsRead, error) {
	live, err := processes.Live(ctx, q)
	if err != nil {
		return projectsRead{}, err
	}
	serving := map[string]bool{}
	for _, one := range live {
		serving[one.Commit] = true
	}
	read := projectsRead{projects: map[string]projectStanding{}, rollAt: rollAt, stamped: stampedBuilds(live, self)}
	roll := read.roll()
	rows, err := q.Query(ctx, legionProjectsQuery, self.build, self.started, now.Add(-registryLag()), rollAt)
	if err != nil {
		return projectsRead{}, fmt.Errorf("read the projects Legion works: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, recorded string
		var unrecorded, ours, before, emptied, aged, rolledOver bool
		if err := rows.Scan(&key, &unrecorded, &ours, &before, &emptied, &recorded, &aged, &rolledOver); err != nil {
			return projectsRead{}, fmt.Errorf("read the projects Legion works: %w", err)
		}
		recordedOther := !unrecorded && !ours
		standing := projectStanding{
			whole:   lost || unrecorded || (recordedOther && before) || (ours && (emptied || (rolledOver && !roll))),
			yielded: recordedOther && !before,
		}
		if standing.yielded && aged && releaseCommit.MatchString(recorded) && !serving[recorded] {
			standing = projectStanding{whole: true, taken: recorded}
		}
		read.projects[key] = standing
	}
	if err := rows.Err(); err != nil {
		return projectsRead{}, fmt.Errorf("read the projects Legion works: %w", err)
	}
	if roll {
		read.rollAt = now
	}
	return read, nil
}

type projectsRead struct {
	projects map[string]projectStanding
	rollAt   time.Time
	stamped  []string
}

func (r projectsRead) roll() bool {
	return len(r.stamped) > 1
}

func stampedBuilds(live []processes.Process, self process) []string {
	stamped := map[string]bool{}
	if releaseCommit.MatchString(self.build) {
		stamped[self.build] = true
	}
	for _, one := range live {
		if releaseCommit.MatchString(one.Commit) {
			stamped[one.Commit] = true
		}
	}
	return slices.Sorted(maps.Keys(stamped))
}

const legionProjectsQuery = `
select project.key,
       mark.project_key is null,
       mark.computed_build is not distinct from $1,
       coalesce(mark.computed_at < $2, false),
       coalesce(mark.computed_rows > 0, false) and held.stored is null,
       coalesce(mark.computed_build, ''),
       coalesce(mark.computed_at <= $3, false),
       coalesce(mark.computed_at <= $4, false)
from projects project
left join issue_facts_computed mark on mark.project_key = project.key
cross join lateral (
  select (select true from legion_settings s where s.project = project.key) as daemon,
         (select true from legion_observations o where o.project = project.key order by o.observed_at limit 1) as observed,
         (select true from issue_facts f where f.project_key = project.key order by f.issue_key limit 1) as stored
  offset 0) held
where held.daemon or held.observed or held.stored`

var releaseCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func registryLag() time.Duration {
	return processes.LiveWindow + processes.HeartbeatInterval
}

func otherBuildsRows(ctx context.Context, q store.Queryer, build string) (map[string][]string, error) {
	return readOtherBuilds(ctx, q, "stored rows", otherBuildsRowsQuery, build)
}

const otherBuildsRowsQuery = `
	select fact.project_key, fact.issue_key
	from issue_facts_computed mark
	join issue_facts fact on fact.project_key = mark.project_key
	where mark.computed_build = $1
	  and (fact.written_build < $1 or fact.written_build > $1)
	order by fact.project_key, fact.issue_key`

func otherBuildsFilings(ctx context.Context, q store.Queryer, build string) (map[string][]string, error) {
	return readOtherBuilds(ctx, q, "stored filings", otherBuildsFilingsQuery, build)
}

const otherBuildsFilingsQuery = `
	select filing.project_key, filing.issue_key
	from issue_facts_computed mark
	join issue_filings filing on filing.project_key = mark.project_key
	where mark.computed_build = $1
	  and (filing.written_build < $1 or filing.written_build > $1)
	order by filing.project_key, filing.issue_key`

func readOtherBuilds(ctx context.Context, q store.Queryer, what, query, build string) (map[string][]string, error) {
	rows, err := q.Query(ctx, query, build)
	if err != nil {
		return nil, fmt.Errorf("read the %s another build wrote: %w", what, err)
	}
	defer rows.Close()
	other := map[string][]string{}
	for rows.Next() {
		var project, issue string
		if err := rows.Scan(&project, &issue); err != nil {
			return nil, fmt.Errorf("read the %s another build wrote: %w", what, err)
		}
		other[project] = append(other[project], issue)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the %s another build wrote: %w", what, err)
	}
	return other, nil
}

func rowsToCompute(ctx context.Context, q store.Queryer, project string, keys []string, moved, repos map[string]bool, admission bool, above map[string]string) ([]string, error) {
	stored, err := leftTrees(ctx, q, project, keys, moved, above)
	if err != nil {
		return nil, err
	}
	inherited, err := repoDescendants(ctx, q, project, keys, repos)
	if err != nil {
		return nil, err
	}
	stored = append(stored, inherited...)
	if admission {
		open, err := openRows(ctx, q, project)
		if err != nil {
			return nil, err
		}
		stored = append(stored, open...)
	}
	return withRows(rowsTouchedBy(keys, above), stored), nil
}

func openRows(ctx context.Context, q store.Queryer, project string) ([]string, error) {
	rows, err := q.Query(ctx, openRowsQuery, project)
	if err != nil {
		return nil, fmt.Errorf("read the open rows of %s: %w", project, err)
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the open rows of %s: %w", project, err)
	}
	return open, nil
}

const openRowsQuery = `select issue_key from issue_facts where project_key = $1 and closed_at is null`

func withRows(touched, left []string) []string {
	if len(left) == 0 {
		return touched
	}
	whole := make(map[string]bool, len(touched)+len(left))
	for _, key := range touched {
		whole[key] = true
	}
	for _, key := range left {
		whole[key] = true
	}
	return slices.Sorted(maps.Keys(whole))
}

func filingsToCompute(ctx context.Context, q store.Queryer, project string, keys []string, filed map[string]bool) ([]string, error) {
	set := make(map[string]bool, len(filed))
	maps.Copy(set, filed)
	if len(keys) > 0 {
		rows, err := q.Query(ctx, storedFilingsOfQuery, project, keys)
		if err != nil {
			return nil, fmt.Errorf("read the stored filings of %d issues of %s: %w", len(keys), project, err)
		}
		var key string
		if _, err := pgx.ForEachRow(rows, []any{&key}, func() error {
			set[key] = true
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the stored filings of %d issues of %s: %w", len(keys), project, err)
		}
	}
	return slices.Sorted(maps.Keys(set)), nil
}

const storedFilingsOfQuery = `
	select issue_key from issue_filings
	where project_key = $1 and (issue_key = any($2::text[]) or (filer_issue = any($2::text[]) and filer_issue <> ''))
`

func leftTrees(ctx context.Context, q store.Queryer, project string, keys []string, moved map[string]bool, above map[string]string) ([]string, error) {
	wasMoved := make([]string, 0, len(moved))
	for _, key := range keys {
		if moved[key] {
			wasMoved = append(wasMoved, key)
		}
	}
	if len(wasMoved) == 0 {
		return nil, nil
	}
	carried := slices.Sorted(maps.Keys(issuesBelow(wasMoved, above)))
	stored, err := q.Query(ctx, `
		select distinct root_key from issue_facts
		where project_key = $1 and issue_key = any($2::text[]) and root_key <> ''
	`, project, carried)
	if err != nil {
		return nil, fmt.Errorf("read the stored roots of %d moved issues of %s and the issues below them: %w", len(wasMoved), project, err)
	}
	roots, err := pgx.CollectRows(stored, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the stored roots of %d moved issues of %s and the issues below them: %w", len(wasMoved), project, err)
	}
	if len(roots) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select issue_key from issue_facts
		where project_key = $1 and (root_key = any($2::text[]) or issue_key = any($2::text[]))
	`, project, roots)
	if err != nil {
		return nil, fmt.Errorf("read the trees %v of %s: %w", roots, project, err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the trees %v of %s: %w", roots, project, err)
	}
	slices.Sort(left)
	return left, nil
}

func rowsTouchedBy(keys []string, above map[string]string) []string {
	touched := issuesBelow(keys, above)
	climbed := map[string]bool{}
	for _, key := range keys {
		clear(climbed)
		climbed[key] = true
		for up := above[key]; up != "" && !climbed[up]; up = above[up] {
			climbed[up] = true
			touched[up] = true
		}
	}
	return slices.Sorted(maps.Keys(touched))
}

func issuesBelow(keys []string, above map[string]string) map[string]bool {
	children := map[string][]string{}
	for key, up := range above {
		if up != "" {
			children[up] = append(children[up], key)
		}
	}
	below := make(map[string]bool, len(keys))
	descending := slices.Clone(keys)
	for len(descending) > 0 {
		key := descending[len(descending)-1]
		descending = descending[:len(descending)-1]
		if below[key] {
			continue
		}
		below[key] = true
		descending = append(descending, children[key]...)
	}
	return below
}

func repoDescendants(ctx context.Context, q store.Queryer, project string, keys []string, repos map[string]bool) ([]string, error) {
	moved := make([]string, 0, len(repos))
	for _, key := range keys {
		if repos[key] {
			moved = append(moved, key)
		}
	}
	if len(moved) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, repoDescendantsQuery, project, moved, refs.IssueDepthCap)
	if err != nil {
		return nil, fmt.Errorf("read the issues below %d issues of %s whose repository moved: %w", len(moved), project, err)
	}
	below, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues below %d issues of %s whose repository moved: %w", len(moved), project, err)
	}
	return below, nil
}

const repoDescendantsQuery = `
	with recursive below as (
		select child.key, 1 as depth
		from issues child
		where child.project_key = $1 and child.parent_key = any($2::text[])
		union
		select child.key, below.depth + 1
		from issues child join below on child.parent_key = below.key
		where child.project_key = $1 and below.depth < $3
	)
	select distinct key from below order by key`
