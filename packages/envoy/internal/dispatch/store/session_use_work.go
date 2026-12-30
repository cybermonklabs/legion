package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// SessionUseMissing names the first part that a project's preparation still misses before its old entries are decided.
type SessionUseMissing string

// SessionUseMissingBroker says that a configured broker has not finished its takeover for the current activation of the
// row rules. SessionUseMissingDeciding says that a table's old entries still need a finished pass that began late enough,
// or that rows which take keys from a decided entry do not have them yet.
const (
	SessionUseNothingMissing  SessionUseMissing = ""
	SessionUseMissingBroker   SessionUseMissing = "broker"
	SessionUseMissingDeciding SessionUseMissing = "deciding"
)

// SessionUseWorkStep is the answer of one step. Missing is what the preparation misses once the step commits. Progressed
// says that the step passed entries, finished a table or recorded a session. Unstorable names the tables that the step
// could not pass, because an entry there must take a key and its table keeps no second projects.
type SessionUseWorkStep struct {
	Missing    SessionUseMissing
	Progressed bool
	Unstorable []string
}

const (
	sessionUseWorkRows     = 500
	sessionUseWorkSessions = 100
	sessionUseWorkTaken    = 25
)

const sessionUseBoundSQL = `with ended as (
		select case when $4::boolean then (select s.takeover_end
			from public.session_use_state s cross join public.row_security_switch r cross join public.session_use_census c
			where s.singleton and r.singleton and c.singleton and s.takeover_activation::timestamptz = r.turned_on_at
				and c.completed_at is not null and c.completed_activation is not distinct from ` + evidenceActivationSQL + `) end as ended_at
	), bound as (
		select $4::boolean and ended_at is null as broker_missing, greatest($3::timestamptz, ended_at) + interval '11 minutes' as opens_at from ended
	)`

const sessionUseWorkRestarts = `(not broker_missing and clock_timestamp() >= opens_at and work.started_at < opens_at)`

type sessionUseWork struct {
	project          string
	revision         int64
	since            time.Time
	brokerConfigured bool
	rows             int
}

type sessionUseWorkTable struct {
	name   string
	given  string
	held   string
	stores bool
}

type sessionUseClaim struct {
	table     string
	after     json.RawMessage
	startedAt time.Time
}

type sessionUseOrigin struct {
	Session   *string    `json:"session"`
	WrittenAt *time.Time `json:"written_at"`
}

func (o sessionUseOrigin) named() bool { return o.Session != nil && validEvidenceSession(*o.Session) }

type sessionUseEntry struct {
	key     json.RawMessage
	origins []sessionUseOrigin
}

type sessionUseSwept struct {
	progressed bool
	unstorable bool
}

type sessionUseFacts struct {
	waits bool
	used  bool
	line  *time.Time
}

// ReadSessionUseMissing answers from the database alone what the preparation of project at revision still misses. A table
// counts only with a finished pass that began 11 minutes or more after both since and the end of the broker's takeover.
// So a later since, a moved takeover or a newly listed table reopens the question. An error comes with
// SessionUseMissingDeciding.
func ReadSessionUseMissing(ctx context.Context, q Queryer, project string, revision int64, since time.Time, brokerConfigured bool) (SessionUseMissing, error) {
	tables, err := sessionUseWorkTables()
	if err != nil {
		return SessionUseMissingDeciding, err
	}
	var missing SessionUseMissing
	if err := q.QueryRow(ctx, sessionUseBoundSQL+`
		select case when broker_missing then 'broker' when exists (select from public.session_use_propagation)
			or exists (select from unnest($5::text[]) listed(name)
				where not exists (select from public.session_use_work work where work.project_key = $1 and work.revision = $2
					and work.source_table = listed.name and work.done_at is not null and work.started_at >= opens_at)) then 'deciding' else '' end
		from bound`, project, revision, since, brokerConfigured, slices.Sorted(maps.Keys(tables))).Scan(&missing); err != nil {
		return SessionUseMissingDeciding, fmt.Errorf("read what the preparation %d of %s misses: %w", revision, project, err)
	}
	return missing, nil
}

// StepSessionUseWork passes at most one page of one table's old entries for the preparation of project at revision, in the
// caller's transaction. An entry takes the project as a second project where a session that gave its words had used the
// project by the time they were written, and an unknown time counts as after the use. An entry whose session has no
// usable name takes it too. An entry of a session whose uses are not all known takes a mark instead and waits, and the
// walk goes on. Every other entry stays.
//
// The caller commits each step alone and takes the next one while a step progressed. A step that did not progress waits
// for the broker, for a row that another transaction holds, or for storage (Unstorable), so the caller pauses before the
// next. The place in each table commits with the entries it covers, so any process resumes there, and processes that step
// at the same time take different tables. A step gives way to a request that holds what it needs: it fails with
// lock_not_available, and the caller rolls back and steps again.
//
// Passes that begin before the bound of ReadSessionUseMissing protect entries early, and repeat once it has passed.
func StepSessionUseWork(ctx context.Context, tx pgx.Tx, project string, revision int64, since time.Time, brokerConfigured bool) (SessionUseWorkStep, error) {
	return sessionUseWork{project: project, revision: revision, since: since, brokerConfigured: brokerConfigured, rows: sessionUseWorkRows}.step(ctx, tx)
}

