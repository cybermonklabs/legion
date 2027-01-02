package deliveryrank

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const MaxCandidates = 2000

const MaxClosure = 5000

var ErrTooManyCandidates = errors.New("too many delivery rank candidate keys")

const (
	RankBound        = "RANK_BOUND"
	RankInputMissing = "RANK_INPUT_MISSING"
)

const (
	closureBoundReason = "the dependency closure exceeds the delivery rank issue limit"
	cycleReason        = "the delivery rank dependency closure contains a cycle"
)

type Loaded struct {
	Unread *issues.RankUnread

	ranked       map[string]Ranked
	standing     map[string]Standing
	readSet      issues.RankReadSet
	revisions    issues.RankReadSet
	explanation  *rankExplanation
	stackLending []StackLending
}

func Load(ctx context.Context, tx pgx.Tx, project string, returned, starting, holding []string, readable Readable) (Loaded, error) {
	return load(ctx, tx, project, returned, starting, holding, readable, MaxClosure)
}

func load(ctx context.Context, tx pgx.Tx, project string, returned, starting, holding []string, readable Readable, closureLimit int) (Loaded, error) {
	if len(returned)+len(starting)+len(holding) > MaxCandidates {
		return Loaded{}, ErrTooManyCandidates
	}
	keys := make([]string, 0, len(returned)+len(starting)+len(holding))
	seen := make(map[string]bool, cap(keys))
	for _, part := range [][]string{returned, starting, holding} {
		for _, key := range part {
			if !seen[key] {
				keys = append(keys, key)
				seen[key] = true
			}
		}
	}
	var found int
	var seq int64
	var revision *int64
	err := tx.QueryRow(ctx, `
		with `+readableProjects+`
		select p.last_seq, `+store.ProjectRankRevisionOf("p.key")+`,
		       (select count(*) from issues i where i.project_key = p.key and i.key = any($4))
		from readable_projects p where p.key = $3
	`, readable.args(project, keys)...).Scan(&seq, &revision, &found)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Loaded{}, readFailure(ctx, "read delivery rank candidates", err)
	}
	// The revision is null where the transaction's reader does not see a project that readable names.
	if errors.Is(err, pgx.ErrNoRows) || revision == nil {
		return unread(RankInputMissing, "the requested project was not found"), nil
	}
	if found != len(keys) {
		return unread(RankInputMissing, "one or more requested issues were not found in the requested project"), nil
	}
	data := newLoaded()
	data.readProject(project, seq, *revision)
	return data.rank(ctx, tx, keys, readable, closureLimit)
}

func LoadAcross(ctx context.Context, tx pgx.Tx, keys []string, readable Readable) (Loaded, error) {
	return loadAcross(ctx, tx, keys, readable, MaxClosure)
}

func loadAcross(ctx context.Context, tx pgx.Tx, keys []string, readable Readable, closureLimit int) (Loaded, error) {
	if len(keys) > MaxCandidates {
		return Loaded{}, ErrTooManyCandidates
	}
	var found int
	end := access.Span(ctx)
	err := tx.QueryRow(ctx, `
		with `+readableProjects+`
		select count(*) from issues i join readable_projects p on p.key = i.project_key
		where i.key = any($3)
	`, readable.args(keys)...).Scan(&found)
	end()
	if err != nil {
		return Loaded{}, readFailure(ctx, "read delivery rank candidates", err)
	}
	if found != len(keys) {
		return unread(RankInputMissing, "one or more requested issues were not found"), nil
	}
	data := newLoaded()
	data.explanation = &rankExplanation{}
	data, err = data.rank(ctx, tx, keys, readable, closureLimit)
	if err != nil || data.Unread != nil || len(keys) == 0 {
		return data, err
	}
	if err := data.explanation.readDone(ctx, tx, readable); err != nil {
		return Loaded{}, err
	}
	var refusal *issues.RankUnread
	if data.stackLending, refusal, err = readStackLending(ctx, tx, keys, readable, closureLimit); err != nil {
		return Loaded{}, err
	}
	if refusal != nil {
		return Loaded{Unread: refusal}, nil
	}
	return data, nil
}

