package deliveryrank

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MaxCandidates is the number of keys a caller may ask for: the combined returned, starting and
// holding keys of a per-project decision, or the issues of an order across projects.
const MaxCandidates = 2000

// MaxClosure is the most issues a read follows in the unfinished dependency closure of its keys.
// Past it, the read answers RankBound.
const MaxClosure = 5000

// ErrTooManyCandidates is a caller error. Callers should check MaxCandidates before opening a snapshot.
var ErrTooManyCandidates = errors.New("too many delivery rank candidate keys")

const (
	RankBound        = "RANK_BOUND"
	RankInputMissing = "RANK_INPUT_MISSING"
)

// The reasons of an unread rank that a whole read and a read of one key share.
const (
	closureBoundReason = "the dependency closure exceeds the delivery rank issue limit"
	cycleReason        = "the delivery rank dependency closure contains a cycle"
)

// Unread is why a complete rank decision could not be read.
type Unread struct {
	Code   string `json:"code" enum:"RANK_BOUND,RANK_INPUT_MISSING"`
	Reason string `json:"reason"`
}

// Loaded holds the inputs of one decision. When Unread is set, it holds no ranking inputs.
type Loaded struct {
	Unread *Unread

	ranked       map[string]Ranked
	readSet      ReadSet
	revisions    ReadSet
	explanation  *rankExplanation // Only LoadAcross retains its graph for the answer.
	stackLending []StackLending   // Only LoadAcross reads the stack lending to its keys.
}

// Load reads the ranking inputs for the exact returned, starting and holding keys of one
// project. It reads only the issues of the projects that readable covers, as LoadAcross does. An
// issue of a different project lends no rank and is not in the read set, as if it did not exist.
// When readable does not cover project, Load answers as for a project that does not exist. The
// caller opens tx with store.Pool.Snapshot or store.SnapshotOn, a repeatable-read read-only
// transaction. The caller also validates the key syntax, uniqueness and MaxCandidates.
func Load(ctx context.Context, tx pgx.Tx, project string, returned, starting, holding []string, readable Readable) (Loaded, error) {
	return load(ctx, tx, project, returned, starting, holding, readable, MaxClosure)
}

func load(ctx context.Context, tx pgx.Tx, project string, returned, starting, holding []string, readable Readable, closureLimit int) (Loaded, error) {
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
	var seq, revision int64
	err := tx.QueryRow(ctx, `
		with `+readableProjects+`
		select p.last_seq, `+store.ProjectRankRevisionOf("p.key")+`,
		       (select count(*) from issues i where i.project_key = p.key and i.key = any($4))
		from readable_projects p where p.key = $3
	`, readable.args(project, keys)...).Scan(&seq, &revision, &found)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Loaded{}, readFailure(ctx, "read delivery rank candidates", err)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return unread(RankInputMissing, "the requested project was not found"), nil
	}
	if found != len(keys) {
		return unread(RankInputMissing, "one or more requested issues were not found in the requested project"), nil
	}
	data := newLoaded()
	data.readProject(project, seq, revision)
	return data.rank(ctx, tx, keys, readable, closureLimit)
}

// LoadAcross reads the ranking inputs for exact keys of any projects, with the bounds and the
// snapshot rules of Load, from the issues of the projects readable covers alone. It also retains
// the dependency graph and reads its nearest readable done dependents for rank explanations, and
// the merge window's stored stack lending to its keys (readStackLending) in the same snapshot.
// An issue of any other project is no input, as if it did not exist: a key of it answers exactly
// as a key no issue holds, it lends no rank through any link of a chain, and a stack lending of
// its upper layer is not read. The caller validates the key syntax, uniqueness and MaxCandidates.
func LoadAcross(ctx context.Context, tx pgx.Tx, keys []string, readable Readable) (Loaded, error) {
	return loadAcross(ctx, tx, keys, readable, MaxClosure)
}

