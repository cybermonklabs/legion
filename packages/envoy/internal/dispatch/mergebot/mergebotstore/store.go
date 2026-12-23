package mergebotstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Store implements the bot's group/outcome, staging, tree-check and report dependencies. broker
// appends and publishes the merge_bot.group_recorded of each group it records (RecordGroup).
type Store struct {
	pool   *store.Pool
	broker *events.Broker
}

var _ mergebot.Store = (*Store)(nil)
var _ mergebot.BotStore = (*Store)(nil)
var _ mergebot.StagingStore = (*Store)(nil)

// New returns the Store on pool, appending its events through a broker of its own, which no reader
// in the process subscribes to: the outbox still publishes each event it appends, from the log. A
// server's store takes the server's broker (WithEvents), so its readers hear each event at once.
func New(pool *store.Pool) *Store { return &Store{pool: pool, broker: events.NewBroker()} }

// WithEvents is s appending and publishing its events through broker; a nil broker keeps s's own.
func (s *Store) WithEvents(broker *events.Broker) *Store {
	if broker == nil {
		return s
	}
	return &Store{pool: s.pool, broker: broker}
}

// GroupRecordedEventType is the event RecordGroup appends with each group it records, in the
// record's transaction, on each project that names the group's repository
// (events.RepositoryProjects). It carries the group's pull requests by number alone, and no rank:
// a rank names an issue, which a reader of one of those projects may not see. It is quiet
// (events.Quiet).
const GroupRecordedEventType = "merge_bot.group_recorded"

// GroupRecordedPayload is a merge_bot.group_recorded's payload: the group's repository, id,
// judgement, pass time and mode; each member by number with the member it is stacked on (0 for
// none); and each pull request the group leaves out because it waits for a layer below it
// (LeftOutWaitsForLayer), with that lower layer, Behind. Each group is the whole set at its pass,
// so a pull request that waited in one group and waits in no later one stopped waiting at that
// group. Groups are in the order of their judgements, then their pass times (LastGroup's order),
// and never of their pass times alone: two replicas' clocks can disagree, and two groups of one
// time are two groups.
type GroupRecordedPayload struct {
	Repo      string                `json:"repo"`
	Group     uuid.UUID             `json:"group"`
	Judgement int64                 `json:"judgement"`
	PassAt    time.Time             `json:"pass_at"`
	Mode      string                `json:"mode"`
	Members   []GroupRecordedMember `json:"members"`
	Waits     []GroupRecordedWait   `json:"waits"`
}

// GroupRecordedMember is one member of a recorded group: its number, and the member it is stacked
// on, 0 for none.
type GroupRecordedMember struct {
	Number int `json:"number"`
	Lower  int `json:"lower"`
}

// GroupRecordedWait is one pull request a recorded group leaves out behind the lower layer it waits
// for.
type GroupRecordedWait struct {
	Number int `json:"number"`
	Behind int `json:"behind"`
}

// groupRecordedPayloadOf is g as its merge_bot.group_recorded carries it.
func groupRecordedPayloadOf(g mergebot.Group) GroupRecordedPayload {
	payload := GroupRecordedPayload{Repo: g.Repo, Group: g.ID, Judgement: g.Judgement, PassAt: g.PassAt.UTC(), Mode: g.Mode,
		Members: make([]GroupRecordedMember, len(g.Members)), Waits: []GroupRecordedWait{}}
	for i, member := range g.Members {
		payload.Members[i] = GroupRecordedMember{Number: member.Number, Lower: member.Lower}
	}
	for _, left := range g.LeftOut {
		if left.Reason == mergebot.LeftOutWaitsForLayer {
			payload.Waits = append(payload.Waits, GroupRecordedWait{Number: left.Number, Behind: left.Behind})
		}
	}
	return payload
}

// memberRow is one mergebot.Member as merge_bot_groups.members keeps it.
type memberRow struct {
	Number int     `json:"number"`
	Head   string  `json:"head"`
	Rank   rankRow `json:"rank"`
	Lower  int     `json:"lower,omitempty"`
}

