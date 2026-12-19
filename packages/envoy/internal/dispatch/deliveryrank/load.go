package deliveryrank

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MaxCandidates is the combined number of returned, starting and holding keys a caller may ask for.
const MaxCandidates = 2000

const maxClosure = 5000

// ErrTooManyCandidates is a caller error. Callers should check MaxCandidates before opening a snapshot.
var ErrTooManyCandidates = errors.New("too many delivery rank candidate keys")

const (
	RankBound        = "RANK_BOUND"
	RankInputMissing = "RANK_INPUT_MISSING"
)

// Unread is why a complete rank decision could not be read.
type Unread struct {
	Code   string `json:"code" enum:"RANK_BOUND,RANK_INPUT_MISSING"`
	Reason string `json:"reason"`
}

// Loaded holds the inputs of one decision. When Unread is set, it holds no ranking inputs.
type Loaded struct {
	Setting Setting
	Unread  *Unread

	candidates   map[string]Candidate
	readSet      ReadSet
	revisions    ReadSet
	hiddenInputs bool
}

// Load reads the ranking inputs for the exact returned, starting and holding keys. The
// caller opens tx with pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}.
// The caller also validates the key syntax, uniqueness and MaxCandidates. visible is asked of
// every project, public or private; a nil one sees every public project and no private one.
// Hidden inputs still affect rank.
func Load(ctx context.Context, tx pgx.Tx, project string, returned, starting, holding []string, visible func(project string, private bool) bool) (Loaded, error) {
	return load(ctx, tx, project, returned, starting, holding, visible, maxClosure)
}

func load(ctx context.Context, tx pgx.Tx, project string, returned, starting, holding []string, visible func(string, bool) bool, closureLimit int) (Loaded, error) {
	if len(returned)+len(starting)+len(holding) > MaxCandidates {
		return Loaded{}, ErrTooManyCandidates
	}
	// A holder can also be in the line. Read each issue only once.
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
	var setting string
	var private bool
	var seq, revision int64
	err := tx.QueryRow(ctx, `
		select `+SettingColumn+`, p.visibility = 'private', p.last_seq, `+store.ProjectRankRevisionOf("p.key")+`,
		       (select count(*) from issues i where i.project_key = p.key and i.key = any($2))
		from projects p`+SettingJoin+`
		where p.key = $1
	`, project, keys).Scan(&setting, &private, &seq, &revision, &found)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Loaded{}, readFailure(ctx, "read delivery rank candidates", err)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return unread(RankInputMissing, "the requested project was not found"), nil
	}
	if found != len(keys) {
		return unread(RankInputMissing, "one or more requested issues were not found in the requested project"), nil
	}
	mode, err := ParseSetting(setting)
	if err != nil {
		return Loaded{}, readFailure(ctx, "read the delivery rank setting", err)
	}
	data := Loaded{
		Setting:   mode,
		readSet:   ReadSet{Issues: map[string]int64{}, Projects: map[string]int64{}},
		revisions: ReadSet{Issues: map[string]int64{}, Projects: map[string]int64{}},
	}
	if data.sees(project, private, visible) {
		data.readProject(project, seq, revision)
	}
	if len(keys) == 0 {
		return data, nil
	}
	closure, refusal, err := readClosure(ctx, tx, keys, closureLimit)
	if err != nil {
		return Loaded{}, err
	}
	if refusal != nil {
		return Loaded{Unread: refusal}, nil
	}
	inputKeys := append(keys, closure...)
	inputs, refusal, err := data.readInputs(ctx, tx, inputKeys, visible)
	if err != nil {
		return Loaded{}, err
	}
	if refusal != nil {
		return Loaded{Unread: refusal}, nil
	}
	if err := data.readPriorityRevisions(ctx, tx, inputKeys, visible); err != nil {
		return Loaded{}, err
	}
	data.candidates = make(map[string]Candidate, len(keys))
	for _, key := range keys {
		issue := inputs[key]
		if !issue.resolve() {
			return unread(RankBound, "the delivery rank dependency closure contains a cycle"), nil
		}
		data.candidates[key] = Candidate{Base: issue.base, Effective: issue.effective}
	}
	return data, nil
}