func loadAcross(ctx context.Context, tx pgx.Tx, keys []string, readable Readable, closureLimit int) (Loaded, error) {
	if len(keys) > MaxCandidates {
		return Loaded{}, ErrTooManyCandidates
	}
	var found int
	if err := tx.QueryRow(ctx, `
		with `+readableProjects+`
		select count(*) from issues i join readable_projects p on p.key = i.project_key
		where i.key = any($3)
	`, readable.args(keys)...).Scan(&found); err != nil {
		return Loaded{}, readFailure(ctx, "read delivery rank candidates", err)
	}
	if found != len(keys) {
		return unread(RankInputMissing, "one or more requested issues were not found"), nil
	}
	data := newLoaded()
	data.explanation = &rankExplanation{}
	data, err := data.rank(ctx, tx, keys, readable, closureLimit)
	if err != nil || data.Unread != nil || len(keys) == 0 {
		return data, err
	}
	if err := data.explanation.readDone(ctx, tx, readable); err != nil {
		return Loaded{}, err
	}
	var refusal *Unread
	if data.stackLending, refusal, err = readStackLending(ctx, tx, keys, readable, closureLimit); err != nil {
		return Loaded{}, err
	}
	if refusal != nil {
		return Loaded{Unread: refusal}, nil
	}
	return data, nil
}

// Each holds the rank of each key of a LoadEach: Ranked holds each key whose rank was read, and
// Unread every other key with why its rank was not read. A key is in exactly one of them.
type Each struct {
	Ranked map[string]Ranked
	Unread map[string]Unread
}

// LoadEach reads the rank of each of exact keys of any projects, with the bounds and the
// snapshot rules of LoadAcross, but it answers an unread rank for each key on its own, so a key
// whose rank cannot be read leaves every other key ranked: a key no issue holds, or of a project
// the visibility rule does not cover, is RankInputMissing; a key whose own unfinished dependency
// closure exceeds the bound, or holds a cycle, is RankBound. Where the closure of every key
// together exceeds the bound, each key's closure is read on its own, within the same bound. The
// caller validates the key syntax, uniqueness and MaxCandidates.
func LoadEach(ctx context.Context, tx pgx.Tx, keys []string, visible func(project string, private bool) bool) (Each, error) {
	return loadEach(ctx, tx, keys, visible, MaxClosure)
}

