package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

// SessionUseWaitingPollInterval is the pause between two passes over the entries that wait for a session.
const SessionUseWaitingPollInterval = 5 * time.Second

const (
	sessionUseWaitingSessions   = 100
	sessionUseWaitingLines      = 25
	sessionUseWaitingSteps      = 20
	sessionUsePropagationSteps  = 50
	sessionUsePropagationRows   = 200
	sessionUsePropagationQueued = 20
)

const (
	repairSessionUse = `select set_config('dispatch.session_use_repair', 'on', true)`
	// boundSessionUse lets a row with more than sessionUsePropagationRows dependants leave them to the queue. A request
	// never sets it, so what a request writes is whole when it commits.
	boundSessionUse = `select set_config('dispatch.session_use_bounded', 'on', true)`
)

var undecidedMarkForm = regexp.MustCompile(`(?s)` + undecidedMark)

// IsUndecidedMark says whether a stored second project stands for a session whose uses are not decided yet. Every other
// key that starts with a star is a refusal of its own.
func IsUndecidedMark(key string) bool { return undecidedMarkForm.MatchString(key) }

// SessionUseViewerMarksSQL is the text[] of the marks that a viewer passes: those of the person's own entries, and those
// of the session that the credential proves. Both arguments are SQL of a text. A personal token that only names a
// session gives null for the second. Each mark is one element, so a comma in a session's name splits nothing.
func SessionUseViewerMarksSQL(person, provenSession string) string {
	return "array_remove(array['*writer:person:' || nullif((" + person + "), ''), '*session:' || nullif((" + provenSession +
		"), ''), '*writer:session:' || nullif((" + provenSession + "), '')], null)"
}

// SessionUseUndecidedSQL is whether a stored row of a table that can hold marks waits for a session.
func SessionUseUndecidedSQL(alias string) string {
	return "exists (select from unnest(" + alias + ".target_project_keys) held(target) where public.session_use_undecided(held.target))"
}

func sessionUseClass(table string) (RowSecurityTable, error) {
	class, found := RowSecurityClasses[table]
	if !found || !class.Keyed() {
		return class, fmt.Errorf("session use: %q holds no stored keys", table)
	}
	return class, nil
}

// SessionUseKnownTargetsSQL is the second projects of a stored row, with those that a session it waits for is known to have
// used by the time of its words in place of the marks. A project that the session only counts as having used is among them
// where the row waits for the session's origin alone, since the decision will add it then. The line of a receiving session
// names the origin also while its uses are unknown, and then adds no such project. A null list stays null, and a null or
// another reserved key stays in the list. A table that can hold no mark gives its own second projects, in the type of its
// target column, and one without second projects gives an empty list. The statement needs the rights of the tables' owner.
func SessionUseKnownTargetsSQL(table, alias string) (string, error) {
	class, err := sessionUseClass(table)
	switch {
	case err != nil:
		return "", err
	case class.Undecided:
		lines, err := sessionUseLines(table, nil)
		if err != nil {
			return "", err
		}
		targets := "t." + class.TargetColumn()
		return "(select case when " + targets + " is not null then public.session_use_unmarked(" + targets + ") || array(select used.key from (" + lines +
			") line cross join lateral public.session_use_facts(line.session_id) facts cross join lateral jsonb_each(facts.counted_times) used where used.key in (" + judgedProjectsSQL +
			") and (line.waits = 'origin' and (not line.received or public.session_use_waits(line.session_id, 'uses', line.since) is distinct from 'uses')" +
			" or used.key = any(facts.used_projects)) and (used.value = 'null'::jsonb or line.written_at is null" +
			" or line.written_at >= (used.value #>> '{}')::timestamptz)) end from (select " + alias + ".*) t)", nil
	case class.HasTargets() && len(class.CustomKeyColumns) == 0:
		return alias + "." + class.TargetColumn(), nil
	}
	return "'{}'::text[]", nil
}

// SessionUseWaitSQL is the strongest reason for which a stored row waits, over its own words and those that it copies:
// 'uses' while the uses of a session are not known, 'old' while the walk over old entries is not past a session, 'origin'
// while only a session's own origin is not known. It is null for a decided row and for a table that can hold no mark. A
// marked row whose reason is not stored waits for uses. The statement needs the rights of the tables' owner.
func SessionUseWaitSQL(table, alias string) (string, error) {
	class, err := sessionUseClass(table)
	if err != nil {
		return "", err
	}
	if !class.Undecided {
		return "null::text", nil
	}
	lines, err := sessionUseLines(table, nil)
	if err != nil {
		return "", err
	}
	return "(select case when " + SessionUseUndecidedSQL("t") + " then coalesce((select line.waits from (" + lines +
		") line order by array_position(array['uses', 'old', 'origin'], line.waits) limit 1), 'uses') end from (select " + alias + ".*) t)", nil
}