func (w sessionUseWork) step(ctx context.Context, tx pgx.Tx) (SessionUseWorkStep, error) {
	step := SessionUseWorkStep{Missing: SessionUseMissingDeciding}
	tables, err := sessionUseWorkTables()
	if err != nil {
		return step, err
	}
	if _, err := tx.Exec(ctx, limitSessionUse); err != nil {
		return step, fmt.Errorf("limit the session-use work on %s: %w", w.project, err)
	}
	if err := storeSessionUseBroker(ctx, tx, w.brokerConfigured); err != nil {
		return step, fmt.Errorf("record whether a broker is configured: %w", err)
	}
	untried := slices.Sorted(maps.Keys(tables))
	if _, err := tx.Exec(ctx, `insert into public.session_use_work (project_key, revision, source_table)
		select $1, $2, listed.name from unnest($3::text[]) listed(name)
		where not exists (select from public.session_use_work work where work.project_key = $1 and work.revision = $2 and work.source_table = listed.name)
		on conflict do nothing`, w.project, w.revision, untried); err != nil {
		return step, fmt.Errorf("list the session-use work on %s: %w", w.project, err)
	}
	if _, err := tx.Exec(ctx, keyFillLockSetting); err != nil {
		return step, err
	}
	for !step.Progressed {
		claim, err := w.claim(ctx, tx, untried)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return step, fmt.Errorf("claim session-use work on %s: %w", w.project, err)
		}
		untried = slices.DeleteFunc(untried, func(name string) bool { return name == claim.table })
		swept, err := w.sweep(ctx, tx, tables[claim.table], claim)
		if err != nil {
			return step, fmt.Errorf("decide the old entries of %s for %s: %w", claim.table, w.project, err)
		}
		step.Progressed = swept.progressed
		if swept.unstorable {
			step.Unstorable = append(step.Unstorable, claim.table)
		}
	}
	step.Missing, err = ReadSessionUseMissing(ctx, tx, w.project, w.revision, w.since, w.brokerConfigured)
	return step, err
}

func (w sessionUseWork) claim(ctx context.Context, tx pgx.Tx, untried []string) (sessionUseClaim, error) {
	var claim sessionUseClaim
	err := tx.QueryRow(ctx, sessionUseBoundSQL+`
		select work.source_table, case when not `+sessionUseWorkRestarts+` then work.after_key end,
			case when `+sessionUseWorkRestarts+` or work.after_key is null then clock_timestamp() else work.started_at end
		from bound cross join public.session_use_work work
		where work.project_key = $1 and work.revision = $2 and work.source_table = any($5::text[]) and (work.done_at is null or `+sessionUseWorkRestarts+`)
		order by work.source_table limit 1 for update of work skip locked`,
		w.project, w.revision, w.since, w.brokerConfigured, untried).Scan(&claim.table, &claim.after, &claim.startedAt)
	return claim, err
}

func (w sessionUseWork) sweep(ctx context.Context, tx pgx.Tx, table sessionUseWorkTable, claim sessionUseClaim) (sessionUseSwept, error) {
	var swept sessionUseSwept
	entries, err := w.page(ctx, tx, table, claim.after)
	if err != nil {
		return swept, err
	}
	read := len(entries)
	entries, sessions := boundSessionUseEntries(entries)
	entered, err := enterWaitingSessions(ctx, tx, sessions)
	if err != nil {
		return swept, err
	}
	if entered != 0 {
		// The record of a session locks the state that every use of a session writes, so it commits before the page is judged.
		swept.progressed = true
		return swept, nil
	}
	whole := read < w.rows && len(entries) == read
	facts, err := w.facts(ctx, tx, sessions)
	if err != nil {
		return swept, err
	}
	var taken []json.RawMessage
	var places []int
	passed := len(entries)
	for place, entry := range entries {
		if !slices.ContainsFunc(entry.origins, func(origin sessionUseOrigin) bool { return origin.takes(facts) }) {
			continue
		}
		if !table.stores || len(taken) == sessionUseWorkTaken {
			swept.unstorable, passed = !table.stores, place
			break
		}
		taken, places = append(taken, entry.key), append(places, place)
	}
	written, err := w.rewrite(ctx, tx, table.name, taken)
	if err != nil {
		return swept, err
	}
	for index, place := range places {
		if !slices.Contains(written, index+1) {
			passed = place
			break
		}
	}
	done := whole && passed == len(entries)
	swept.progressed = passed != 0 || done || len(written) != 0
	if passed == 0 && !done {
		return swept, nil
	}
	var last json.RawMessage
	if !done {
		last = entries[passed-1].key
	}
	_, err = tx.Exec(ctx, `update public.session_use_work set started_at = $4, after_key = $5, done_at = case when $6 then clock_timestamp() end
		where project_key = $1 and revision = $2 and source_table = $3`, w.project, w.revision, table.name, claim.startedAt, last, done)
	return swept, err
}