type Each struct {
	Ranked map[string]Ranked
	Unread map[string]issues.RankUnread
}

type IssueProject struct {
	Key     string
	Private bool
}

// IssueProjects answers the project of each issue of keys, and leaves out an issue that Dispatch
// does not hold.
func IssueProjects(ctx context.Context, q store.Queryer, keys []string) (map[string]IssueProject, error) {
	rows, err := q.Query(ctx, `
		select i.key, p.key, p.visibility = 'private'
		from issues i join projects p on p.key = i.project_key
		where i.key = any($1)
	`, keys)
	if err != nil {
		return nil, readFailure(ctx, "read the projects of issues", err)
	}
	defer rows.Close()
	projects := make(map[string]IssueProject, len(keys))
	for rows.Next() {
		var key string
		var project IssueProject
		if err := rows.Scan(&key, &project.Key, &project.Private); err != nil {
			return nil, readFailure(ctx, "scan the projects of issues", err)
		}
		projects[key] = project
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(ctx, "read the projects of issues", err)
	}
	return projects, nil
}

func LoadEach(ctx context.Context, tx pgx.Tx, keys []string, visible func(project string, private bool) bool) (Each, error) {
	return loadEach(ctx, tx, keys, visible, MaxClosure)
}

func loadEach(ctx context.Context, tx pgx.Tx, keys []string, visible func(string, bool) bool, closureLimit int) (Each, error) {
	if len(keys) > MaxCandidates {
		return Each{}, ErrTooManyCandidates
	}
	projects, err := IssueProjects(ctx, tx, keys)
	if err != nil {
		return Each{}, err
	}
	each := Each{Ranked: make(map[string]Ranked, len(keys)), Unread: map[string]issues.RankUnread{}}
	found := make([]string, 0, len(keys))
	for _, key := range keys {
		if project, held := projects[key]; held && covers(project.Key, project.Private, visible) {
			found = append(found, key)
		} else {
			each.Unread[key] = issues.RankUnread{Code: RankInputMissing, Reason: "the issue was not found"}
		}
	}
	if len(found) == 0 {
		return each, nil
	}
	var data Loaded
	ranked, refusal, err := data.resolveRanks(ctx, tx, found, everyProject, closureLimit)
	if err != nil {
		return Each{}, err
	}
	if refusal == nil {
		each.add(found, ranked)
		return each, nil
	}
	for _, key := range found {
		one := []string{key}
		ranked, refusal, err := data.resolveRanks(ctx, tx, one, everyProject, closureLimit)
		switch {
		case err != nil:
			return Each{}, err
		case refusal != nil:
			each.Unread[key] = *refusal
		default:
			each.add(one, ranked)
		}
	}
	return each, nil
}

func (each Each) add(keys []string, ranked map[string]Ranked) {
	for _, key := range keys {
		if r, ok := ranked[key]; ok {
			each.Ranked[key] = r
		} else {
			each.Unread[key] = issues.RankUnread{Code: RankBound, Reason: cycleReason}
		}
	}
}

func newLoaded() Loaded {
	return Loaded{
		readSet:   issues.RankReadSet{Issues: map[string]int64{}, Projects: map[string]int64{}},
		revisions: issues.RankReadSet{Issues: map[string]int64{}, Projects: map[string]int64{}},
	}
}

func unread(code, reason string) Loaded {
	return Loaded{Unread: &issues.RankUnread{Code: code, Reason: reason}}
}

func (data Loaded) rank(ctx context.Context, tx pgx.Tx, keys []string, readable Readable, closureLimit int) (Loaded, error) {
	if len(keys) == 0 {
		return data, nil
	}
	ranked, refusal, err := data.resolveRanks(ctx, tx, keys, readable, closureLimit)
	switch {
	case err != nil:
		return Loaded{}, err
	case refusal != nil:
		return Loaded{Unread: refusal}, nil
	}
	for _, key := range keys {
		if _, ok := ranked[key]; !ok {
			return unread(RankBound, cycleReason), nil
		}
	}
	data.ranked = ranked
	return data, nil
}

