package graphcensus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The finite conversion of every issue's dependency list into needs tuples (BackfillIssueNeeds),
// which `envoy-dispatch backfill-issue-needs` runs once a release that writes the tuples serves
// alone. A build of the release before writes an issue's blocked_by rows and its state events and
// states no tuple, so a database it served holds dependencies the store does not state, and
// removals of dependencies a build of this release stated. The conversion states the net current
// state of each issue's rows: each target's tuple under the event that set its membership where
// the issue's own log proves that event, and under the sentinel, by issueNeedsActor at the moment
// it looked, where the log proves nothing and no newer caused tuple stands. It never appends at or
// below a cause the store already holds, and it refuses an issue whose rows contradict a newer
// caused tuple rather than mend the store from its projection.

// issueNeedsActor is who the conversion records as the writer of each tuple it states under the
// sentinel: no event recorded the write, and inventing an actor from anywhere else would state a
// fact no row holds.
var issueNeedsActor = model.Actor{Kind: "system", ID: "dispatch-backfill-issue-needs"}

// issueCreated is the event that creates an issue: its row, its blocked_by rows and the event
// are written in one transaction, so its payload's list is the first the rows ever held.
const issueCreated = "issue.created"

// The lines of the conversion's report (IssueNeedsReport), each one KindBackfill under its Kind,
// numbered by the rows of the decisions (decideKey): the issues it converted; the keys it
// appended under the event that set them (rows 3 and 9); each class of key it appended under the
// sentinel - an issue with no state event at all (row 4), a log whose last valid payload is not
// the rows, which a log lost or reset leaves (row 5), a log that proves no cause for any other
// reason (row 6), a newest tuple at the sentinel, which no owner order places (row 7), a newest
// caused tuple that a newer valid payload agreeing with the rows exactly supersedes (row 11), and
// a proven cause dated before the newest tuple it would follow (row 9's inversion); and the keys
// whose state already stood (row 2).
const (
	needsIssues      = "issue"
	needsCaused      = "needs_caused"
	needsEventless   = "needs_zero_eventless"
	needsLogLost     = "needs_zero_log"
	needsUnproven    = "needs_zero_unproven"
	needsUnorderable = "needs_zero_unorderable"
	needsSuperseded  = "needs_zero_superseded"
	needsInverted    = "needs_zero_inverted"
	needsEqual       = "needs_equal"
)

// needsZeroKinds are the classes of key the conversion appends under the sentinel, in the order it
// appends their groups, and needsKeyKinds every line of keys, in the order the report prints them.
var (
	needsZeroKinds = []string{needsEventless, needsLogLost, needsUnproven, needsUnorderable, needsSuperseded, needsInverted}
	needsKeyKinds  = slices.Concat([]string{needsCaused}, needsZeroKinds, []string{needsEqual})
)

// The reasons the conversion refuses an issue, each of which rolls the issue's transaction back
// whole: the newest tuple's cause is no event of the issue's own log, missing, another owner's or
// negative, so no owner order places it (row 8 of decideKey); the proven cause is at or below the
// newest tuple's cause in the issue's owner order, so appending would put history at or below it
// (row 10); no cause is proven and only the rows contradict the newest caused tuple (row 12); the
// repeat key dropped an append, so the rows and the tuples would still disagree; the issue's node
// is missing or gone, so no census reads its tuples; and the moment the conversion looked is before
// the newest tuple's time, so a tuple stated at it would be dated before the tuple it follows.
const (
	refusedUnorderedCause = "unordered_cause"
	refusedOlderCause     = "older_cause"
	refusedRowsAlone      = "rows_alone"
	refusedRepeatDropped  = "repeat_dropped"
	refusedNoNode         = "no_node"
	refusedClockBehind    = "clock_behind"
)

// IssueNeedsReport is what one run of BackfillIssueNeeds did. Its Kinds are the report's lines
// (needsIssues, then needsKeyKinds): of the issues line, Rows is how many issues it converted and
// Skipped how many it refused; of each line of keys, Rows is how many keys of converted issues
// fell on it, Tuples how many tuples it appended there, read off the store's own count
// (graphstore.Counting) once their transaction committed, and Skipped how many keys of refused
// issues would have. Every line's Remaining is how many issues refused and its Complete whether
// the run visited every issue and none refused: a run an error stopped reads Complete false with
// a Remaining that counts only what it reached.
type IssueNeedsReport struct {
	BackfillReport
	// Refused is every key of every issue the run refused, with its reason, and the issue alone,
	// with no target, where the reason is the issue's own.
	Refused []IssueNeedsRefusal
	// Zeros is every key the run appended under the sentinel because a newer valid payload
	// superseded the newest caused tuple, or because its proven cause is dated before the newest
	// tuple, each named by the issue and the target.
	Zeros []IssueNeedsZero
}