// SessionUseClosedSQL is whether a restore closed a session that a stored row still waits for, over its own words and
// those that it copies. Such a row is never decided. It is false, never null, for a decided row, for a table that can
// hold no mark and for words that were stored after the closure. The statement needs the rights of the tables' owner.
func SessionUseClosedSQL(table, alias string) (string, error) {
	class, err := sessionUseClass(table)
	if err != nil {
		return "", err
	}
	if !class.Undecided {
		return "false", nil
	}
	lines, err := sessionUseLines(table, nil)
	if err != nil {
		return "", err
	}
	return "(select " + SessionUseUndecidedSQL("t") + " and exists (select from (" + lines +
		") line cross join lateral public.session_use_facts(line.session_id) facts where facts.closed_at >= line.since) from (select " + alias + ".*) t)", nil
}

const noSessionUseLines = "select null::text as session_id, null::timestamptz as since, null::text as waits, null::timestamptz as written_at, null::boolean as received where false"

// sessionUseLines selects what row t of name waits for: its own lines, and those of each row whose second projects it
// takes as they change. A row that copied words once has lines of its own for them. written_at is when the row's words of
// that session were last written, and null where nobody can tell. received says that the row holds no words of that session
// but was written to it.
func sessionUseLines(name string, path []string) (string, error) {
	path = append(slices.Clone(path), name)
	var lines []string
	if RowSecurityClasses.judgesSessionUse(name) {
		origins, err := RowSecurityClasses.sessionOriginsOfRowSQL(name)
		if err != nil {
			return "", err
		}
		lines = append(lines, "select held.session_id, held.since, held.waits, words.written_at, words.received from public.session_use_waiting held cross join lateral ("+
			"select case when bool_and(origin.written_at is not null) then max(origin.written_at) end as written_at, coalesce(bool_and(origin.kind = '"+
			string(RowSecuritySessionRecipient)+"'), false) as received from "+origins+" origin where origin.session = held.session_id) words where held.source_table = '"+
			name+"' and held.row_key = "+sessionUseRowKeySQL(name, "t"))
	}
	for _, edge := range sessionUseSources(RowSecurityClasses[name].Targets) {
		if edge.Copy || slices.Contains(path, edge.Table) || !RowSecurityClasses[edge.Table].Undecided {
			continue
		}
		above, err := sessionUseLines(edge.Table, path)
		if err != nil {
			return "", err
		}
		if above != noSessionUseLines {
			lines = append(lines, "select above.session_id, above.since, above.waits, above.written_at, above.received from (select p.* from public."+edge.Table+" p where "+edge.On+
				") t cross join lateral ("+above+") above")
		}
	}
	if len(lines) == 0 {
		return noSessionUseLines, nil
	}
	return strings.Join(lines, " union all "), nil
}

// sessionUseKeyColumns are the primary keys, in their own order, of the tables with waiting lines or queued dependants
// whose key is not id. A table that is here with no column has no primary key, so it queues nothing.
var sessionUseKeyColumns = map[string][]string{
	"comment_deliveries":            {"comment_id", "target", "attempt"},
	"decision_keeps":                {"artifact_id", "block_id"},
	"doc_checkpoints":               {"artifact_id"},
	"doc_snapshots":                 {"artifact_id", "name"},
	"doc_updates":                   {"artifact_id", "version"},
	"document_block_texts":          {"artifact_id", "block_id", "version"},
	"document_indexed_versions":     {"artifact_id", "version"},
	"going_plan_rows":               {"run_id", "plan", "row"},
	"going_plans":                   {"run_id", "plan"},
	"going_request_posts":           nil,
	"going_run_events":              {"run_id", "sequence"},
	"graph_nodes":                   {"kind", "id"},
	"graph_tuples":                  {"seq"},
	"message_deliveries":            {"message_id", "attempt"},
	"outbox_role_undelivered_notes": {"event_id", "role"},
	"request_keys":                  {"login", "idempotency_key"},
	"search_text_versions":          {"kind", "id", "event_seq"},
	"session_titles":                {"session_id"},
	"user_document_reads":           {"login", "artifact_id"},
	"workflow_tuples":               {"seq"},
}

