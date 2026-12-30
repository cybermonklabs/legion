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
// row rules. SessionUseMissingDeciding says that a table's old entries still need a finished pass that began late enough.
const (
	SessionUseNothingMissing  SessionUseMissing = ""
	SessionUseMissingBroker   SessionUseMissing = "broker"
	SessionUseMissingDeciding SessionUseMissing = "deciding"
)

// SessionUseWorkStep is the answer of one step. Missing is what the preparation misses once the step commits. Progressed
// says that the step decided entries or finished a table. Unstorable names the tables that the step could not pass,
// because an entry there must take the project and its table keeps no second projects.
type SessionUseWorkStep struct {
	Missing    SessionUseMissing
	Progressed bool
	Unstorable []string
}

const (
	sessionUseWorkRows     = 500
	sessionUseWorkSessions = 100
	sessionUseWorkTaken    = 100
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
	name    string
	origins string
	held    string
	stores  bool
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

type sessionUseEntry struct {
	key     json.RawMessage
	held    bool
	origins []sessionUseOrigin
}

type sessionUseSwept struct {
	progressed bool
	unstorable bool
	unsealed   []string
}

type sessionUseJudge struct {
	work     sessionUseWork
	sessions map[string]SessionUseSession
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
		select case when broker_missing then 'broker' when exists (select from unnest($5::text[]) listed(name)
			where not exists (select from public.session_use_work work where work.project_key = $1 and work.revision = $2
				and work.source_table = listed.name and work.done_at is not null and work.started_at >= opens_at)) then 'deciding' else '' end
		from bound`, project, revision, since, brokerConfigured, slices.Sorted(maps.Keys(tables))).Scan(&missing); err != nil {
		return SessionUseMissingDeciding, fmt.Errorf("read what the preparation %d of %s misses: %w", revision, project, err)
	}
	return missing, nil
}

// StepSessionUseWork decides at most one page of one table's old entries for the preparation of project at revision, in
// the caller's transaction. An entry takes the project as a second project where a session that gave its words had used
// the project by the time they were written, and an unknown time counts as after the use. An entry whose session has no
// usable name takes it too. Every other entry stays.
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
	judge := sessionUseJudge{work: w, sessions: map[string]SessionUseSession{}}
	var unsealed []string
	for !step.Progressed {
		claim, err := w.claim(ctx, tx, untried)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return step, fmt.Errorf("claim session-use work on %s: %w", w.project, err)
		}
		untried = slices.DeleteFunc(untried, func(name string) bool { return name == claim.table })
		swept, err := w.sweep(ctx, tx, tables[claim.table], claim, judge)
		if err != nil {
			return step, fmt.Errorf("decide the old entries of %s for %s: %w", claim.table, w.project, err)
		}
		step.Progressed = swept.progressed
		if swept.unstorable {
			step.Unstorable = append(step.Unstorable, claim.table)
		}
		unsealed = append(unsealed, swept.unsealed...)
	}
	if !step.Progressed && len(unsealed) != 0 {
		if err := lockSessionUseState(ctx, tx); err != nil {
			return step, err
		}
		for _, session := range canonicalEvidenceStrings(unsealed) {
			if err := touchEvidenceSession(ctx, tx, session); err != nil {
				return step, err
			}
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

func (w sessionUseWork) sweep(ctx context.Context, tx pgx.Tx, table sessionUseWorkTable, claim sessionUseClaim, judge sessionUseJudge) (sessionUseSwept, error) {
	var swept sessionUseSwept
	keys, err := sessionUseWorkKey(ctx, tx, table.name)
	if err != nil {
		return swept, err
	}
	entries, err := w.page(ctx, tx, table, keys, claim.after)
	if err != nil {
		return swept, err
	}
	known := len(judge.sessions)
	var taken []json.RawMessage
	var places []int
	passed := 0
	for _, entry := range entries {
		if passed != 0 && (len(judge.sessions)-known >= sessionUseWorkSessions || len(taken) >= sessionUseWorkTaken) {
			break
		}
		if !entry.held {
			takes, unsealed, err := judge.decide(ctx, tx, entry.origins)
			if err != nil {
				return swept, err
			}
			if len(unsealed) != 0 {
				swept.unsealed = unsealed
				break
			}
			if takes && !table.stores {
				swept.unstorable = true
				break
			}
			if takes {
				taken, places = append(taken, entry.key), append(places, passed)
			}
		}
		passed++
	}
	written, err := w.protect(ctx, tx, table, keys, taken)
	if err != nil {
		return swept, err
	}
	for index, place := range places {
		if !slices.Contains(written, index+1) {
			passed = place
			break
		}
	}
	done := passed == len(entries) && len(entries) < w.rows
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

func (w sessionUseWork) page(ctx context.Context, tx pgx.Tx, table sessionUseWorkTable, keys []string, after json.RawMessage) ([]sessionUseEntry, error) {
	columns, saved, object := make([]string, 0, len(keys)), make([]string, 0, len(keys)), make([]string, 0, len(keys))
	for _, key := range keys {
		column := pgx.Identifier{key}.Sanitize()
		columns = append(columns, "t."+column)
		saved = append(saved, "saved."+column)
		object = append(object, QuoteLiteral(key)+", t."+column)
	}
	order := strings.Join(columns, ", ")
	args := []any{w.project, w.rows}
	where := ""
	if len(after) != 0 {
		where = " where (" + order + ") > (select " + strings.Join(saved, ", ") + " from jsonb_populate_record(null::public." + table.name + ", $3::jsonb) saved)"
		args = append(args, after)
	}
	rows, err := tx.Query(ctx, `with page as materialized (select t.* from public.`+table.name+` t`+where+` order by `+order+` limit $2)
		select jsonb_build_object(`+strings.Join(object, ", ")+`), `+table.held+`, case when `+table.held+` then '[]'::jsonb else (
			select coalesce(jsonb_agg(jsonb_build_object('session', origin.session, 'written_at', origin.written_at)), '[]'::jsonb) from (`+table.origins+`) origin) end
		from page t order by `+order, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []sessionUseEntry
	for rows.Next() {
		var entry sessionUseEntry
		if err := rows.Scan(&entry.key, &entry.held, &entry.origins); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (w sessionUseWork) protect(ctx context.Context, tx pgx.Tx, table sessionUseWorkTable, keys []string, taken []json.RawMessage) ([]int, error) {
	if len(taken) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(taken)
	if err != nil {
		return nil, err
	}
	columns, named, held := make([]string, 0, len(keys)), make([]string, 0, len(keys)), make([]string, 0, len(keys))
	for _, key := range keys {
		column := pgx.Identifier{key}.Sanitize()
		columns = append(columns, "t."+column)
		named = append(named, "t."+column+" = named."+column)
		held = append(held, "t."+column+" = entry."+column)
	}
	rows, err := tx.Query(ctx, `with entry as materialized (
			select `+strings.Join(columns, ", ")+`, given.place from jsonb_array_elements($2::jsonb) with ordinality given(key, place)
			cross join lateral jsonb_populate_record(null::public.`+table.name+`, given.key) named
			join public.`+table.name+` t on `+strings.Join(named, " and ")+`
			for no key update of t skip locked
		)
		update public.`+table.name+` t set copied_project_keys = array(select distinct project
			from unnest(coalesce(t.copied_project_keys, array[null]::text[]) || array[$1::text]) project order by project)
		from entry where `+strings.Join(held, " and ")+` returning entry.place`, w.project, body)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

func (j sessionUseJudge) decide(ctx context.Context, tx pgx.Tx, origins []sessionUseOrigin) (bool, []string, error) {
	var unsealed []string
	for _, origin := range origins {
		if origin.Session == nil || !validEvidenceSession(*origin.Session) {
			return true, nil, nil
		}
		session, read := j.sessions[*origin.Session]
		if !read {
			var err error
			if session, err = ReadSessionUseSession(ctx, tx, *origin.Session, j.work.brokerConfigured); err != nil {
				return false, nil, err
			}
			j.sessions[*origin.Session] = session
		}
		line, used := session.ProjectTimes[j.work.project]
		if used && (line == nil || origin.WrittenAt == nil || !origin.WrittenAt.Before(*line)) {
			return true, nil, nil
		}
		if !session.Sealed {
			unsealed = append(unsealed, *origin.Session)
		}
	}
	return false, unsealed, nil
}

func sessionUseWorkKey(ctx context.Context, q Queryer, table string) ([]string, error) {
	var keys []string
	if err := q.QueryRow(ctx, `select array_agg(a.attname::text order by k.ordinality) from pg_catalog.pg_index i
		cross join lateral unnest(i.indkey) with ordinality k(attnum, ordinality)
		join pg_catalog.pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
		where i.indrelid = $1::regclass and i.indisprimary and k.ordinality <= i.indnkeyatts`, "public."+table).Scan(&keys); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("session-use work needs the primary key of %s", table)
	}
	return keys, nil
}

var sessionUseWorkTables = sync.OnceValues(func() (map[string]sessionUseWorkTable, error) {
	tables := map[string]sessionUseWorkTable{}
	for name, class := range RowSecurityClasses {
		if !class.installed() || len(class.CustomKeyColumns) != 0 || len(class.SessionOrigins) == 0 && len(sessionUseSources(class.Targets, true)) == 0 {
			continue
		}
		origins, err := sessionUseOrigins(name, nil)
		if err != nil {
			return nil, err
		}
		if origins == "" {
			continue
		}
		var held []string
		if !class.TargetOnly {
			held = append(held, "coalesce(t."+class.KeyColumn()+" = $1, false)")
		}
		if class.EachTarget {
			held = append(held, "coalesce($1 = any(t."+class.TargetColumn()+"), false)")
		}
		tables[name] = sessionUseWorkTable{name: name, origins: origins, held: "(" + strings.Join(held, " or ") + ")", stores: class.EachTarget}
	}
	return tables, nil
})

func sessionUseSources(targets []RowSecurityParent, copiedOnly bool) []RowSecurityParent {
	same := func(edge RowSecurityParent) func(RowSecurityParent) bool {
		return func(other RowSecurityParent) bool { return other.Table == edge.Table && other.On == edge.On }
	}
	seconds := slices.DeleteFunc(slices.Clone(targets), func(edge RowSecurityParent) bool { return !edge.Second })
	live := slices.DeleteFunc(slices.Clone(seconds), func(edge RowSecurityParent) bool { return edge.Copy })
	var sources []RowSecurityParent
	for _, edge := range seconds {
		if copiedOnly && slices.ContainsFunc(live, same(edge)) || slices.ContainsFunc(sources, same(edge)) {
			continue
		}
		sources = append(sources, edge)
	}
	return sources
}

func sessionUseOrigins(name string, path []string) (string, error) {
	own, err := RowSecurityClasses.SessionOriginsSQL(name)
	if err != nil {
		return "", err
	}
	var origins, again []string
	if own != noSessionOrigins {
		origins = append(origins, "select origin.session, origin.written_at from ("+own+") origin")
	}
	sources := sessionUseSources(RowSecurityClasses[name].Targets, len(path) == 0)
	path = append(slices.Clone(path), name)
	for _, edge := range sources {
		if edge.Table == name {
			again = append(again, "("+edge.On+")")
			continue
		}
		if slices.Contains(path, edge.Table) {
			continue
		}
		given, err := sessionUseOrigins(edge.Table, path)
		if err != nil {
			return "", err
		}
		if given != "" {
			origins = append(origins, "select origin.session, origin.written_at from (select p.* from public."+edge.Table+" p where "+edge.On+
				") t cross join lateral ("+given+") origin")
		}
	}
	if len(origins) == 0 {
		return "", nil
	}
	all := strings.Join(origins, " union all ")
	if len(again) == 0 {
		return all, nil
	}
	return "with recursive copied as (select t.* union all select p.* from copied t join public." + name + " p on " + strings.Join(again, " or ") +
		") select origin.session, origin.written_at from copied t cross join lateral (" + all + ") origin", nil
}