// IssueNeedsRefusal is one refused key: the issue, the target, the reason (refusedUnorderedCause
// and its siblings), and the owner seqs the decision compared, the newest tuple's cause and the
// proven cause, each 0 where there is none.
type IssueNeedsRefusal struct {
	Issue, Target, Reason string
	LatestSeq, CauseSeq   int64
}

// IssueNeedsZero is one key of a zero class the report names one by one (needsSuperseded,
// needsInverted): its class, the issue and the target, whether the tuple asserts, and, of an
// inverted key, the proven cause it was dated before, 0 for a superseded one.
type IssueNeedsZero struct {
	Kind, Issue, Target string
	Asserted            bool
	Cause               int64
}

// BackfillIssueNeeds converts every issue's dependency list into needs tuples, visiting the issues
// by key from the first to the last, an issue with no blocked_by row included, since a target a
// build of the release before removed holds a tuple and no row. Each issue is one transaction
// (writeIssueNeeds), and a refused issue writes nothing and holds back no other. It appends no
// event and writes no row. It writes one line to out for each refused key and each key of the
// two zero classes the report names, once the issue's transaction ended, and the report's lines
// at the end. It is safe to run again: a key it converted reads equal, which appends nothing.
func BackfillIssueNeeds(ctx context.Context, database *store.Store, out io.Writer) (IssueNeedsReport, error) {
	return backfillIssueNeedsAt(ctx, database, out, clock.Real())
}

// backfillIssueNeedsAt is BackfillIssueNeeds with observer as the clock each issue's
// transaction reads the moment it looked from. A test runs it with a clock of its own.
func backfillIssueNeedsAt(ctx context.Context, database *store.Store, out io.Writer, observer clock.Clock) (IssueNeedsReport, error) {
	tally := issueNeedsTally{keys: map[string]int64{}, appended: map[string]int64{}, withheld: map[string]int64{}}
	var report IssueNeedsReport
	err := owedBatches(ctx, database, issueNeedsKeysRead, "the issues the conversion visits", "", func(keys []string) error {
		for _, issue := range keys {
			done, err := convertIssueNeeds(ctx, database, issue, observer)
			if err != nil {
				return err
			}
			tally.add(done)
			for _, refusal := range done.refused {
				writeIssueNeedsRefusal(out, refusal)
			}
			report.Refused = append(report.Refused, done.refused...)
			if done.committed {
				for _, zero := range done.zeros {
					writeIssueNeedsZero(out, zero)
				}
				report.Zeros = append(report.Zeros, done.zeros...)
			}
		}
		return nil
	})
	report.BackfillReport = tally.lines(err == nil)
	for _, kind := range report.Kinds {
		writeIssueNeedsKind(out, kind)
	}
	return report, err
}

// issueNeedsKeysRead reads the issues past $1, in key order, at most $2 of them (owedBatches).
const issueNeedsKeysRead = `select key from issues where key > $1 order by key limit $2`