func memberRowsOf(members []mergebot.Member) []memberRow {
	rows := make([]memberRow, len(members))
	for i, m := range members {
		rows[i] = memberRow{Number: m.Number, Head: m.Head, Rank: rankRowOf(m.Rank), Lower: m.Lower}
	}
	return rows
}

func membersOf(rows []memberRow) []mergebot.Member {
	members := make([]mergebot.Member, len(rows))
	for i, m := range rows {
		members[i] = mergebot.Member{Number: m.Number, Head: m.Head, Rank: m.Rank.rank(), Lower: m.Lower}
	}
	return members
}

// rankRow retains the display facts older groups carry beside the own and effective ranks.
// An older row has no ranked field; its missing facts stay zero rather than being invented.
type rankRow struct {
	Known     bool                `json:"known"`
	Unread    string              `json:"unread,omitempty"`
	HasIssue  bool                `json:"has_issue"`
	IssueKey  string              `json:"issue_key,omitempty"`
	Project   string              `json:"project,omitempty"`
	Priority  *int                `json:"priority,omitempty"`
	BoardRank string              `json:"board_rank,omitempty"`
	Ranked    deliveryrank.Ranked `json:"ranked"`
}

func rankRowOf(rank mergewindow.DeliveryRank) rankRow {
	return rankRow{
		Known: rank.Known, Unread: rank.Unread, HasIssue: rank.HasIssue, IssueKey: rank.IssueKey,
		Project: rank.Project, Priority: rank.Priority, BoardRank: rank.BoardRank, Ranked: rank.Ranked,
	}
}

func (r rankRow) rank() mergewindow.DeliveryRank {
	return mergewindow.DeliveryRank{
		Known: r.Known, Unread: r.Unread, HasIssue: r.HasIssue, IssueKey: r.IssueKey,
		Project: r.Project, Priority: r.Priority, BoardRank: r.BoardRank, Ranked: r.Ranked,
	}
}

// leftOutRow is one mergebot.LeftOut as merge_bot_groups.left_out keeps it.
type leftOutRow struct {
	Number       int     `json:"number"`
	Head         string  `json:"head,omitempty"`
	Rank         rankRow `json:"rank"`
	Reason       string  `json:"reason"`
	Check        string  `json:"check,omitempty"`
	Behind       int     `json:"behind,omitempty"`
	Fact         string  `json:"fact,omitempty"`
	OwnReadiness string  `json:"own_readiness,omitempty"`
}