func (data *Loaded) resolveRanks(ctx context.Context, tx pgx.Tx, keys []string, readable Readable, closureLimit int) (map[string]Ranked, *issues.RankUnread, error) {
	closure, refusal, err := readClosure(ctx, tx, keys, readable, closureLimit)
	if err != nil || refusal != nil {
		return nil, refusal, err
	}
	inputs, err := data.readInputs(ctx, tx, slices.Concat(keys, closure), readable)
	if err != nil {
		return nil, nil, err
	}
	ranked := make(map[string]Ranked, len(keys))
	standing := make(map[string]Standing, len(keys))
	for _, key := range keys {
		if input := inputs[key]; input.resolve() {
			ranked[key] = Ranked{Own: input.base, Effective: input.effective}
			standing[key] = input.standing
		}
	}
	data.standing = standing
	if data.explanation != nil {
		data.explanation.inputs = inputs
	}
	return ranked, nil, nil
}

func readClosure(ctx context.Context, tx pgx.Tx, candidates []string, readable Readable, limit int) ([]string, *issues.RankUnread, error) {
	var closure []string
	if err := tx.QueryRow(ctx, `
		with recursive `+readableProjects+`, unfinished_links as not materialized (
			select l.from_id as issue_key, l.to_id as target_key
			from stated_links l
			join issues i on i.key = l.from_id and i.status <> 'done'
			join readable_projects p on p.key = i.project_key
			where l.from_kind = 'issue' and l.kind = 'needs' and l.to_kind = 'issue'
		), unmet_candidates(key) as (
			select unnest(issue_unmet_blockers((select jsonb_object_agg(t.key, `+
		store.IssueBlockerFact("t", "t_delivery", "null::text")+`)
				from (select distinct unnest($3::text[]) as key) asked join issues t on t.key = asked.key`+
		store.IssueBlockerDecisionJoin("t", "$3")+`)))
		), closure(key) as (
			select issue_key from unfinished_links where target_key in (select key from unmet_candidates)
			union
			select l.issue_key from closure c join unfinished_links l on l.target_key = c.key
		)
		select array(select key from closure limit $4)
	`, readable.args(candidates, limit+1)...).Scan(&closure); err != nil {
		return nil, nil, readFailure(ctx, "read the delivery rank dependency closure", err)
	}
	if len(closure) > limit {
		return nil, &issues.RankUnread{Code: RankBound, Reason: closureBoundReason}, nil
	}
	return closure, nil, nil
}

var unorderedStatusesSQL = func() string {
	quoted := make([]string, len(UnorderedStatuses))
	for i, status := range UnorderedStatuses {
		quoted[i] = "'" + status + "'"
	}
	return "array[" + strings.Join(quoted, ", ") + "]"
}()

var rankInputs = `
	with ` + readableProjects + `,
	subjects as (
		select i.key, i.project_key, p.private, p.last_seq as project_seq,
		       ` + store.ProjectRankRevisionOf("p.key") + ` as project_revision,
		       i.rank, i.created_at, i.status, i.last_seq, ` + store.IssueRankRevisionOf("i.key") + ` as revision
		from (select distinct unnest($3::text[]) as key) asked
		join issues i on i.key = asked.key
		join readable_projects p on p.key = i.project_key
	),
	blockers as materialized (
		select l.from_id as issue_key, issue_unmet_blockers(jsonb_object_agg(l.to_id, ` +
	store.IssueBlockerFact("t", "t_delivery", "l.from_id") + `)) as unmet
		from subjects s join stated_links l on l.from_kind = 'issue' and l.from_id = s.key and l.kind = 'needs' and l.to_kind = 'issue'
		join issues t on t.key = l.to_id` + store.IssueBlockerDecisionJoin("t", `array(select asked.to_id from stated_links asked
			where asked.from_kind = 'issue' and asked.from_id in (select key from subjects) and asked.kind = 'needs' and asked.to_kind = 'issue')`) + `
		group by l.from_id
	)
	select s.key, s.project_key, s.private, s.project_seq, s.project_revision, s.rank, s.created_at,
	       s.last_seq, s.revision, case when s.status <> 'done' then coalesce(blockers.unmet, '{}') else '{}' end,
	       s.status <> 'todo' and s.status <> all(` + unorderedStatusesSQL + `),
	       coalesce(cardinality(blockers.unmet), 0) = 0
	from subjects s
	left join blockers on blockers.issue_key = s.key`

