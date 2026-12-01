package deliveryrank

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// MaxCandidates is the combined number of returned and starting keys a caller may ask for.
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
	hiddenInputs bool
}

// Load reads the ranking inputs for the exact returned and starting keys. The
// caller opens tx with pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}.
// The caller also validates the key syntax, uniqueness and MaxCandidates. A nil
// visibility rule covers only public projects. Hidden inputs still affect rank.
func Load(ctx context.Context, tx pgx.Tx, project string, returned, starting []string, visible func(project string, private bool) bool) (Loaded, error) {
	return load(ctx, tx, project, returned, starting, visible, maxClosure)
}

func load(ctx context.Context, tx pgx.Tx, project string, returned, starting []string, visible func(string, bool) bool, closureLimit int) (Loaded, error) {
	if len(returned)+len(starting) > MaxCandidates {
		return Loaded{}, ErrTooManyCandidates
	}
	keys := slices.Concat(returned, starting)
	var found []string
	var setting string
	var private bool
	var seq int64
	err := tx.QueryRow(ctx, `
		select coalesce(p.rank_order, 'priority_first'), p.visibility = 'private', p.last_seq,
		       array(select i.key from issues i where i.project_key = p.key and i.key = any($2))
		from projects p where p.key = $1
	`, project, keys).Scan(&setting, &private, &seq, &found)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Loaded{}, readFailure(ctx, "read delivery rank candidates")
	}
	if len(found) != len(keys) || errors.Is(err, pgx.ErrNoRows) {
		present := make(map[string]bool, len(found))
		for _, key := range found {
			present[key] = true
		}
		missing := make([]string, 0, len(keys)-len(found))
		for _, key := range keys {
			if !present[key] {
				missing = append(missing, key)
			}
		}
		reason := "the requested project was not found"
		if len(missing) != 0 {
			reason = "not issues of the requested project: " + strings.Join(missing, ", ")
		}
		return unread(RankInputMissing, reason), nil
	}
	mode, err := ParseSetting(setting)
	if err != nil {
		return Loaded{}, readFailure(ctx, "read the delivery rank setting")
	}
	data := Loaded{
		Setting: mode,
		readSet: ReadSet{Issues: map[string]int64{}, Projects: map[string]int64{}},
	}
	if data.sees(project, private, visible) {
		data.readSet.Projects[project] = seq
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
	inputs, refusal, err := data.readInputs(ctx, tx, append(keys, closure...), visible)
	if err != nil {
		return Loaded{}, err
	}
	if refusal != nil {
		return Loaded{Unread: refusal}, nil
	}
	data.candidates = make(map[string]Candidate, len(keys))
	for _, key := range keys {
		issue := inputs[key]
		if !issue.resolve(0) {
			return Loaded{Unread: dependencyDepthBound()}, nil
		}
		data.candidates[key] = Candidate{Base: issue.base, Effective: issue.effective}
	}
	return data, nil
}

func unread(code, reason string) Loaded {
	return Loaded{Unread: &Unread{Code: code, Reason: reason}}
}

func dependencyDepthBound() *Unread {
	return &Unread{Code: RankBound, Reason: "the dependency chain exceeds the delivery rank depth limit"}
}