// convertIssueNeeds converts one issue. It first reads, with no lock and outside any
// transaction, the projects whose dependency locks the issue's transaction takes
// (issueNeedsProjectsRead): that read decides only which locks are taken, and the transaction
// reads everything it decides from again under them. A transaction whose read under the locks
// names a project it did not lock rolls back, and the next takes that project's lock too, so the
// set of projects only grows and the loop ends.
func convertIssueNeeds(ctx context.Context, database *store.Store, issue string, observer clock.Clock) (issueNeedsDone, error) {
	rows, err := database.Pool.Query(ctx, issueNeedsProjectsRead, issue)
	if err != nil {
		return issueNeedsDone{}, fmt.Errorf("read the projects of issue %s's dependencies: %w", issue, err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return issueNeedsDone{}, fmt.Errorf("read the projects of issue %s's dependencies: %w", issue, err)
	}
	for {
		done, unlocked, err := writeIssueNeeds(ctx, database, issue, projects, observer)
		if err != nil || len(unlocked) == 0 {
			return done, err
		}
		projects = append(projects, unlocked...)
	}
}

// issueNeedsProjectsRead reads the projects of the issue $1 and of every issue its dependencies
// name: each target of its blocked_by rows and each far end of a needs tuple out of its node,
// retracted or not.
const issueNeedsProjectsRead = `
	select distinct i.project_key from issues i
	where i.key = $1
	   or i.key in (select l.target_key from issue_links l where l.issue_key = $1 and l.kind = 'blocked_by')
	   or i.key in (
	        select t.to_id from graph_tuples t
	        where t.from_kind = '` + graphstore.KindIssue + `' and t.from_id = $1 and t.kind = '` + graphstore.TupleNeeds + `'
	          and t.to_kind = '` + graphstore.KindIssue + `')`

// writeIssueNeeds converts one issue in one transaction, holding the locks of projects. It
// answers the projects its read under the locks names that projects lacks, and then writes
// nothing, so its caller runs it again with them.
//
// The transaction takes the dependency lock of each of projects in store.ProjectsInLockOrder's
// order, then the deployment's dependency lock, then the issue's owner lock (events.LockOwnerRows,
// as lockObjectOwners takes an owner), the locks and the order every write of an issue's
// dependency list takes (api's lockIssueDependencyWrite before its owner locks), and every event
// append of the issue takes the owner lock (events.Broker.QueueAppend), so under them nothing
// appends to the issue's log, writes its rows or states its needs tuples. The tuples it appends
// take no node row: a needs tuple is no pointer the store's type rules read the ends of, and its
// append is one insert (graphstore.Caused). Under the locks it reads the issue again
// (readIssueNeeds) and decides every key from that read alone (needsState.decide): the read before
// the locks chose the locks and nothing else, so a write that commits while the transaction
// waits is a write it reads.
//
// It collects every key's decision before it writes any. Where a key refuses, or the issue's node
// is missing or gone, it appends nothing and answers every refusal. Otherwise it appends one group
// of tuples for each cause, the events' in ascending id and then the sentinel's by class
// (needsGroups), each through one graphstore.Caused call that counts what the store appended
// (graphstore.Counting); a group the repeat key cut short refuses the issue whole. It counts
// what it appended only once the transaction committed.
func writeIssueNeeds(ctx context.Context, database *store.Store, issue string, projects []string, observer clock.Clock) (issueNeedsDone, []string, error) {
	done := issueNeedsDone{keys: map[string]int64{}, appended: map[string]int64{}}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return done, nil, fmt.Errorf("begin the conversion of issue %s's dependencies: %w", issue, err)
	}
	defer tx.Rollback(ctx)
	if err := lockIssueNeeds(ctx, tx, issue, projects); err != nil {
		return done, nil, fmt.Errorf("lock issue %s's dependencies: %w", issue, err)
	}
	state, stands, err := readIssueNeeds(ctx, tx, issue)
	if err != nil {
		return done, nil, fmt.Errorf("read issue %s's dependencies: %w", issue, err)
	}
	if !stands {
		return done, nil, nil
	}
	var unlocked []string
	for _, project := range state.projects {
		if !slices.Contains(projects, project) {
			unlocked = append(unlocked, project)
		}
	}
	if len(unlocked) > 0 {
		return done, unlocked, nil
	}
	at := observer.Now().UTC()
	decisions := state.decide()
	for index := range decisions {
		decision := &decisions[index]
		if decision.refusal == "" && decision.over != nil && at.Before(decision.over.at) {
			decision.refusal = refusedClockBehind
		}
		if decision.refusal != "" {
			done.refused = append(done.refused, decision.refused(issue))
			continue
		}
		done.keys[decision.kind]++
	}
	if state.node == nil || *state.node == graphstore.StateGone {
		done.refused = append(done.refused, IssueNeedsRefusal{Issue: issue, Reason: refusedNoNode})
	}
	if len(done.refused) > 0 {
		return done, nil, nil
	}
	for _, group := range needsGroups(issue, decisions, at) {
		var appended int64
		if err := graphstore.Caused(ctx, tx, graphstore.Counting(graphstore.PlanUncaused(nil, group.tuples), &appended), group.cause); err != nil {
			return done, nil, fmt.Errorf("append issue %s's needs tuples: %w", issue, err)
		}
		if appended < int64(len(group.tuples)) {
			for _, decision := range group.decisions {
				refusal := decision.refused(issue)
				refusal.Reason = refusedRepeatDropped
				done.refused = append(done.refused, refusal)
			}
			return done, nil, nil
		}
		done.appended[group.kind] += appended
	}
	if err := tx.Commit(ctx); err != nil {
		return done, nil, fmt.Errorf("commit the conversion of issue %s's dependencies: %w", issue, err)
	}
	done.committed = true
	for _, decision := range decisions {
		if decision.kind != needsSuperseded && decision.kind != needsInverted {
			continue
		}
		zero := IssueNeedsZero{Kind: decision.kind, Issue: issue, Target: decision.target, Asserted: decision.asserted}
		if decision.cause != nil {
			zero.Cause = decision.cause.id
		}
		done.zeros = append(done.zeros, zero)
	}
	return done, nil, nil
}

// lockIssueNeeds takes, in tx, the dependency lock of each of projects in
// store.ProjectsInLockOrder's order, the deployment's dependency lock, and issue's owner lock.
func lockIssueNeeds(ctx context.Context, tx pgx.Tx, issue string, projects []string) error {
	ordered, err := store.ProjectsInLockOrder(ctx, tx, projects)
	if err != nil {
		return err
	}
	for _, project := range ordered {
		if err := store.LockProjectIssueDependencies(ctx, tx, project); err != nil {
			return err
		}
	}
	if err := store.LockDeploymentIssueDependencies(ctx, tx); err != nil {
		return err
	}
	owners := events.OwnerRows{}
	owners.Add(issue, "")
	return events.LockOwnerRows(ctx, tx, owners)
}