func (data *Loaded) readInputs(ctx context.Context, tx pgx.Tx, keys []string, readable Readable) (map[string]*rankInput, error) {
	rows, err := tx.Query(ctx, rankInputs, readable.args(keys)...)
	if err != nil {
		return nil, readFailure(ctx, "read delivery rank inputs", err)
	}
	defer rows.Close()
	inputs := make(map[string]*rankInput, len(keys))
	links := make(map[string][]string)
	for rows.Next() {
		var input rankInput
		var projectSeq, projectRevision, issueSeq, issueRevision int64
		var prerequisites []string
		if err := rows.Scan(&input.base.Issue, &input.base.Project, &input.base.Private, &projectSeq, &projectRevision,
			&input.base.Board, &input.base.CreatedAt, &issueSeq, &issueRevision, &prerequisites,
			&input.standing.Active, &input.standing.Eligible); err != nil {
			return nil, readFailure(ctx, "scan delivery rank inputs", err)
		}
		inputs[input.base.Issue] = &input
		if len(prerequisites) != 0 {
			links[input.base.Issue] = prerequisites
		}
		if data.readSet.Issues != nil {
			data.readIssue(input.base.Issue, issueSeq, issueRevision)
			data.readProject(input.base.Project, projectSeq, projectRevision)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, readFailure(ctx, "read delivery rank inputs", err)
	}
	for dependent, prerequisites := range links {
		for _, key := range prerequisites {
			if prerequisite := inputs[key]; prerequisite != nil {
				prerequisite.lenders = append(prerequisite.lenders, inputs[dependent])
			}
		}
	}
	return inputs, nil
}

func (data *Loaded) readIssue(key string, seq, revision int64) {
	data.readSet.Issues[key], data.revisions.Issues[key] = seq, revision
}

func (data *Loaded) readProject(key string, seq, revision int64) {
	data.readSet.Projects[key], data.revisions.Projects[key] = seq, revision
}

func covers(project string, private bool, visible func(string, bool) bool) bool {
	return !private || (visible != nil && visible(project, private))
}

type Readable struct {
	every    bool
	projects []string
}

var everyProject = Readable{every: true}

func ReadableBy(projects []string) Readable {
	return Readable{projects: projects}
}

func (r Readable) Covers(project string) bool {
	return r.every || slices.Contains(r.projects, project)
}

func (r Readable) args(rest ...any) []any {
	return append([]any{r.every, r.projects}, rest...)
}

const readableProjects = `readable_projects as (
		select p.key, p.visibility = 'private' as private, p.last_seq
		from projects p
		where $1::boolean or p.key = any($2::text[])
	)`

func readFailure(ctx context.Context, operation string, cause error) error {
	if !store.EndedByClient(ctx, cause) {
		slog.ErrorContext(ctx, "dispatch: "+operation, "error", cause)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New(operation + ": database read failed")
}

type rankInput struct {
	base      Base
	standing  Standing
	lenders   []*rankInput
	effective Base
	resolved  bool
	visiting  bool
}

func (input *rankInput) resolve() bool {
	if input.resolved {
		return true
	}
	if input.visiting {
		return false
	}
	input.visiting = true
	effective := input.base
	for _, lender := range input.lenders {
		if !lender.resolve() {
			return false
		}
		effective = Highest(effective, lender.effective)
	}
	input.effective, input.resolved, input.visiting = effective, true, false
	return true
}