// verdictRow is one mergebot.WindowVerdict as merge_bot_groups.verdicts keeps it. A row holds a
// line or a fact, never a value of the pass that wrote it: a group's evidence must change only
// when the window's own answer does (mergebot.SameGroup).
type verdictRow struct {
	Number        int    `json:"number"`
	Head          string `json:"head"`
	Line          string `json:"line,omitempty"`
	Fact          string `json:"fact,omitempty"`
	Trunk         string `json:"trunk,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
}

// queueGroupRow is one mergebot.QueueGroup as merge_bot_queue_reads.groups keeps it, the shape the
// merge window's queue read writes (delivery's windowQueueReadGroup): group_sha is absent for the
// entries GitHub builds no merge group for, and an entry GitHub named no pull request for has no
// number and no head.
type queueGroupRow struct {
	GroupSHA string          `json:"group_sha,omitempty"`
	Entries  []queueEntryRow `json:"entries"`
}

type queueEntryRow struct {
	Number   int    `json:"number,omitempty"`
	Head     string `json:"head,omitempty"`
	Position int    `json:"position"`
}

// dayBounds is the UTC day of day, as its first instant and the next day's: the store's reads of a
// day answer the records in [start, end).
func dayBounds(day time.Time) (start, end time.Time) {
	day = day.UTC()
	start = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 0, 1)
}

// RecordGroup serializes each repository's judgement marker and group decision.
// A stale judgement records nothing; an unchanged group advances the marker
// without inserting a row. Rechecks of the current judgement remain eligible. A group it inserts
// gets its merge_bot.group_recorded on each project that names the repository, in the same
// transaction, published once it commits.
// Records of one repository are admitted in turn by its judgement key, held before the
// transaction and across any wait for a marker an earlier build's record holds, so a record that
// queued later is not admitted before one that queued first, and no transaction waits inside. The
// owners of the projects the event is appended on are held after that key, read before the
// transaction begins and read again inside it (recordGroupOnce).
func (s *Store) RecordGroup(ctx context.Context, g mergebot.Group) (bool, error) {
	if g.Judgement <= 0 {
		return false, fmt.Errorf("record group of %s: judgement %d is not database-issued", g.Repo, g.Judgement)
	}
	for attempt := 1; ; attempt++ {
		inserted, err := s.recordGroupOnce(ctx, g)
		if !errors.Is(err, errGroupProjectsMoved) || attempt == groupHoldAttempts {
			return inserted, err
		}
	}
}

// errGroupProjectsMoved is a record's read, in its transaction, of the projects that name its
// repository finding them other than the ones its hold holds: the record rolls back and is held
// again, at most groupHoldAttempts times in all.
var errGroupProjectsMoved = fmt.Errorf("%w: the projects that name the group's repository moved", store.ErrHoldStale)

// groupHoldAttempts is how many times RecordGroup reads and takes its hold before it answers
// errGroupProjectsMoved: the projects that name a repository move only where a project's default
// repository or an issue's repository is written between the read and the hold.
const groupHoldAttempts = 3

// recordGroupOnce is one transaction of RecordGroup, under the repository's judgement key and then
// the owners of the projects that name the repository (events.RepositoryProjects), read before
// the transaction begins, which the group's event takes inside it (Broker.AppendOnProjects).
func (s *Store) recordGroupOnce(ctx context.Context, g mergebot.Group) (bool, error) {
	projects, err := events.RepositoryProjects(ctx, s.pool, g.Repo)
	if err != nil {
		return false, fmt.Errorf("record group of %s: %w", g.Repo, err)
	}
	steps := []store.HoldStep{store.HoldKeys(judgementKey(g.Repo)).AwaitingMadeRow(judgementMarkerWait, judgementMarkerTake, g.Repo)}
	if len(projects) > 0 {
		owners := make([]store.Owner, len(projects))
		for index, project := range projects {
			owners[index] = store.ProjectOwner(project)
		}
		steps = append(steps, store.HoldOwners(owners...))
	}
	var inserted bool
	var recorded []model.Event
	err = s.pool.RunHolding(ctx, pgx.TxOptions{}, steps, func(tx pgx.Tx) error {
		var err error
		inserted, recorded, err = s.recordGroupIn(ctx, tx, g, projects)
		return err
	})
	if err != nil {
		return false, err
	}
	for _, event := range recorded {
		s.broker.Publish(event)
	}
	return inserted, nil
}

// judgementKey admits one repository's records of a group (RecordGroup). It names the marker's
// table, so a record queued on it reads as one queued on the marker.
func judgementKey(repo string) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the merge bot judgement of " + repo,
		Session: `select pg_advisory_lock(hashtext('merge_bot_judgements:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('merge_bot_judgements:' || $1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('merge_bot_judgements:' || $1))`,
		Args:    []any{repo},
	}
}

// judgementMarkerWait makes the repository's marker where none stands and waits for a record of an
// earlier build, which takes the marker's row without the judgement key; judgementMarkerTake takes
// that row in the record's transaction without waiting, and a take that finds no marker sends the
// record to make it outside first (store.HoldStep.AwaitingMadeRow).
const (
	judgementMarkerWait = `with made as (
		insert into merge_bot_judgements (repo, judgement) values ($1, 0) on conflict (repo) do nothing)
		select 1 from merge_bot_judgements where repo = $1 for update`
	judgementMarkerTake = `select 1 from merge_bot_judgements where repo = $1 for update nowait`
)

// recordGroupIn is RecordGroup's transaction, which holds the repository's marker row and the
// owners of projects. It answers whether it inserted the group, and the events it appended.
func (s *Store) recordGroupIn(ctx context.Context, tx pgx.Tx, g mergebot.Group, projects []string) (bool, []model.Event, error) {
	var latest int64
	if err := tx.QueryRow(ctx, `select judgement from merge_bot_judgements where repo = $1`, g.Repo).Scan(&latest); err != nil {
		return false, nil, err
	}
	if latest > g.Judgement {
		return false, nil, nil
	}
	isJudgedPass := latest < g.Judgement
	if isJudgedPass && g.PassAt.IsZero() {
		return false, nil, fmt.Errorf("record group of %s: judgement %d has no PassAt", g.Repo, g.Judgement)
	}
	if isJudgedPass {
		if _, err := tx.Exec(ctx, `update merge_bot_judgements set judgement = $2 where repo = $1`, g.Repo, g.Judgement); err != nil {
			return false, nil, err
		}
	}
	rows, err := tx.Query(ctx, `select `+groupColumns+` from merge_bot_groups
		where repo = $1 order by judgement desc, pass_at desc, id desc limit 1`, g.Repo)
	if err != nil {
		return false, nil, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil {
		return false, nil, err
	}
	if len(groups) != 0 && mergebot.SameGroup(groups[0], g) {
		return false, nil, nil
	}
	if !isJudgedPass {
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&g.PassAt); err != nil {
			return false, nil, err
		}
	}
	members := memberRowsOf(g.Members)
	leftOut := make([]leftOutRow, len(g.LeftOut))
	for k, l := range g.LeftOut {
		leftOut[k] = leftOutRow{Number: l.Number, Head: l.Head, Rank: rankRowOf(l.Rank), Reason: string(l.Reason), Check: l.Check,
			Behind: l.Behind, Fact: l.Fact, OwnReadiness: l.OwnReadiness}
	}
	verdicts := make([]verdictRow, len(g.Verdicts))
	for k, v := range g.Verdicts {
		verdicts[k] = verdictRow(v)
	}
	tag, err := tx.Exec(ctx, `
		insert into merge_bot_groups (repo, id, pass_at, base_sha, members, size, left_out, mode, judgement, waits, verdicts)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (repo, id) do nothing`,
		g.Repo, g.ID, g.PassAt, g.BaseSHA, members, g.Size, leftOut, g.Mode, g.Judgement, string(g.Waits), verdicts)
	if err != nil {
		return false, nil, err
	}
	if tag.RowsAffected() != 1 {
		return false, nil, nil
	}
	held, err := events.RepositoryProjects(ctx, tx, g.Repo)
	if err != nil {
		return false, nil, err
	}
	if !slices.Equal(held, projects) {
		return false, nil, fmt.Errorf("%w: they are %v, and the hold holds %v", errGroupProjectsMoved, held, projects)
	}
	recorded, err := s.broker.AppendOnProjects(ctx, tx, projects, model.Event{Type: GroupRecordedEventType,
		Actor: model.Actor{Kind: "system", ID: "merge-bot"}, Payload: groupRecordedPayloadOf(g)})
	if err != nil {
		return false, nil, fmt.Errorf("record group of %s: %w", g.Repo, err)
	}
	return true, recorded, nil
}

const groupColumns = `repo, id, pass_at, base_sha, members, size, left_out, mode, judgement, waits, verdicts`

func scanGroup(row pgx.CollectableRow) (mergebot.Group, error) {
	var (
		g        mergebot.Group
		members  []memberRow
		leftOut  []leftOutRow
		waits    string
		verdicts []verdictRow
	)
	if err := row.Scan(&g.Repo, &g.ID, &g.PassAt, &g.BaseSHA, &members, &g.Size, &leftOut, &g.Mode, &g.Judgement, &waits, &verdicts); err != nil {
		return mergebot.Group{}, err
	}
	g.Waits = mergebot.LandingWait(waits)
	g.PassAt = g.PassAt.UTC()
	g.Members = membersOf(members)
	g.LeftOut = make([]mergebot.LeftOut, len(leftOut))
	for k, l := range leftOut {
		g.LeftOut[k] = mergebot.LeftOut{Number: l.Number, Head: l.Head, Rank: l.Rank.rank(), Reason: mergebot.LeftOutReason(l.Reason), Check: l.Check,
			Behind: l.Behind, Fact: l.Fact, OwnReadiness: l.OwnReadiness}
	}
	// A group with no verdicts reads back with none (nil), as it was built.
	if len(verdicts) > 0 {
		g.Verdicts = make([]mergebot.WindowVerdict, len(verdicts))
		for k, v := range verdicts {
			g.Verdicts[k] = mergebot.WindowVerdict(v)
		}
	}
	return g, nil
}

// LastGroup answers the newest recorded judgement, then its latest recheck: a recheck keeps its
// judgement and has a later pass_at, the database's clock when it was recorded.
func (s *Store) LastGroup(ctx context.Context, repo string) (mergebot.Group, bool, error) {
	rows, err := s.pool.Query(ctx, `select `+groupColumns+` from merge_bot_groups
		where repo = $1 order by judgement desc, pass_at desc, id desc limit 1`, repo)
	if err != nil {
		return mergebot.Group{}, false, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil || len(groups) == 0 {
		return mergebot.Group{}, false, err
	}
	return groups[0], true, nil
}

// GroupAtOrBefore keeps the entry's time bounds and skips judgements that leave a run member's
// queue place unread. A missing lower bound permits the oldest retained group.
func (s *Store) GroupAtOrBefore(ctx context.Context, repo string, at time.Time, after *time.Time, members []int) (mergebot.Group, bool, error) {
	rows, err := s.pool.Query(ctx, `select `+groupColumns+` from merge_bot_groups
		where repo = $1 and pass_at <= $2 and ($3::timestamptz is null or pass_at > $3)
			and not exists (
				select 1 from jsonb_array_elements(left_out) as omitted(value)
				where (omitted.value->>'number')::int = any($4::int[])
					and omitted.value->>'reason' = $5 and omitted.value->>'fact' = $6)
		order by judgement desc, pass_at desc, id desc limit 1`, repo, at, after, members,
		mergebot.LeftOutFactNotRead, mergewindow.UnreadQueue)
	if err != nil {
		return mergebot.Group{}, false, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil || len(groups) == 0 {
		return mergebot.Group{}, false, err
	}
	return groups[0], true, nil
}

// DayGroups answers the day's groups in judgement order, then recheck time and id,
// retaining the UTC PassAt bounds.
func (s *Store) DayGroups(ctx context.Context, repo string, day time.Time) ([]mergebot.Group, error) {
	start, end := dayBounds(day)
	rows, err := s.pool.Query(ctx, `select `+groupColumns+` from merge_bot_groups
		where repo = $1 and pass_at >= $2 and pass_at < $3 order by judgement, pass_at, id`, repo, start, end)
	if err != nil {
		return nil, err
	}
	groups, err := pgx.CollectRows(rows, scanGroup)
	if err != nil {
		return nil, err
	}
	if groups == nil {
		groups = []mergebot.Group{}
	}
	return groups, nil
}

// RecordOutcomes inserts each outcome on its repository, number and head, in one statement: an
// outcome already recorded for them, or one earlier in outcomes, stays as it was. Its empty
// GroupSHA, nil GroupID, zero Run and empty Test are stored as null. The insert waits for no other
// transaction's uncommitted insert of the same outcome (store.TryWrite), as RecordRunCause does.
func (s *Store) RecordOutcomes(ctx context.Context, outcomes []mergebot.Outcome) error {
	if len(outcomes) == 0 {
		return nil
	}
	var (
		repos, heads, kinds, groupSHAs, groupIDs, tests []string
		numbers                                         []int
		ended                                           []time.Time
		runs                                            []int64
	)
	for _, o := range outcomes {
		groupID := ""
		if o.GroupID != uuid.Nil {
			groupID = o.GroupID.String()
		}
		repos, numbers, heads, kinds = append(repos, o.Repo), append(numbers, o.Number), append(heads, o.Head), append(kinds, o.Kind)
		ended, groupSHAs, groupIDs = append(ended, o.At), append(groupSHAs, o.GroupSHA), append(groupIDs, groupID)
		runs, tests = append(runs, o.Run), append(tests, o.Test)
	}
	return s.pool.RunHolding(ctx, pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		_, err := store.TryWrite(ctx, tx, `
			insert into merge_bot_outcomes (repo, number, head, kind, ended_at, group_sha, group_id, run, test)
			select repo, number, head, kind, ended_at, nullif(group_sha, ''), nullif(group_id, '')::uuid, nullif(run, 0), nullif(test, '')
			from unnest($1::text[], $2::integer[], $3::text[], $4::text[], $5::timestamptz[], $6::text[], $7::text[], $8::bigint[], $9::text[])
				with ordinality as o(repo, number, head, kind, ended_at, group_sha, group_id, run, test, k)
			order by k
			on conflict (repo, number, head) do nothing`,
			repos, numbers, heads, kinds, ended, groupSHAs, groupIDs, runs, tests)
		return err
	})
}

// outcomeSelect reads the columns collectOutcomes scans, each null column as its empty value.
const outcomeSelect = `select repo, number, head, kind, ended_at, coalesce(group_sha, ''),
	coalesce(group_id, '00000000-0000-0000-0000-000000000000'::uuid), coalesce(run, 0), coalesce(test, '')
	from merge_bot_outcomes`

func collectOutcomes(rows pgx.Rows, err error) ([]mergebot.Outcome, error) {
	if err != nil {
		return nil, err
	}
	outcomes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.Outcome, error) {
		var o mergebot.Outcome
		err := row.Scan(&o.Repo, &o.Number, &o.Head, &o.Kind, &o.At, &o.GroupSHA, &o.GroupID, &o.Run, &o.Test)
		o.At = o.At.UTC()
		return o, err
	})
	if err != nil {
		return nil, err
	}
	if outcomes == nil {
		outcomes = []mergebot.Outcome{}
	}
	return outcomes, nil
}