func sessionUseRowKeys(name string) []string {
	if keys, found := sessionUseKeyColumns[name]; found {
		return keys
	}
	return []string{"id"}
}

var sessionUseQueuedTables = sync.OnceValue(func() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(RowSecurityClasses)), func(name string) bool { return !RowSecurityClasses.boundsPropagation(name) })
})

func sessionUseRowKeySQL(name, alias string) string {
	return sessionUseKeySQL(sessionUseRowKeys(name), alias)
}

func sessionUseKeySQL(keys []string, alias string) string {
	parts := make([]string, len(keys))
	for index, key := range keys {
		parts[index] = QuoteLiteral(key) + ", " + alias + "." + key
	}
	return "jsonb_build_object(" + strings.Join(parts, ", ") + ")"
}

func sessionUseSameKey(keys []string, left, right string) string {
	terms := make([]string, len(keys))
	for index, key := range keys {
		terms[index] = left + "." + key + " = " + right + "." + key
	}
	return strings.Join(terms, " and ")
}

func sessionUseKeyList(keys []string, alias string) string {
	columns := make([]string, len(keys))
	for index, key := range keys {
		columns[index] = alias + "." + key
	}
	return strings.Join(columns, ", ")
}

// rewriteSessionUseEntries stamps the entries of table again and answers the place, from 1, of each that it wrote. It
// leaves out one that another transaction holds, and one that is gone.
func rewriteSessionUseEntries(ctx context.Context, tx pgx.Tx, table string, entries []json.RawMessage) ([]int, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(entries)
	if err != nil {
		return nil, err
	}
	keys := sessionUseRowKeys(table)
	rows, err := tx.Query(ctx, `with entry as materialized (
			select `+sessionUseKeyList(keys, "t")+`, given.place from jsonb_array_elements($1::jsonb) with ordinality given(key, place)
			cross join lateral jsonb_populate_record(null::public.`+table+`, given.key) named
			join public.`+table+` t on `+sessionUseSameKey(keys, "t", "named")+`
			for no key update of t skip locked
		)
		update public.`+table+` t set copied_project_keys = t.copied_project_keys
		from entry where `+sessionUseSameKey(keys, "t", "entry")+` returning entry.place`, body)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

// storeSessionUseBroker records whether this deployment has a secrets broker, for the stamps, which cannot ask a server.
func storeSessionUseBroker(ctx context.Context, tx pgx.Tx, configured bool) error {
	_, err := tx.Exec(ctx, `update public.session_use_state set broker_configured = $1 where singleton and broker_configured is distinct from $1`, configured)
	return err
}

// RunSessionUseWaitingInBackground decides the entries that wait for a session once the evidence about it is there, at a
// fixed interval until ctx ends. It reads the stored lines at each pass and trusts no notice, so a line that commits after
// the last seal of its session is found too. A pass does nothing but record brokerConfigured while ready is false: ready
// says whether this process holds the complete evidence. Several processes can run it: each line is one process's.
func (s *Store) RunSessionUseWaitingInBackground(ctx context.Context, log *slog.Logger, c clock.Clock, brokerConfigured bool, ready func(context.Context) (bool, error)) {
	for ctx.Err() == nil {
		if _, err := s.passSessionUseWaiting(ctx, brokerConfigured, ready); err != nil && ctx.Err() == nil {
			log.Error("dispatch: the entries that wait for a session were not decided", "error", err)
		}
		if c.Sleep(ctx, SessionUseWaitingPollInterval) != nil {
			return
		}
	}
}

// passSessionUseWaiting goes once over the queue of unfinished dependants and over every waiting session, and answers how
// many entries it wrote.
func (s *Store) passSessionUseWaiting(ctx context.Context, brokerConfigured bool, ready func(context.Context) (bool, error)) (int, error) {
	ctx = WithSystemWork(ctx)
	if _, err := s.stepSessionUse(ctx, func(tx pgx.Tx) (int, error) {
		return 0, storeSessionUseBroker(ctx, tx, brokerConfigured)
	}); err != nil {
		return 0, err
	}
	if complete, err := ready(ctx); err != nil || !complete {
		return 0, err
	}
	for range sessionUsePropagationSteps {
		moved, err := s.stepSessionUse(ctx, func(tx pgx.Tx) (int, error) { return stepSessionUsePropagation(ctx, tx) })
		if err != nil {
			return 0, err
		}
		if moved == 0 {
			break
		}
	}
	rewritten := 0
	for after := ""; ; {
		sessions, err := s.waitingSessions(ctx, after)
		if err != nil || len(sessions) == 0 {
			return rewritten, err
		}
		after = sessions[len(sessions)-1]
		if _, err := s.stepSessionUse(ctx, func(tx pgx.Tx) (int, error) { return enterWaitingSessions(ctx, tx, sessions) }); err != nil {
			return rewritten, err
		}
		for range sessionUseWaitingSteps {
			decided, err := s.stepSessionUse(ctx, func(tx pgx.Tx) (int, error) { return decideWaitingEntries(ctx, tx, sessions) })
			if err != nil {
				return rewritten, err
			}
			if decided == 0 {
				break
			}
			rewritten += decided
		}
	}
}

// stepSessionUse runs step in a short transaction of its own. A step that meets a lock of a request gives way: it answers
// no progress, and the next pass takes it up.
func (s *Store) stepSessionUse(ctx context.Context, step func(pgx.Tx) (int, error)) (int, error) {
	done := 0
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, limitSessionUse); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, keyFillLockSetting); err != nil {
			return err
		}
		var err error
		done, err = step(tx)
		return err
	})
	if ctx.Err() == nil && ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.DeadlockDetected) {
		return 0, nil
	}
	return done, err
}