func loadEach(ctx context.Context, tx pgx.Tx, keys []string, visible func(string, bool) bool, closureLimit int) (Each, error) {
	if len(keys) > MaxCandidates {
		return Each{}, ErrTooManyCandidates
	}
	rows, err := tx.Query(ctx, `
		select i.key, p.key, p.visibility = 'private'
		from issues i join projects p on p.key = i.project_key
		where i.key = any($1)
	`, keys)
	if err != nil {
		return Each{}, readFailure(ctx, "read delivery rank candidates", err)
	}
	defer rows.Close()
	held := make(map[string]bool, len(keys))
	for rows.Next() {
		var key, project string
		var private bool
		if err := rows.Scan(&key, &project, &private); err != nil {
			return Each{}, readFailure(ctx, "scan delivery rank candidates", err)
		}
		held[key] = covers(project, private, visible)
	}
	if err := rows.Err(); err != nil {
		return Each{}, readFailure(ctx, "read delivery rank candidates", err)
	}
	each := Each{Ranked: make(map[string]Ranked, len(keys)), Unread: map[string]Unread{}}
	found := make([]string, 0, len(keys))
	for _, key := range keys {
		if held[key] {
			found = append(found, key)
		} else {
			each.Unread[key] = Unread{Code: RankInputMissing, Reason: "the issue was not found"}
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

// add puts each of keys in Ranked where ranked holds it, and in Unread, for a cycle, where not.
func (each Each) add(keys []string, ranked map[string]Ranked) {
	for _, key := range keys {
		if r, ok := ranked[key]; ok {
			each.Ranked[key] = r
		} else {
			each.Unread[key] = Unread{Code: RankBound, Reason: cycleReason}
		}
	}
}

func newLoaded() Loaded {
	return Loaded{
		readSet:   ReadSet{Issues: map[string]int64{}, Projects: map[string]int64{}},
		revisions: ReadSet{Issues: map[string]int64{}, Projects: map[string]int64{}},
	}
}

func unread(code, reason string) Loaded {
	return Loaded{Unread: &Unread{Code: code, Reason: reason}}
}

// rank reads the unfinished dependency closure of keys and each key's own and effective rank, from
// the issues of the projects readable covers alone, and records each input in the read set. A
// closure past the bound, or a cycle in any key's closure, makes the whole decision unread.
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

// resolveRanks reads the unfinished dependency closure of keys and resolves each key's own and
// effective rank, from the issues of the projects readable covers alone. It answers the closure's
// refusal where the closure exceeds closureLimit, and else the rank of each key but those whose
// closure holds a cycle.
func (data *Loaded) resolveRanks(ctx context.Context, tx pgx.Tx, keys []string, readable Readable, closureLimit int) (map[string]Ranked, *Unread, error) {
	closure, refusal, err := readClosure(ctx, tx, keys, readable, closureLimit)
	if err != nil || refusal != nil {
		return nil, refusal, err
	}
	inputs, err := data.readInputs(ctx, tx, slices.Concat(keys, closure), readable)
	if err != nil {
		return nil, nil, err
	}
	ranked := make(map[string]Ranked, len(keys))
	for _, key := range keys {
		// A failed resolve leaves visiting set only on inputs that reach the cycle, so a later key
		// that reaches one of them fails too, and every other key resolves.
		if input := inputs[key]; input.resolve() {
			ranked[key] = Ranked{Own: input.base, Effective: input.effective}
		}
	}
	if data.explanation != nil {
		data.explanation.inputs = inputs
	}
	return ranked, nil, nil
}

// readClosure follows unfinished dependents from the candidates, each an issue of a project
// readable covers: a link counts only where its dependent is readable, so no rank passes from or
// through an issue of another project. It counts a key once, including a candidate reached by a
// dependency path.
func readClosure(ctx context.Context, tx pgx.Tx, candidates []string, readable Readable, limit int) ([]string, *Unread, error) {
	var closure []string
	if err := tx.QueryRow(ctx, `
		with recursive `+readableProjects+`, unfinished_links as not materialized (
			select l.issue_key, l.target_key
			from issue_links l
			join issues i on i.key = l.issue_key and i.status <> 'done'
			join readable_projects p on p.key = i.project_key
			join issues target on target.key = l.target_key and target.status <> 'done'
			where l.kind = 'blocked_by'
		), closure(key) as (
			select issue_key from unfinished_links where target_key = any($3)
			union
			select l.issue_key from closure c join unfinished_links l on l.target_key = c.key
		)
		select array(select key from closure limit $4)
	`, readable.args(candidates, limit+1)...).Scan(&closure); err != nil {
		return nil, nil, readFailure(ctx, "read the delivery rank dependency closure", err)
	}
	if len(closure) > limit {
		return nil, &Unread{Code: RankBound, Reason: closureBoundReason}, nil
	}
	return closure, nil, nil
}

// rankInputs reads each subject of a project readable covers: its own rank, whether its project is
// private, its sequences, rank revisions and its project's, and, for an unfinished subject, the
// subjects it is blocked by. Its arguments are Readable's (Readable.args), then the subjects' keys.
var rankInputs = `
	with ` + readableProjects + `,
	subjects as (
		select i.key, i.project_key, p.private, p.last_seq as project_seq,
		       ` + store.ProjectRankRevisionOf("p.key") + ` as project_revision,
		       i.rank, i.created_at, i.status, i.last_seq, ` + store.IssueRankRevisionOf("i.key") + ` as revision
		from issues i join readable_projects p on p.key = i.project_key
		where i.key = any($3::text[])
	),
	prerequisites as (
		select l.issue_key, array_agg(l.target_key) as keys
		from subjects s join issue_links l on l.issue_key = s.key and l.kind = 'blocked_by'
		join subjects t on t.key = l.target_key
		group by l.issue_key
	)
	select s.key, s.project_key, s.private, s.project_seq, s.project_revision, s.rank, s.created_at, s.status,
	       s.last_seq, s.revision, coalesce(prerequisites.keys, '{}')
	from subjects s left join prerequisites on prerequisites.issue_key = s.key and s.status <> 'done'`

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
			&input.base.Board, &input.base.CreatedAt, &input.status, &issueSeq, &issueRevision, &prerequisites); err != nil {
			return nil, readFailure(ctx, "scan delivery rank inputs", err)
		}
		inputs[input.base.Issue] = &input
		if len(prerequisites) != 0 {
			links[input.base.Issue] = prerequisites
		}
		// A load that answers no read set (loadEach) holds no maps to record one in.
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
			if prerequisite := inputs[key]; prerequisite.status != "done" {
				prerequisite.lenders = append(prerequisite.lenders, inputs[dependent])
			}
		}
	}
	return inputs, nil
}