// OutcomesBetween answers the outcomes of repo that ended in [from, to), oldest first (ended_at,
// then number and head), and an empty list where there are none. The index
// merge_bot_outcomes_ended_at, (repo, ended_at desc), serves its bounds.
func (s *Store) OutcomesBetween(ctx context.Context, repo string, from, to time.Time) ([]mergebot.Outcome, error) {
	return collectOutcomes(s.pool.Query(ctx, outcomeSelect+` where repo = $1 and ended_at >= $2 and ended_at < $3
		order by ended_at, number, head`, repo, from, to))
}

// DayQueueReads answers repo's queue reads that began in the UTC day of day, oldest first, and an
// empty list where there are none.
func (s *Store) DayQueueReads(ctx context.Context, repo string, day time.Time) ([]mergebot.QueueRead, error) {
	start, end := dayBounds(day)
	rows, err := s.pool.Query(ctx, `select read_at, groups from merge_bot_queue_reads
		where repo = $1 and read_at >= $2 and read_at < $3 order by read_at`, repo, start, end)
	return collectQueueReads(repo, rows, err)
}

// QueueReadsAfter answers repo's queue reads that began after after, oldest first, at most limit
// of them, and an empty list where there are none: the merge bot walks the queue on from the read
// it walked last (mergebot.BotStore). The table's primary key, (repo, read_at), serves its bound
// and its order.
func (s *Store) QueueReadsAfter(ctx context.Context, repo string, after time.Time, limit int) ([]mergebot.QueueRead, error) {
	rows, err := s.pool.Query(ctx, `select read_at, groups from merge_bot_queue_reads
		where repo = $1 and read_at > $2 order by read_at limit $3`, repo, after, limit)
	return collectQueueReads(repo, rows, err)
}

func collectQueueReads(repo string, rows pgx.Rows, err error) ([]mergebot.QueueRead, error) {
	if err != nil {
		return nil, err
	}
	reads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.QueueRead, error) {
		read := mergebot.QueueRead{Repo: repo}
		var groups []queueGroupRow
		if err := row.Scan(&read.ReadAt, &groups); err != nil {
			return mergebot.QueueRead{}, err
		}
		read.ReadAt = read.ReadAt.UTC()
		read.Groups = make([]mergebot.QueueGroup, len(groups))
		for k, g := range groups {
			entries := make([]mergebot.QueueEntry, len(g.Entries))
			for j, e := range g.Entries {
				entries[j] = mergebot.QueueEntry{Number: e.Number, Head: e.Head, Position: e.Position}
			}
			read.Groups[k] = mergebot.QueueGroup{GroupSHA: g.GroupSHA, Entries: entries}
		}
		return read, nil
	})
	if err != nil {
		return nil, err
	}
	if reads == nil {
		reads = []mergebot.QueueRead{}
	}
	return reads, nil
}