func unread(code, reason string) Loaded {
	return Loaded{Unread: &Unread{Code: code, Reason: reason}}
}

const closureQuery = `
		with recursive unfinished_links as not materialized (
			select l.issue_key, l.target_key
			from issue_links l
			join issues i on i.key = l.issue_key and i.status <> 'done'
			join issues target on target.key = l.target_key and target.status <> 'done'
			where l.kind = 'blocked_by'
		), closure(key) as (
			select issue_key from unfinished_links where target_key = any($1)
			union
			select l.issue_key from closure c join unfinished_links l on l.target_key = c.key
		)
		select array(select key from closure limit $2)
`

// readClosure follows unfinished dependents from the candidates. It counts a
// key once, including a candidate reached by a dependency path.
func readClosure(ctx context.Context, tx pgx.Tx, candidates []string, limit int) ([]string, *Unread, error) {
	var closure []string
	if err := tx.QueryRow(ctx, closureQuery, candidates, limit+1).Scan(&closure); err != nil {
		return nil, nil, readFailure(ctx, "read the delivery rank dependency closure", err)
	}
	if len(closure) > limit {
		return nil, &Unread{Code: RankBound, Reason: "the dependency closure exceeds the delivery rank issue limit"}, nil
	}
	return closure, nil, nil
}

var rankInputs = `
	with recursive subjects as (select distinct unnest($1::text[]) as key), ` + refs.IssuePriorityTermsOver("subjects", "priority_resolved") + `,
	unfinished_priority as (
		select start from priority_resolved_chain
		where depth = $2 and priority is null and parent_key is not null
	),
	prerequisites as (
		select l.issue_key, array_agg(l.target_key) as keys
		from subjects s join issue_links l on l.issue_key = s.key and l.kind = 'blocked_by'
		join subjects t on t.key = l.target_key
		group by l.issue_key
	)
	select i.key, p.key, ` + SettingColumn + `, p.visibility = 'private',
	       p.last_seq, ` + store.ProjectRankRevisionOf("p.key") + `, ` + refs.IssuePriorityResolved + `, i.rank, i.status, i.last_seq, ` + store.IssueRankRevisionOf("i.key") + `,
	       unfinished_priority.start is not null, coalesce(prerequisites.keys, '{}')
	from subjects s join issues i on i.key = s.key join projects p on p.key = i.project_key` + SettingJoin + `
	` + refs.IssuePriorityJoin + `
	left join unfinished_priority on unfinished_priority.start = i.key
	left join prerequisites on prerequisites.issue_key = i.key and i.status <> 'done'`