// readIssue records an issue the decision read: its whole-issue sequence in the read set, which a
// daemon compares, and its rank revision beside it.
func (data *Loaded) readIssue(key string, seq, revision int64) {
	data.readSet.Issues[key], data.revisions.Issues[key] = seq, revision
}

// readProject records a project the decision read, as readIssue records an issue.
func (data *Loaded) readProject(key string, seq, revision int64) {
	data.readSet.Projects[key], data.revisions.Projects[key] = seq, revision
}

// covers is the visibility rule of LoadEach for a requested key: a nil rule covers only public
// projects.
func covers(project string, private bool, visible func(string, bool) bool) bool {
	return !private || (visible != nil && visible(project, private))
}

// Readable is the set of projects that a read takes its inputs from. An issue of a different
// project is not an input of that read, as if it did not exist, and its row does not leave the
// database: readableProjects states this rule for each query of the read. Load and LoadAcross
// read the projects that the caller sees (ReadableBy). LoadEach reads every project
// (everyProject), because Dispatch's own process reads for the merge window. The zero value reads
// no project. When Postgres row security decides what a caller reads, it replaces this rule.
type Readable struct {
	every    bool
	projects []string
}

// everyProject is the Readable of a read whose inputs are every issue.
var everyProject = Readable{every: true}

// ReadableBy returns a Readable for exactly projects. Callers pass the scope resolved by
// Dispatch's project access rule. A public project outside that scope, for example one a
// restricted member is not on, is not readable.
func ReadableBy(projects []string) Readable {
	return Readable{projects: projects}
}

// Covers reports whether r reads project. It decides as readableProjects does.
func (r Readable) Covers(project string) bool {
	return r.every || slices.Contains(r.projects, project)
}

// args is the arguments of a query that joins readableProjects: whether r reads every project
// and the projects it reads, then rest.
func (r Readable) args(rest ...any) []any {
	return append([]any{r.every, r.projects}, rest...)
}

// readableProjects is Readable in SQL, the common table expression readable_projects: each project
// a read reads, with whether it is private and its sequence. Its arguments are the first two of each
// query that joins it (Readable.args).
const readableProjects = `readable_projects as (
		select p.key, p.visibility = 'private' as private, p.last_seq
		from projects p
		where $1::boolean or p.key = any($2::text[])
	)`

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
	lenders   []*rankInput // The unfinished issues blocked by this one.
	effective Base
	resolved  bool
	visiting  bool // Reaching an issue still being resolved means there is a cycle.
}

// resolve sets the effective rank: the highest of the input's own rank and each lender's
// effective rank, so a rank passes through every unfinished link of a chain.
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