func (s *Store) waitingSessions(ctx context.Context, after string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `with recursive waiting as (
			(select session_id from public.session_use_waiting where session_id > $1 order by session_id limit 1)
			union all
			select (select later.session_id from public.session_use_waiting later where later.session_id > waiting.session_id order by later.session_id limit 1)
			from waiting where waiting.session_id is not null
		) select session_id from waiting where session_id is not null limit $2`, after, sessionUseWaitingSessions)
	if err != nil {
		return nil, fmt.Errorf("read the sessions that entries wait for: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// An entry can name a session before anything else does, and public.session_use_facts decides nothing about a session while
// one that it reaches has no record.
func enterWaitingSessions(ctx context.Context, tx pgx.Tx, sessions []string) (int, error) {
	var missing []string
	if err := tx.QueryRow(ctx, `with recursive reached(session) as (
			select unnest($1::text[])
			union
			select source.session from reached join public.session_use_sessions held on held.session_id = reached.session
				cross join lateral unnest(held.source_sessions) source(session)
		)
		select coalesce(array_agg(reached.session), '{}') from reached where reached.session <> ''
			and not exists (select from public.session_use_sessions held where held.session_id = reached.session)`,
		sessions).Scan(&missing); err != nil {
		return 0, fmt.Errorf("read the waiting sessions that no evidence names: %w", err)
	}
	if len(missing) == 0 {
		return 0, nil
	}
	if err := lockSessionUseState(ctx, tx); err != nil {
		return 0, err
	}
	return len(missing), enterEvidenceSessions(ctx, tx, canonicalEvidenceStrings(missing))
}

type sessionUseLine struct {
	Table   string          `json:"-"`
	Session string          `json:"session_id"`
	Key     json.RawMessage `json:"row_key"`
}

// decideWaitingEntries stamps again the entries whose line about one of sessions a stamp would now decide or give another
// reason. It answers how many entries it wrote and lines of lost entries it dropped. The stamp drops the line of an entry
// that it decides. A line from before the closure of its session is never decided, so it stays.
func decideWaitingEntries(ctx context.Context, tx pgx.Tx, sessions []string) (int, error) {
	tables, err := sessionUseWorkTables()
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `with named as materialized (
			select given.session_id, facts.closed_at from unnest($1::text[]) given(session_id)
			cross join lateral public.session_use_facts(given.session_id) facts
		), moved as materialized (
			select named.session_id, named.closed_at, cause.waits from named cross join unnest(array['uses', 'old', 'origin']) cause(waits)
			where public.session_use_waits(named.session_id, cause.waits, 'infinity'::timestamptz) is distinct from cause.waits
		)
		select line.source_table, line.session_id, line.row_key from moved join public.session_use_waiting line
			on line.session_id = moved.session_id and line.waits = moved.waits and (moved.closed_at is null or line.since > moved.closed_at)
		where line.source_table = any($2::text[]) order by line.since limit $3 for update of line skip locked`,
		sessions, slices.Sorted(maps.Keys(tables)), sessionUseWaitingLines)
	if err != nil {
		return 0, fmt.Errorf("take the lines that a session's evidence now decides: %w", err)
	}
	lines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (line sessionUseLine, err error) {
		return line, row.Scan(&line.Table, &line.Session, &line.Key)
	})
	if err != nil || len(lines) == 0 {
		return 0, err
	}
	if _, err := tx.Exec(ctx, repairSessionUse); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, boundSessionUse); err != nil {
		return 0, err
	}
	byTable := map[string][]sessionUseLine{}
	for _, line := range lines {
		byTable[line.Table] = append(byTable[line.Table], line)
	}
	decided := 0
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		lost, err := dropLostWaitingLines(ctx, tx, table, byTable[table])
		if err != nil {
			return 0, fmt.Errorf("drop the waiting lines of lost rows of %s: %w", table, err)
		}
		var entries []json.RawMessage
		for _, line := range byTable[table] {
			if !slices.ContainsFunc(entries, func(entry json.RawMessage) bool { return string(entry) == string(line.Key) }) {
				entries = append(entries, line.Key)
			}
		}
		written, err := rewriteSessionUseEntries(ctx, tx, table, entries)
		if err != nil {
			return 0, fmt.Errorf("decide the waiting rows of %s: %w", table, err)
		}
		decided += lost + len(written)
	}
	return decided, nil
}