// issueNeedsDone is what the conversion of one issue did: how many of its keys fell on each line
// of the report, how many tuples each line appended, whether its transaction committed, every key
// it refused, and the keys of the two zero classes the report names one by one. An issue whose row
// was gone by the time its locks were taken did nothing at all.
type issueNeedsDone struct {
	committed bool
	keys      map[string]int64
	appended  map[string]int64
	refused   []IssueNeedsRefusal
	zeros     []IssueNeedsZero
}

// issueNeedsTally sums what the issues of one run did (issueNeedsDone): the issues converted and
// refused, and, by line, the keys of converted issues, the tuples they appended and the keys of
// refused issues, which the run withheld.
type issueNeedsTally struct {
	issues, refused          int64
	keys, appended, withheld map[string]int64
}

func (tally *issueNeedsTally) add(done issueNeedsDone) {
	switch {
	case len(done.refused) > 0:
		tally.refused++
		for kind, count := range done.keys {
			tally.withheld[kind] += count
		}
	case done.committed:
		tally.issues++
		for kind, count := range done.keys {
			tally.keys[kind] += count
		}
		for kind, count := range done.appended {
			tally.appended[kind] += count
		}
	}
}

// lines is the report's lines (IssueNeedsReport), every one of them printed whether or not it
// counts anything; finished says the run visited every issue.
func (tally *issueNeedsTally) lines(finished bool) BackfillReport {
	complete := finished && tally.refused == 0
	report := BackfillReport{Kinds: []KindBackfill{{
		Kind: needsIssues, Rows: tally.issues, Skipped: tally.refused, Remaining: tally.refused, Complete: complete,
	}}}
	for _, kind := range needsKeyKinds {
		report.Kinds = append(report.Kinds, KindBackfill{
			Kind: kind, Rows: tally.keys[kind], Tuples: tally.appended[kind], Skipped: tally.withheld[kind],
			Remaining: tally.refused, Complete: complete,
		})
	}
	return report
}

func writeIssueNeedsKind(out io.Writer, done KindBackfill) {
	fmt.Fprintf(out, "backfill-issue-needs: kind=%s rows=%d tuples=%d skipped=%d remaining=%d complete=%t\n",
		done.Kind, done.Rows, done.Tuples, done.Skipped, done.Remaining, done.Complete)
}

func writeIssueNeedsRefusal(out io.Writer, refusal IssueNeedsRefusal) {
	fmt.Fprintf(out, "backfill-issue-needs: refused issue=%s target=%s reason=%s latest_seq=%d cause_seq=%d\n",
		refusal.Issue, refusal.Target, refusal.Reason, refusal.LatestSeq, refusal.CauseSeq)
}

func writeIssueNeedsZero(out io.Writer, zero IssueNeedsZero) {
	fmt.Fprintf(out, "backfill-issue-needs: zero kind=%s issue=%s target=%s asserted=%t cause=%d\n",
		zero.Kind, zero.Issue, zero.Target, zero.Asserted, zero.Cause)
}

// needsState is everything the conversion of one issue decides from, read under its locks
// (readIssueNeeds): the state of the issue's node, nil where the store holds none; the issue's
// last_seq and the highest seq its log holds; the targets its blocked_by rows name, in byte
// order and as a set; the newest needs tuple of each target, a retraction included; the place
// in an owner's log of each event a newest tuple names as its cause; the issue's state events in
// seq order; each gap of its log, as the seqs on either side of it; and the projects of the issue
// and of every issue its dependencies name.
type needsState struct {
	issue           string
	node            *string
	lastSeq, maxSeq int64
	rowKeys         []string
	rows            map[string]bool
	latest          map[string]needsLatest
	places          map[int64]needsPlace
	states          []needsEvent
	gaps            [][2]int64
	projects        []string
}

// needsLatest is the newest needs tuple of one key, read as the store reads a relation but kept
// whether it asserts or retracts (issueNeedsLatestRead): whether it asserts, its cause, and its
// time.
type needsLatest struct {
	asserted bool
	event    int64
	at       time.Time
}

// needsPlace is where an event stands: the issue whose log holds it, empty for an event no issue
// owns, and its seq in that log.
type needsPlace struct {
	issue string
	seq   int64
}

// needsEvent is one state event of the issue, as the chain reads it (needsState.chain): its id,
// its seq, its type, who wrote it and when, and whether its payload holds a membership the
// conversion takes (readPayload), with the targets it names, in byte order, and the changed list
// it carries, where it carries one.
type needsEvent struct {
	id, seq        int64
	kind           string
	actor          model.Actor
	at             time.Time
	valid          bool
	members        []string
	changed        []string
	changedPresent bool
}