// readClosure visits each layer once and stops when its new keys would exceed
// the count limit. A key reached by several paths counts once. The rank graph
// checks for long paths that reach keys already visited by a shorter path.
func readClosure(ctx context.Context, tx pgx.Tx, candidates []string, limit int) ([]string, *Unread, error) {
	closure := []string{}
	frontier := candidates
	for depth := 1; len(frontier) != 0; depth++ {
		var next []string
		if err := tx.QueryRow(ctx, `
			select array(
				select distinct l.issue_key
				from issue_links l
				join issues i on i.key = l.issue_key and i.status <> 'done'
				join issues target on target.key = l.target_key and target.status <> 'done'
				where l.kind = 'blocked_by' and l.target_key = any($1) and not (l.issue_key = any($2))
				limit $3
			)
		`, frontier, closure, limit-len(closure)+1).Scan(&next); err != nil {
			return nil, nil, readFailure(ctx, "read the delivery rank dependency closure")
		}
		if len(next) > limit-len(closure) {
			return nil, &Unread{Code: RankBound, Reason: "the dependency closure exceeds the delivery rank issue limit"}, nil
		}
		if len(next) != 0 && depth > refs.IssueDepthCap {
			return nil, dependencyDepthBound(), nil
		}
		closure = append(closure, next...)
		frontier = next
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
	select i.key, p.key, coalesce(p.rank_order, 'priority_first'), p.visibility = 'private',
	       p.last_seq, ` + refs.IssuePriorityResolved + `, i.rank, i.status, i.last_seq,
	       source.key, source.project_key, source.last_seq, coalesce(source_project.visibility = 'private', false),
	       unfinished_priority.start is not null, coalesce(prerequisites.keys, '{}')
	from subjects s join issues i on i.key = s.key join projects p on p.key = i.project_key
	` + refs.IssuePriorityJoin + `
	left join unfinished_priority on unfinished_priority.start = i.key
	left join prerequisites on prerequisites.issue_key = i.key and i.status <> 'done'
	left join issues source on source.key = ` + refs.IssuePrioritySource + `
	left join projects source_project on source_project.key = source.project_key`

func (data *Loaded) readInputs(ctx context.Context, tx pgx.Tx, keys []string, visible func(string, bool) bool) (map[string]*rankInput, *Unread, error) {
	rows, err := tx.Query(ctx, rankInputs, keys, refs.IssueDepthCap)
	if err != nil {
		return nil, nil, readFailure(ctx, "read delivery rank inputs")
	}
	defer rows.Close()
	inputs := make(map[string]*rankInput, len(keys))
	links := make(map[string][]string)
	for rows.Next() {
		var input rankInput
		var setting string
		var private, sourcePrivate, priorityTooDeep bool
		var projectSeq, issueSeq int64
		var sourceKey, sourceProject *string
		var sourceSeq *int64
		var prerequisites []string
		if err := rows.Scan(&input.base.Issue, &input.base.Project, &setting, &private,
			&projectSeq, &input.base.Priority, &input.base.Board, &input.status, &issueSeq,
			&sourceKey, &sourceProject, &sourceSeq, &sourcePrivate, &priorityTooDeep, &prerequisites); err != nil {
			return nil, nil, readFailure(ctx, "scan delivery rank inputs")
		}
		if priorityTooDeep {
			return nil, &Unread{Code: RankBound, Reason: "a priority source exceeds the delivery rank depth limit"}, nil
		}
		input.base.Setting, err = ParseSetting(setting)
		if err != nil {
			return nil, nil, readFailure(ctx, "read a delivery rank input setting")
		}
		inputs[input.base.Issue] = &input
		if len(prerequisites) != 0 {
			links[input.base.Issue] = prerequisites
		}
		if data.sees(input.base.Project, private, visible) {
			data.readSet.Issues[input.base.Issue] = issueSeq
			data.readSet.Projects[input.base.Project] = projectSeq
		}
		if sourceKey != nil && data.sees(*sourceProject, sourcePrivate, visible) {
			data.readSet.Issues[*sourceKey] = *sourceSeq
		}
	}
	if rows.Err() != nil {
		return nil, nil, readFailure(ctx, "read delivery rank inputs")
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

func (data *Loaded) sees(project string, private bool, visible func(string, bool) bool) bool {
	if private && (visible == nil || !visible(project, private)) {
		data.hiddenInputs = true
		return false
	}
	return true
}

// A driver error can contain data from a hidden row. Never pass it to the caller.
func readFailure(ctx context.Context, operation string) error {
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
	depth     int  // Longest unfinished path from this issue to a lender.
	visiting  bool // A cycle cannot have a bounded depth.
}

func (input *rankInput) resolve(depth int) bool {
	if depth > refs.IssueDepthCap || input.visiting {
		return false
	}
	if input.effective != nil {
		return depth+input.depth <= refs.IssueDepthCap
	}
	if len(input.lenders) == 0 {
		input.effective = Effective{input.base}
		return true
	}
	input.visiting = true
	ranks := map[string]Base{input.base.Issue: input.base}
	for _, lender := range input.lenders {
		if !lender.resolve(depth + 1) {
			return false
		}
		input.depth = max(input.depth, lender.depth+1)
		for _, rank := range lender.effective {
			ranks[rank.Issue] = rank
		}
	}
	input.effective = Normalize(slices.Collect(maps.Values(ranks)))
	input.visiting = false
	return true
}