func dropLostWaitingLines(ctx context.Context, tx pgx.Tx, table string, lines []sessionUseLine) (int, error) {
	body, err := json.Marshal(lines)
	if err != nil {
		return 0, err
	}
	dropped, err := tx.Exec(ctx, `delete from public.session_use_waiting held
		using jsonb_to_recordset($1::jsonb) line(session_id text, row_key jsonb), jsonb_populate_record(null::public.`+table+`, line.row_key) named
		where held.source_table = $2 and held.session_id = line.session_id and held.row_key = line.row_key
			and not exists (select from public.`+table+` t where `+sessionUseSameKey(sessionUseRowKeys(table), "t", "named")+`)`, body, table)
	return int(dropped.RowsAffected()), err
}

// stepSessionUsePropagation gives at most sessionUsePropagationRows dependants of one queued row its present second
// projects, and answers whether it moved the queue. Each batch reads the row as it is now, so what the row takes between
// two batches reaches the later dependants, and the write that changed it queues the earlier ones again. It locks the row
// before its place in the queue, in the order of the write that queues it.
func stepSessionUsePropagation(ctx context.Context, tx pgx.Tx) (int, error) {
	rows, err := tx.Query(ctx, `select source_table, row_key from public.session_use_propagation where source_table = any($1::text[]) order by queued_at limit $2`,
		sessionUseQueuedTables(), sessionUsePropagationQueued)
	if err != nil {
		return 0, fmt.Errorf("read the rows with unfinished dependants: %w", err)
	}
	type queued struct {
		table string
		key   json.RawMessage
	}
	waiting, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held queued, err error) { return held, row.Scan(&held.table, &held.key) })
	if err != nil {
		return 0, err
	}
	for _, held := range waiting {
		from := ` from public.` + held.table + ` source, jsonb_populate_record(null::public.` + held.table + `, $1::jsonb) named where ` +
			sessionUseSameKey(sessionUseRowKeys(held.table), "source", "named")
		var present bool
		err := tx.QueryRow(ctx, `select true`+from+` for key share of source skip locked`, held.key).Scan(&present)
		if errors.Is(err, pgx.ErrNoRows) {
			gone, err := tx.Exec(ctx, `delete from public.session_use_propagation where source_table = $2 and row_key = $1::jsonb and not exists (select`+from+`)`, held.key, held.table)
			if err != nil {
				return 0, err
			}
			if gone.RowsAffected() != 0 {
				return 1, nil
			}
			continue
		}
		if err != nil {
			return 0, err
		}
		var child *string
		var after json.RawMessage
		err = tx.QueryRow(ctx, `select child_table, after_key from public.session_use_propagation where source_table = $1 and row_key = $2::jsonb for update skip locked`,
			held.table, held.key).Scan(&child, &after)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if err := RowSecurityClasses.propagateSessionUse(ctx, tx, held.table, held.key, child, after); err != nil {
			return 0, fmt.Errorf("pass the second projects of a row of %s on: %w", held.table, err)
		}
		return 1, nil
	}
	return 0, nil
}