// The reads of one issue's conversion, each made under the issue's locks (readIssueNeeds).
const (
	// issueNeedsIssueRead reads the issue $1's last_seq, the highest seq its log holds (0 for
	// none) and the state of its node, null where the store holds none.
	issueNeedsIssueRead = `
		select i.last_seq::bigint,
		       (select coalesce(max(e.seq), 0)::bigint from events e where e.issue_key = i.key),
		       (select n.state from graph_nodes n where n.kind = '` + graphstore.KindIssue + `' and n.id = i.key)
		from issues i where i.key = $1`
	// issueNeedsRowsRead reads the targets of the issue $1's blocked_by rows.
	issueNeedsRowsRead = `select target_key from issue_links where issue_key = $1 and kind = 'blocked_by'`
	// issueNeedsPlacesRead reads, of each event id of $1, the issue whose log holds it and its seq.
	// No foreign key holds graph_tuples.source_event to an event, so an id may read nothing.
	issueNeedsPlacesRead = `select id, issue_key, seq::bigint from events where id = any($1::bigint[])`
	// issueNeedsGapsRead reads each gap of the issue $1's log: the seq before it and the seq after.
	issueNeedsGapsRead = `
		select seq, following from (
			select seq::bigint as seq, (lead(seq) over (order by seq))::bigint as following from events where issue_key = $1
		) owned
		where following > seq + 1
		order by seq`
)