// The waiting job decides an entry for each session that it already waits for, so the walk leaves those out.
func (w sessionUseWork) page(ctx context.Context, tx pgx.Tx, table sessionUseWorkTable, after json.RawMessage) ([]sessionUseEntry, error) {
	keys := sessionUseRowKeys(table.name)
	order := sessionUseKeyList(keys, "t")
	args := []any{w.project, w.rows}
	where := ""
	if len(after) != 0 {
		where = " where (" + order + ") > (select " + sessionUseKeyList(keys, "saved") + " from jsonb_populate_record(null::public." + table.name + ", $3::jsonb) saved)"
		args = append(args, after)
	}
	rows, err := tx.Query(ctx, `with page as materialized (
			select `+sessionUseKeySQL(keys, "t")+` as row_key, `+table.given+` as given_row, `+table.held+` as held, row_number() over (order by `+order+`) as place
			from public.`+table.name+` t`+where+` order by `+order+` limit $2
		)
		select page.row_key, case when page.held then '[]'::jsonb else (
			select coalesce(jsonb_agg(jsonb_build_object('session', origin.session, 'written_at', origin.written_at)), '[]'::jsonb)
			from public.`+table.name+`_session_origins(page.given_row, '{}'::text[]) origin
			where not exists (select from public.session_use_waiting line
				where line.source_table = '`+table.name+`' and line.row_key = page.row_key and line.session_id = origin.session)) end
		from page order by page.place`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (entry sessionUseEntry, err error) {
		return entry, row.Scan(&entry.key, &entry.origins)
	})
}

func boundSessionUseEntries(entries []sessionUseEntry) ([]sessionUseEntry, []string) {
	named := map[string]bool{}
	for place, entry := range entries {
		if place != 0 && len(named) >= sessionUseWorkSessions {
			entries = entries[:place]
			break
		}
		for _, origin := range entry.origins {
			if origin.named() {
				named[*origin.Session] = true
			}
		}
	}
	return entries, slices.Sorted(maps.Keys(named))
}

func (w sessionUseWork) facts(ctx context.Context, tx pgx.Tx, sessions []string) (map[string]sessionUseFacts, error) {
	facts := make(map[string]sessionUseFacts, len(sessions))
	if len(sessions) == 0 {
		return facts, nil
	}
	rows, err := tx.Query(ctx, `select named.session, public.session_use_waits(named.session, 'old', clock_timestamp()) is not null,
			facts.project_times ? $1::text, (facts.project_times ->> $1::text)::timestamptz
		from unnest($2::text[]) named(session) cross join lateral public.session_use_facts(named.session) facts`, w.project, sessions)
	if err != nil {
		return nil, fmt.Errorf("read the uses of the sessions of a page: %w", err)
	}
	var session string
	var read sessionUseFacts
	_, err = pgx.ForEachRow(rows, []any{&session, &read.waits, &read.used, &read.line}, func() error {
		facts[session] = read
		return nil
	})
	return facts, err
}

func (o sessionUseOrigin) takes(facts map[string]sessionUseFacts) bool {
	if !o.named() {
		return true
	}
	session := facts[*o.Session]
	return session.waits || session.used && (session.line == nil || o.WrittenAt == nil || !o.WrittenAt.Before(*session.line))
}

func (w sessionUseWork) rewrite(ctx context.Context, tx pgx.Tx, table string, taken []json.RawMessage) ([]int, error) {
	if len(taken) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `select set_config('dispatch.session_use_project', $1, true)`, w.project); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, boundSessionUse); err != nil {
		return nil, err
	}
	return rewriteSessionUseEntries(ctx, tx, table, taken)
}

func sessionUsePrimaryKey(ctx context.Context, q Queryer, table string) ([]string, error) {
	var keys []string
	err := q.QueryRow(ctx, `select coalesce(array_agg(a.attname::text order by k.ordinality), '{}') from pg_catalog.pg_index i
		cross join lateral unnest(i.indkey) with ordinality k(attnum, ordinality)
		join pg_catalog.pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
		where i.indrelid = $1::regclass and i.indisprimary and k.ordinality <= i.indnkeyatts`, "public."+table).Scan(&keys)
	return keys, err
}

// The walk and the waiting job write only the tables whose entries wait by lines of their own: every other row takes its
// marks from the rows that it follows.
var sessionUseWorkTables = sync.OnceValues(func() (map[string]sessionUseWorkTable, error) {
	tables := map[string]sessionUseWorkTable{}
	for name, class := range RowSecurityClasses {
		if !RowSecurityClasses.judgesSessionUse(name) {
			continue
		}
		given, err := RowSecurityClasses.sessionOriginRowSQL(name, "t")
		if err != nil {
			return nil, err
		}
		held := []string{"coalesce($1 = any(t.copied_project_keys), false)"}
		if !class.TargetOnly {
			held = append(held, "coalesce(t."+class.KeyColumn()+" = $1, false)")
		}
		tables[name] = sessionUseWorkTable{name: name, given: given, held: "(" + strings.Join(held, " or ") + ")", stores: class.EachTarget}
	}
	return tables, nil
})