func (data *Loaded) readInputs(ctx context.Context, tx pgx.Tx, keys []string, visible func(string, bool) bool) (map[string]*rankInput, *Unread, error) {
	rows, err := tx.Query(ctx, rankInputs, keys, refs.IssueDepthCap)
	if err != nil {
		return nil, nil, readFailure(ctx, "read delivery rank inputs", err)
	}
	defer rows.Close()
	inputs := make(map[string]*rankInput, len(keys))
	links := make(map[string][]string)
	for rows.Next() {
		var input rankInput
		var setting string
		var private, priorityTooDeep bool
		var projectSeq, projectRevision, issueSeq, issueRevision int64
		var prerequisites []string
		if err := rows.Scan(&input.base.Issue, &input.base.Project, &setting, &private,
			&projectSeq, &projectRevision, &input.base.Priority, &input.base.Board, &input.status, &issueSeq, &issueRevision,
			&priorityTooDeep, &prerequisites); err != nil {
			return nil, nil, readFailure(ctx, "scan delivery rank inputs", err)
		}
		if priorityTooDeep {
			return nil, &Unread{Code: RankBound, Reason: "a priority source exceeds the delivery rank depth limit"}, nil
		}
		input.base.Setting, err = ParseSetting(setting)
		if err != nil {
			return nil, nil, readFailure(ctx, "read a delivery rank input setting", err)
		}
		inputs[input.base.Issue] = &input
		if len(prerequisites) != 0 {
			links[input.base.Issue] = prerequisites
		}
		// The issue its priority comes from is read with the rest of its chain
		// (readPriorityRevisions).
		if data.sees(input.base.Project, private, visible) {
			data.readIssue(input.base.Issue, issueSeq, issueRevision)
			data.readProject(input.base.Project, projectSeq, projectRevision)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, readFailure(ctx, "read delivery rank inputs", err)
	}
	for dependent, prerequisites := range links {
		for _, key := range prerequisites {
			if prerequisite := inputs[key]; prerequisite.status != "done" {
				prerequisite.lenders = append(prerequisite.lenders, inputs[dependent])
			}
		}
	}
	return inputs, nil, nil
}

// priorityRevisions is readPriorityRevisions' query: each issue of the priority walk, with its
// project.
var priorityRevisions = `with recursive subjects as (select distinct unnest($1::text[]) as key), ` +
	refs.IssuePriorityTermsOver("subjects", "priority_resolved") + `
		select distinct i.key, i.last_seq, ` + store.IssueRankRevisionOf("i.key") + `, p.key, p.visibility = 'private',
		       p.last_seq, ` + store.ProjectRankRevisionOf("p.key") + `
		from priority_resolved_chain chain
		join issues i on i.key = chain.key
		join projects p on p.key = i.project_key`

// readPriorityRevisions keeps every ancestor the priority walk read, including intermediate
// ancestors that do not supply a priority. A later parent or priority change on any can move it.
func (data *Loaded) readPriorityRevisions(ctx context.Context, tx pgx.Tx, keys []string, visible func(string, bool) bool) error {
	rows, err := tx.Query(ctx, priorityRevisions, keys)
	if err != nil {
		return readFailure(ctx, "read priority revision inputs", err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue, project string
		var private bool
		var seq, revision, projectSeq, projectRevision int64
		if err := rows.Scan(&issue, &seq, &revision, &project, &private, &projectSeq, &projectRevision); err != nil {
			return readFailure(ctx, "scan priority revision inputs", err)
		}
		if data.sees(project, private, visible) {
			data.readIssue(issue, seq, revision)
			data.readProject(project, projectSeq, projectRevision)
		}
	}
	if err := rows.Err(); err != nil {
		return readFailure(ctx, "read priority revision inputs", err)
	}
	return nil
}

// readIssue records a visible issue the decision read: its whole-issue sequence in the read set,
// which a daemon of today compares, and its rank revision beside it.
func (data *Loaded) readIssue(key string, seq, revision int64) {
	data.readSet.Issues[key], data.revisions.Issues[key] = seq, revision
}

// readProject records a visible project the decision read, as readIssue records an issue.
func (data *Loaded) readProject(key string, seq, revision int64) {
	data.readSet.Projects[key], data.revisions.Projects[key] = seq, revision
}

// sees reports whether the caller sees project: visible's answer, asked of every project, public
// or private, since a caller's viewer may see only some public projects; with no visible, every
// public project and no private one.
func (data *Loaded) sees(project string, private bool, visible func(string, bool) bool) bool {
	if visible == nil && private || visible != nil && !visible(project, private) {
		data.hiddenInputs = true
		return false
	}
	return true
}

// A driver error can contain data from a hidden row. Never pass it to the caller.
func readFailure(ctx context.Context, operation string, cause error) error {
	slog.ErrorContext(ctx, "dispatch: "+operation, "error", cause)
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New(operation + ": database read failed")
}

type rankInput struct {
	base      Base
	status    string
	lenders   []*rankInput
	effective Effective
	visiting  bool // Reaching an issue still being resolved means there is a cycle.
}

func (input *rankInput) resolve() bool {
	if input.visiting {
		return false
	}
	if input.effective != nil {
		return true
	}
	if len(input.lenders) == 0 {
		input.effective = Effective{input.base}
		return true
	}
	input.visiting = true
	ranks := map[string]Base{input.base.Issue: input.base}
	for _, lender := range input.lenders {
		if !lender.resolve() {
			return false
		}
		for _, rank := range lender.effective {
			ranks[rank.Issue] = rank
		}
	}
	input.effective = Normalize(slices.Collect(maps.Values(ranks)))
	input.visiting = false
	return true
}