// issueNeedsLatestRead reads the newest needs tuple out of the issue $1's node to each issue,
// with its target, whether it asserts, its cause and its time, and does not cut the answer to the
// tuples that assert: a newest retraction is a fact of the key as much as an assertion, and a
// read that hid it would read a key whose newest tuple retracts at a later cause as a key with no
// tuple, and append an older assertion above it. The to_kind <> 'value' states the predicate of
// graph_tuples_current, whose order the read takes.
var issueNeedsLatestRead = `
	select newest.to_id, newest.asserted, newest.source_event, newest.at from (
		` + graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, `t.to_id, t.asserted, t.source_event, t.seq, t.at`,
	`t.from_kind = '`+graphstore.KindIssue+`' and t.from_id = $1 and t.kind = '`+graphstore.TupleNeeds+`'
		  and t.to_kind = '`+graphstore.KindIssue+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) newest`

// issueNeedsStatesRead reads the issue $1's state events, the events whose payload is the whole
// issue (asof.IssueStateList), in seq order: each one's id, seq, type, actor and time, and the
// members of its payload the chain reads, each null where the payload holds none.
var issueNeedsStatesRead = `
	select id, seq::bigint, type, actor, created_at,
	       payload->>'key', payload->'blocked_by', payload->'needs', payload->'changed'
	from events
	where issue_key = $1 and type in ` + asof.IssueStateList() + `
	order by seq`

// readIssueNeeds reads, in tx, everything the conversion of issue decides from (needsState), and
// answers false where the issue's row is gone.
func readIssueNeeds(ctx context.Context, tx pgx.Tx, issue string) (needsState, bool, error) {
	state := needsState{issue: issue, rows: map[string]bool{}, latest: map[string]needsLatest{}, places: map[int64]needsPlace{}}
	err := tx.QueryRow(ctx, issueNeedsIssueRead, issue).Scan(&state.lastSeq, &state.maxSeq, &state.node)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, false, nil
	}
	if err != nil {
		return state, false, fmt.Errorf("read the issue: %w", err)
	}

	rows, err := tx.Query(ctx, issueNeedsRowsRead, issue)
	if err != nil {
		return state, false, fmt.Errorf("read its blocked_by rows: %w", err)
	}
	if state.rowKeys, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return state, false, fmt.Errorf("read its blocked_by rows: %w", err)
	}
	slices.Sort(state.rowKeys)
	for _, target := range state.rowKeys {
		state.rows[target] = true
	}

	rows, err = tx.Query(ctx, issueNeedsLatestRead, issue)
	if err != nil {
		return state, false, fmt.Errorf("read its needs tuples: %w", err)
	}
	var causes []int64
	var target string
	var latest needsLatest
	if _, err := pgx.ForEachRow(rows, []any{&target, &latest.asserted, &latest.event, &latest.at}, func() error {
		state.latest[target] = latest
		if latest.event != graphstore.NoEvent {
			causes = append(causes, latest.event)
		}
		return nil
	}); err != nil {
		return state, false, fmt.Errorf("read its needs tuples: %w", err)
	}

	if len(causes) > 0 {
		rows, err = tx.Query(ctx, issueNeedsPlacesRead, causes)
		if err != nil {
			return state, false, fmt.Errorf("read the causes of its needs tuples: %w", err)
		}
		var id, seq int64
		var owner *string
		if _, err := pgx.ForEachRow(rows, []any{&id, &owner, &seq}, func() error {
			place := needsPlace{seq: seq}
			if owner != nil {
				place.issue = *owner
			}
			state.places[id] = place
			return nil
		}); err != nil {
			return state, false, fmt.Errorf("read the causes of its needs tuples: %w", err)
		}
	}

	rows, err = tx.Query(ctx, issueNeedsStatesRead, issue)
	if err != nil {
		return state, false, fmt.Errorf("read its state events: %w", err)
	}
	var scanned needsEvent
	var actor, blockedBy, needs, changed []byte
	var key *string
	if _, err := pgx.ForEachRow(rows, []any{&scanned.id, &scanned.seq, &scanned.kind, &actor, &scanned.at,
		&key, &blockedBy, &needs, &changed}, func() error {
		event := needsEvent{id: scanned.id, seq: scanned.seq, kind: scanned.kind, at: scanned.at}
		event.valid = event.readPayload(issue, actor, key, blockedBy, needs, changed)
		state.states = append(state.states, event)
		return nil
	}); err != nil {
		return state, false, fmt.Errorf("read its state events: %w", err)
	}

	rows, err = tx.Query(ctx, issueNeedsGapsRead, issue)
	if err != nil {
		return state, false, fmt.Errorf("read the gaps of its log: %w", err)
	}
	var before, after int64
	if _, err := pgx.ForEachRow(rows, []any{&before, &after}, func() error {
		state.gaps = append(state.gaps, [2]int64{before, after})
		return nil
	}); err != nil {
		return state, false, fmt.Errorf("read the gaps of its log: %w", err)
	}

	rows, err = tx.Query(ctx, issueNeedsProjectsRead, issue)
	if err != nil {
		return state, false, fmt.Errorf("read the projects of its dependencies: %w", err)
	}
	if state.projects, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return state, false, fmt.Errorf("read the projects of its dependencies: %w", err)
	}
	return state, true, nil
}

// readPayload reads one state event's actor and payload into e and answers whether the payload
// holds a membership the conversion takes. It is stricter than the issues shadow, which reads a
// missing or null blocked_by as no dependency (asof's jsonArray): a payload holds a membership
// only where its key is the issue's, its blocked_by is an array of keys, none empty and none the
// issue's own, which it reads as a set, its needs, where present, is the same set (the writer
// sets the two equal, model.NormalizeIssueDependencies), and its changed, where present, is an
// array of names. A title-only snapshot, a payload of {}, a blocked_by of null and an actor that
// is no actor hold none, and break the chain rather than read as an empty list.
func (e *needsEvent) readPayload(issue string, actor []byte, key *string, blockedBy, needs, changed []byte) bool {
	if key == nil || *key != issue {
		return false
	}
	if err := json.Unmarshal(actor, &e.actor); err != nil {
		return false
	}
	members, ok := payloadTargets(issue, blockedBy)
	if !ok {
		return false
	}
	if needs != nil {
		named, ok := payloadTargets(issue, needs)
		if !ok || !slices.Equal(named, members) {
			return false
		}
	}
	if changed != nil {
		var fields []string
		if err := json.Unmarshal(changed, &fields); err != nil || fields == nil {
			return false
		}
		e.changed, e.changedPresent = fields, true
	}
	e.members = members
	return true
}

// payloadTargets reads a payload's list of keys, raw, as the set of its keys in byte order, and
// answers false for no list (SQL null), a JSON null, a value that is no array of strings, an empty
// key and the issue's own.
func payloadTargets(issue string, raw []byte) ([]string, bool) {
	if raw == nil {
		return nil, false
	}
	var targets []string
	if err := json.Unmarshal(raw, &targets); err != nil || targets == nil {
		return nil, false
	}
	for _, target := range targets {
		if target == "" || target == issue {
			return nil, false
		}
	}
	slices.Sort(targets)
	return slices.Compact(targets), true
}

// contradicts is whether e's changed list says the dependency list moved where it did not, or
// not where it did, moved saying whether the membership moved. A payload with no changed list says
// nothing (payloads before the list existed).
func (e *needsEvent) contradicts(moved bool) bool {
	return e.changedPresent && slices.Contains(e.changed, "blocked_by") != moved
}

// chain walks the issue's state events in seq order and answers, for each target, the event
// proven to have set the membership the rows hold now, and the newest event whose payload holds
// a membership.
//
// Each payload is the issue as its write left it, read back in that write's transaction, and
// seq is the commit order of the issue's events. So where the first state event is the
// issue.created, which writes the row, its blocked_by rows and the event in one transaction,
// each target it names was set by it; and where an event follows a valid one with no seq of the
// log missing between them, and its changed list, where it has one, agrees, each target whose
// membership differs between the two payloads was set by it, by its actor at its time. A payload
// with no membership breaks the chain, a second issue.created and an event after a break or a gap
// rebase it (the membership is known, its causes are not), and a contradicting changed list
// rebases it too. No cause is proven unless the chain runs unbroken to the newest state event, no
// seq is missing after that event up to the issue's last_seq and the log's highest seq is that
// last_seq, and the newest payload agrees with the rows on the target: only then did that event
// set the membership the rows hold.
func (s *needsState) chain() (map[string]*needsEvent, *needsEvent) {
	cause := map[string]*needsEvent{}
	var members []string
	known := false
	var previous, lastValid *needsEvent
	for index := range s.states {
		event := &s.states[index]
		if !event.valid {
			known, previous = false, nil
			clear(cause)
			continue
		}
		moved := symmetricDifference(members, event.members)
		switch {
		case event.kind == issueCreated && index == 0:
			clear(cause)
			if !event.contradicts(len(event.members) > 0) {
				for _, target := range event.members {
					cause[target] = event
				}
			}
		case event.kind == issueCreated:
			clear(cause)
		case previous != nil && s.noGap(previous.seq, event.seq) && !event.contradicts(len(moved) > 0):
			for _, target := range moved {
				cause[target] = event
			}
		default:
			clear(cause)
		}
		members, known, previous, lastValid = event.members, true, event, event
	}
	if !known || s.gapAfter(lastValid.seq) {
		clear(cause)
	}
	proven := make(map[string]*needsEvent, len(cause))
	for target, event := range cause {
		if slices.Contains(members, target) == s.rows[target] {
			proven[target] = event
		}
	}
	return proven, lastValid
}

// noGap is whether no seq of the issue's log is missing between the seqs from and to, both of
// which it holds.
func (s *needsState) noGap(from, to int64) bool {
	for _, gap := range s.gaps {
		if gap[0] >= from && gap[1] <= to {
			return false
		}
	}
	return true
}

// gapAfter is whether a seq of the issue's log is missing after from, up to its last_seq: a gap
// past from, or a highest seq other than the last_seq, which a log cut at its tail leaves.
func (s *needsState) gapAfter(from int64) bool {
	if s.maxSeq != s.lastSeq {
		return true
	}
	for _, gap := range s.gaps {
		if gap[0] >= from {
			return true
		}
	}
	return false
}

// symmetricDifference is the keys one of the sorted sets a and b holds and the other does not, in
// byte order.
func symmetricDifference(a, b []string) []string {
	var moved []string
	for _, key := range a {
		if !slices.Contains(b, key) {
			moved = append(moved, key)
		}
	}
	for _, key := range b {
		if !slices.Contains(a, key) {
			moved = append(moved, key)
		}
	}
	slices.Sort(moved)
	return moved
}

// needsDecision is what the conversion decides of one key: the target, whether the tuple it
// states asserts (whether the rows hold the target), the line of the report it falls on, or the
// reason it refuses; the event a caused key is appended under and an inverted one names; the
// owner seqs the decision compared, the newest tuple's cause and the proven cause; and, of a key
// appended under the sentinel over a newest tuple, that tuple, which a tuple stated at the moment
// the conversion looked must not predate.
type needsDecision struct {
	target              string
	asserted            bool
	kind, refusal       string
	cause               *needsEvent
	latestSeq, causeSeq int64
	over                *needsLatest
}

func (d needsDecision) refused(issue string) IssueNeedsRefusal {
	return IssueNeedsRefusal{Issue: issue, Target: d.target, Reason: d.refusal, LatestSeq: d.latestSeq, CauseSeq: d.causeSeq}
}

// decide decides every key of the issue, each target its rows name or a newest tuple names, in
// byte order (decideKey).
func (s *needsState) decide() []needsDecision {
	proven, lastValid := s.chain()
	keys := slices.Clone(s.rowKeys)
	for target := range s.latest {
		if !s.rows[target] {
			keys = append(keys, target)
		}
	}
	slices.Sort(keys)
	decisions := make([]needsDecision, 0, len(keys))
	for _, target := range keys {
		decisions = append(decisions, s.decideKey(target, proven[target], lastValid))
	}
	return decisions
}

// decideKey decides one key from whether the rows hold it, its newest tuple, the event proven to
// have set its membership (proven, nil for none) and the newest valid payload (lastValid):
//
//   - The newest tuple states what the rows hold: nothing, whatever its cause (row 2).
//   - No tuple, the rows hold the key: an assertion under the proven cause (row 3), or under the
//     sentinel where none is proven, of the class that says why: no state event at all (row 4),
//     a newest valid payload other than the rows (row 5), or any other reason (row 6).
//   - The newest tuple differs and sits at the sentinel: the rows' state under the sentinel, which
//     supersedes an observation no owner order places (row 7).
//   - It differs and its cause is no event of the issue's own log: refused (row 8).
//   - It differs and a cause is proven above the newest tuple's in the issue's owner order: the
//     rows' state under that cause (row 9), unless the cause is dated before the newest tuple,
//     where it is the rows' state under the sentinel at the moment the conversion looked, naming
//     that cause, so no tuple is dated before the one it follows; at or below it: refused (row 10).
//   - It differs and no cause is proven: the rows' state under the sentinel where the newest valid
//     payload is above the newest tuple's cause in owner order and agrees with the rows exactly
//     (row 11), and refused otherwise (row 12).
//
// Owner seqs are compared with owner seqs alone: graph_tuples.seq orders the whole store's appends
// and events.seq one owner's, and no time orders either.
func (s *needsState) decideKey(target string, proven, lastValid *needsEvent) needsDecision {
	stands := s.rows[target]
	decision := needsDecision{target: target, asserted: stands}
	latest, held := s.latest[target]
	switch {
	case held && latest.asserted == stands:
		decision.kind = needsEqual
		return decision
	case !held:
		switch {
		case proven != nil:
			decision.kind, decision.cause, decision.causeSeq = needsCaused, proven, proven.seq
		case len(s.states) == 0:
			decision.kind = needsEventless
		case lastValid != nil && !slices.Equal(lastValid.members, s.rowKeys):
			decision.kind = needsLogLost
		default:
			decision.kind = needsUnproven
		}
		return decision
	case latest.event == graphstore.NoEvent:
		decision.kind, decision.over = needsUnorderable, &latest
		return decision
	}
	place, found := s.places[latest.event]
	if latest.event < 0 || !found || place.issue != s.issue {
		decision.refusal = refusedUnorderedCause
		return decision
	}
	decision.latestSeq = place.seq
	switch {
	case proven != nil && proven.seq <= place.seq:
		decision.refusal, decision.causeSeq = refusedOlderCause, proven.seq
	case proven != nil && proven.at.Before(latest.at):
		decision.kind, decision.cause, decision.causeSeq, decision.over = needsInverted, proven, proven.seq, &latest
	case proven != nil:
		decision.kind, decision.cause, decision.causeSeq = needsCaused, proven, proven.seq
	case lastValid != nil && lastValid.seq > place.seq && slices.Equal(lastValid.members, s.rowKeys):
		decision.kind, decision.over = needsSuperseded, &latest
	default:
		decision.refusal = refusedRowsAlone
	}
	return decision
}

// needsGroup is one graphstore.Caused call of an issue's conversion: the line of the report it
// counts on, its cause, the event's id or the sentinel, and its tuples, one for each of its
// decisions, in their order.
type needsGroup struct {
	kind      string
	cause     int64
	tuples    []graphstore.Tuple
	decisions []needsDecision
}

// needsGroups groups what the issue's decisions append by cause: a group for each event a caused
// key is appended under, in ascending event id, each tuple dated at the event's time and signed by
// its actor; then a group for each class of key appended under the sentinel, in needsZeroKinds'
// order, each tuple dated at at, the moment the conversion looked, and signed by issueNeedsActor.
// A key that reads equal or refused appends nothing.
func needsGroups(issue string, decisions []needsDecision, at time.Time) []needsGroup {
	caused := map[int64]*needsGroup{}
	var causes []int64
	zeros := map[string]*needsGroup{}
	for _, decision := range decisions {
		if decision.refusal != "" || decision.kind == needsEqual {
			continue
		}
		tuple := graphstore.Tuple{
			FromKind: graphstore.KindIssue, FromID: issue, Kind: graphstore.TupleNeeds,
			ToKind: graphstore.KindIssue, ToID: decision.target, Asserted: decision.asserted,
		}
		var group *needsGroup
		if decision.kind == needsCaused {
			tuple.At, tuple.Who, tuple.SourceEvent = decision.cause.at, decision.cause.actor, decision.cause.id
			if group = caused[decision.cause.id]; group == nil {
				group = &needsGroup{kind: needsCaused, cause: decision.cause.id}
				caused[decision.cause.id] = group
				causes = append(causes, decision.cause.id)
			}
		} else {
			tuple.At, tuple.Who, tuple.SourceEvent = at, issueNeedsActor, graphstore.NoEvent
			if group = zeros[decision.kind]; group == nil {
				group = &needsGroup{kind: decision.kind, cause: graphstore.NoEvent}
				zeros[decision.kind] = group
			}
		}
		group.tuples = append(group.tuples, tuple)
		group.decisions = append(group.decisions, decision)
	}
	slices.Sort(causes)
	groups := make([]needsGroup, 0, len(causes)+len(zeros))
	for _, cause := range causes {
		groups = append(groups, *caused[cause])
	}
	for _, kind := range needsZeroKinds {
		if group := zeros[kind]; group != nil {
			groups = append(groups, *group)
		}
	}
	return groups
}