// propagateSessionUse stamps the next batch of the dependants of the row of parent that key names, and moves its place in
// the queue. child names the step that the last batch was in, and a name that this release does not know starts again.
func (l RowSecurityList) propagateSessionUse(ctx context.Context, tx pgx.Tx, parent string, key json.RawMessage, child *string, after json.RawMessage) error {
	if _, err := tx.Exec(ctx, boundSessionUse); err != nil {
		return err
	}
	steps := l.sessionUseSteps(parent)
	at := 0
	if child != nil {
		at = slices.IndexFunc(steps, func(step propagationStep) bool { return step.name() == *child })
	}
	if at < 0 {
		at, after = 0, nil
	}
	if at < len(steps) {
		stamped, last, err := l.stampSessionUseBatch(ctx, tx, parent, key, steps[at], after)
		if err != nil {
			return fmt.Errorf("to %s: %w", steps[at].table, err)
		}
		after = last
		if stamped < sessionUsePropagationRows {
			at, after = at+1, nil
		}
	}
	if at >= len(steps) {
		_, err := tx.Exec(ctx, `delete from public.session_use_propagation where source_table = $1 and row_key = $2::jsonb`, parent, key)
		return err
	}
	_, err := tx.Exec(ctx, `update public.session_use_propagation set child_table = $3, after_key = $4::jsonb where source_table = $1 and row_key = $2::jsonb`,
		parent, key, steps[at].name(), after)
	return err
}

func (s propagationStep) name() string {
	if s.above {
		return "above:" + s.table
	}
	return s.table
}

// stampSessionUseBatch stamps one batch of the rows that step reaches from the row of parent that key names. It takes the
// rows in the order of their primary key from after on. A table without a primary key has no such order, so its batch is
// any of the rows whose stored keys are not the present ones.
func (l RowSecurityList) stampSessionUseBatch(ctx context.Context, tx pgx.Tx, parent string, key json.RawMessage, step propagationStep, after json.RawMessage) (int, json.RawMessage, error) {
	row, source := "t", "p"
	if step.above {
		row, source = "p", "t"
	}
	column := pgx.Identifier{l.KeyColumns(step.table)[0]}.Sanitize()
	reached := ` from public.` + step.table + ` ` + row + `, (select held.* from public.` + parent + ` held, jsonb_populate_record(null::public.` + parent +
		`, $1::jsonb) named where ` + sessionUseSameKey(sessionUseRowKeys(parent), "held", "named") + `) ` + source + ` where (` + step.on + `)`
	keys, err := sessionUsePrimaryKey(ctx, tx, step.table)
	if err != nil {
		return 0, nil, err
	}
	args := []any{key, sessionUsePropagationRows}
	var batch, same, last string
	if len(keys) == 0 {
		if step.above {
			return 0, nil, fmt.Errorf("%s has no primary key", step.table)
		}
		expected, err := l.keysOfRow(step.table, false)
		if err != nil {
			return 0, nil, err
		}
		batch = `select ` + row + `.ctid as place` + reached + ` and ` + l.holdsOtherKeys(step.table, expected)
		same, last = "changed.ctid = batch.place", "null::jsonb"
	} else {
		order := sessionUseKeyList(keys, row)
		batch = `select ` + order + reached
		if len(after) != 0 {
			batch += ` and (` + order + `) > (select ` + sessionUseKeyList(keys, "saved") + ` from jsonb_populate_record(null::public.` + step.table + `, $3::jsonb) saved)`
			args = append(args, after)
		}
		batch += ` order by ` + order
		descending := make([]string, len(keys))
		for index, key := range keys {
			descending[index] = "batch." + key + " desc"
		}
		same = sessionUseSameKey(keys, "changed", "batch")
		last = `(select ` + sessionUseKeySQL(keys, "batch") + ` from batch order by ` + strings.Join(descending, ", ") + ` limit 1)`
	}
	var stamped int
	var reachedLast json.RawMessage
	err = tx.QueryRow(ctx, `with batch as materialized (`+batch+` limit $2 for no key update of `+row+` nowait
		), stamped as (
			update public.`+step.table+` changed set `+column+` = changed.`+column+` from batch where `+same+` returning 1
		) select (select count(*) from batch), `+last, args...).Scan(&stamped, &reachedLast)
	return stamped, reachedLast, err
}
