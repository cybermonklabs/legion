package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const (
	firstRowPlace   = "(0,0)"
	pastRowPlaces   = "(4294967295,0)"
	sourceFillTries = 3
	sourceFillLimit = 5 * time.Second
)

// SourceOf is read, the protection stored on the row of table that id names, with that name and whether the row has no
// keys yet. A row that has its project and lacks its targets has none yet either.
func SourceOf(table, id string, read displaymodel.SearchProtection) displaymodel.SearchProtection {
	read.Table, read.ID = table, id
	read.Unfilled = read.Project == nil && (read.Owner == nil || !RowSecurityClasses.HoldsOwner(table)) ||
		RowSecurityClasses[table].HasTargets() && read.TargetProjectKeys == nil
	return read
}

// FillSources gives each row that a source names the keys that the key fill would give it, after the rows that it takes
// them from, and answers the sources in their order with the protection that their rows then store. A source whose row
// does not stand, or still has no keys, stays Unfilled. It writes nothing for a row that has its keys. Where a row could
// not be filled within sourceFillLimit, it answers the sources as they then stand together with the error. A request
// waits for FillSources, so its fill stops after 5 seconds and it says which sources still have no keys; its reads of the
// sources after the fill take ctx's own limit. One slow row alone can take three and a half seconds, and the placing of
// a session that another transaction holds a minute.
//
// It fills the sources that its caller names even while the key fill is paused. Like the fill's step
// agent_sessions_projects, it places a session before it fills a row that takes its project from that session, because
// the fill passes by a row that has its keys. It makes no row for an address that no session has written from, because
// such a row would say that Dispatch knows a session of that name. No production code calls FillSources yet: it is for a
// run of the command bar, before the run copies those sources.
//
// Each row is filled in a transaction of its own, under the key fill's timeouts, so what one call filled stays when
// another row fails. A row that takes longer than they allow is tried again after a pause, and one that another
// transaction holds is not. A caller in a transaction would take these rows after rows that the store's lock order
// places behind them, so the pool refuses it. The fill runs as the server's own work: where a request's viewer is set, a
// stamp places a conversation's file by what that viewer sees. An error names no row, since that can be a parent that the
// source's reader must not learn of. A caller takes the cut of a read at a past time off ctx first, since the fill writes.
func (s *Store) FillSources(ctx context.Context, sources []displaymodel.SearchProtection) ([]displaymodel.SearchProtection, error) {
	if err := checkOwnerRule(ctx, OwnerFillsCopiedSources); err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		return nil, nil
	}
	ctx = WithSystemWork(AsideFromRequest(ctx))
	places := map[string][]int{}
	named := map[string][]string{}
	for place, source := range sources {
		if class := RowSecurityClasses[source.Table]; class.installed() && class.FixedKeys == "" {
			places[source.Table] = append(places[source.Table], place)
			named[source.Table] = append(named[source.Table], source.ID)
		}
	}
	unfilled := s.fillNamedSources(ctx, named)
	filled := slices.Clone(sources)
	for table, ids := range named {
		if err := s.readSources(ctx, table, ids, func(at int, read displaymodel.SearchProtection) {
			filled[places[table][at]] = read
		}); err != nil {
			return nil, errors.Join(unfilled, fmt.Errorf("read the keys of the sources in %s: %w", table, err))
		}
	}
	return filled, unfilled
}

func (s *Store) fillNamedSources(ctx context.Context, named map[string][]string) error {
	ctx, cancel := s.clk().WithTimeout(ctx, sourceFillLimit)
	defer cancel()
	if err := s.recordFormerSessions(ctx, named["agent_sessions"]); err != nil {
		return err
	}
	owed, err := RowSecurityClasses.sourcesOwed(ctx, s.Pool, named)
	if err != nil {
		return err
	}
	if err := s.placeSourceSessions(ctx, owed); err != nil {
		return err
	}
	var failed []error
	for _, row := range owed {
		if err := s.fillSource(ctx, row); err != nil {
			failed = append(failed, fmt.Errorf("fill the keys of a row of %s: %w", row.table, err))
			if ctx.Err() != nil {
				break
			}
		}
	}
	return errors.Join(failed...)
}

type sourceRow struct{ table, id string }

func sourceID(table string) (column, kind string) {
	switch table {
	case "agent_sessions":
		return "id", "text"
	case "session_titles":
		return "session_id", "text"
	default:
		return "id", "uuid"
	}
}

func (l RowSecurityList) sourcesOwed(ctx context.Context, q Queryer, named map[string][]string) ([]sourceRow, error) {
	above := map[sourceRow][]sourceRow{}
	var found []sourceRow
	for len(named) != 0 {
		next := map[string][]string{}
		for _, table := range slices.Sorted(maps.Keys(named)) {
			rows, err := q.Query(ctx, l.sourcesOwedStatement(table), named[table])
			if err != nil {
				return nil, fmt.Errorf("read what the sources in %s take their keys from: %w", table, err)
			}
			type link struct {
				ID             string
				Above, AboveID *string
			}
			links, err := pgx.CollectRows(rows, pgx.RowToStructByPos[link])
			if err != nil {
				return nil, fmt.Errorf("read what the sources in %s take their keys from: %w", table, err)
			}
			for _, link := range links {
				row := sourceRow{table: table, id: link.ID}
				if _, seen := above[row]; !seen {
					above[row] = nil
					found = append(found, row)
				}
				if link.Above == nil {
					continue
				}
				parent := sourceRow{table: *link.Above, id: *link.AboveID}
				above[row] = append(above[row], parent)
				if _, seen := above[parent]; !seen {
					next[parent.table] = append(next[parent.table], parent.id)
				}
			}
		}
		named = next
	}
	owed := make([]sourceRow, 0, len(found))
	placed := make(map[sourceRow]bool, len(found))
	var place func(sourceRow)
	place = func(row sourceRow) {
		parents, unfilled := above[row]
		if !unfilled || placed[row] {
			return
		}
		placed[row] = true
		for _, parent := range parents {
			place(parent)
		}
		owed = append(owed, row)
	}
	for _, row := range found {
		place(row)
	}
	return owed, nil
}

func (l RowSecurityList) sourcesOwedStatement(table string) string {
	column, kind := sourceID(table)
	named := func(row string) string {
		return row + "." + column + " = any($1::" + kind + "[]) and (" + l.unfilledRow(table, row) + ")"
	}
	reads := []string{"select t." + column + "::text, null::text, null::text from public." + table + " t where " + named("t")}
	for _, parent := range l[table].edges() {
		if above := l[parent.Table]; l.gives(parent) && above.installed() && above.FixedKeys == "" {
			id, _ := sourceID(parent.Table)
			reads = append(reads, "select t."+column+"::text, '"+parent.Table+"', p."+id+"::text from public."+table+" t join public."+parent.Table+
				" p on ("+parent.On+") where "+named("t")+" and ("+l.unfilledRow(parent.Table, "p")+")")
		}
	}
	for _, source := range slices.Sorted(maps.Keys(l)) {
		for _, changed := range l[source].Changes {
			if changed.Table == table && l[source].installed() {
				id, _ := sourceID(source)
				reads = append(reads, "select p."+column+"::text, '"+source+"', t."+id+"::text from public."+source+" t join public."+table+
					" p on ("+changed.On+") where "+named("p")+" and ("+l.unfilledRow(source, "t")+")")
			}
		}
	}
	return strings.Join(reads, " union ")
}

func (l RowSecurityList) sourceFillStatement(table string) (string, error) {
	column, kind := sourceID(table)
	return l.keyStatement(table, "select t.ctid as row_place, t.* from public."+table+" t where ("+l.unfilledRow(table, "t")+") and t."+column+" = $3::"+kind)
}

func (s *Store) fillSource(ctx context.Context, row sourceRow) error {
	statement, err := RowSecurityClasses.sourceFillStatement(row.table)
	if err != nil {
		return err
	}
	return s.fillOne(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, keyFillTableSetting(row.table)); err != nil {
			return err
		}
		if err := prepareBounded(ctx, tx, statement); err != nil {
			return err
		}
		return tx.QueryRow(ctx, statement, firstRowPlace, pastRowPlaces, row.id).Scan(new(int64))
	})
}

func (s *Store) fillOne(ctx context.Context, fill func(pgx.Tx) error) error {
	for tries := 1; ; tries++ {
		err := s.fillBriefly(ctx, nil, fill)
		if !ranOutOfTime(ctx, err) || tries == sourceFillTries {
			return err
		}
		if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
			return err
		}
	}
}

var (
	formerSessionsNamed = heldToSessions(newSessionsOfEvents)
	formerSessionStored = heldToSessions(sessionsOfEvents)
)

func heldToSessions(statement string) string {
	return strings.NewReplacer(
		"from public.events e", `from (select held.ctid, held.* from public.events held
			where held.actor ->> 'kind' = 'session' and held.actor ->> 'id' = any($3::text[])
				or held.actor -> 'act' ->> 'session' = any($3::text[])) e`,
		"writer.session <> ''", "writer.session = any($3::text[]) and writer.session <> ''",
	).Replace(statement)
}

func (s *Store) recordFormerSessions(ctx context.Context, named []string) error {
	if len(named) == 0 {
		return nil
	}
	var former []string
	if err := s.Pool.QueryRow(ctx, formerSessionsNamed, firstRowPlace, pastRowPlaces, named).Scan(&former); err != nil {
		return fmt.Errorf("read which of %d sessions wrote before their row: %w", len(named), err)
	}
	for _, session := range former {
		if err := s.fillOne(ctx, func(tx pgx.Tx) error {
			if err := lockFirstUse(ctx, tx, session); err != nil {
				return err
			}
			if err := prepareBounded(ctx, tx, formerSessionStored); err != nil {
				return err
			}
			return tx.QueryRow(ctx, formerSessionStored, firstRowPlace, pastRowPlaces, []string{session}).Scan(new(int64), new(int64), new(int64))
		}); err != nil {
			return fmt.Errorf("record the session %s, which wrote before its row: %w", session, err)
		}
	}
	if err := s.PlaceSessions(ctx, named, nil, nil); err != nil {
		return fmt.Errorf("place %d sessions: %w", len(named), err)
	}
	return nil
}

func (l RowSecurityList) sourceSessionsStatement(table string) string {
	class := l[table]
	column, kind := sourceID(table)
	named := []string{"case when writer.actor ->> 'kind' = 'session' then writer.actor ->> 'id' else writer.actor -> 'act' ->> 'session' end"}
	for _, address := range []string{class.Owner, class.Recipient} {
		if address != "" {
			named = append(named, "substring(("+address+")::text from '^session:(.*)$')")
		}
	}
	statement := "select distinct named.session from public." + table + " t cross join lateral (select (" + class.writerActor() + ")::jsonb as actor) writer" +
		" cross join lateral unnest(array[" + strings.Join(named, ", ") + "]) named (session)" +
		" where t." + column + " = any($1::" + kind + "[]) and named.session <> ''" +
		" and not exists (select from public.projects known where known.key = writer.actor ->> 'project')"
	for _, parent := range class.Parents {
		if above := l[parent.Table]; !parent.Copy && !parent.Second && above.installed() && !above.Unkeyed {
			statement += " and not exists (select from public." + parent.Table + " p where (" + parent.On + ") and p." + above.KeyColumn() + " is not null)"
		}
	}
	return statement
}

const storeSessionsOfEntries = `
	insert into public.agent_sessions (id)
	select named.session from unnest($1::text[]) named (session)
	where octet_length(named.session) <= 1024
		and not exists (select from public.agent_sessions held where held.id = named.session)
		and exists (select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = named.session)
	order by named.session
	on conflict (id) do nothing`

type sourcePlacementTimingKey struct{}

func (s *Store) placeSourceSessions(ctx context.Context, owed []sourceRow) error {
	written := map[string][]string{}
	for _, row := range owed {
		if RowSecurityClasses[row.table].Writer {
			written[row.table] = append(written[row.table], row.id)
		}
	}
	var sessions []string
	for _, table := range slices.Sorted(maps.Keys(written)) {
		rows, err := s.Pool.Query(ctx, RowSecurityClasses.sourceSessionsStatement(table), written[table])
		if err != nil {
			return fmt.Errorf("read the sessions that the sources in %s name: %w", table, err)
		}
		named, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read the sessions that the sources in %s name: %w", table, err)
		}
		sessions = append(sessions, named...)
	}
	if len(sessions) == 0 {
		return nil
	}
	slices.Sort(sessions)
	sessions = slices.Compact(sessions)
	if err := s.fillBriefly(ctx, nil, func(tx pgx.Tx) error {
		note, _ := ctx.Value(sourcePlacementTimingKey{}).(func(uint32, time.Duration, error))
		began := time.Now()
		_, err := tx.Exec(ctx, storeSessionsOfEntries, sessions)
		if note != nil {
			note(pgxConnOf(tx).PgConn().PID(), time.Since(began), err)
		}
		return err
	}); err != nil {
		return fmt.Errorf("store the rows of %d sessions that the sources name: %w", len(sessions), err)
	}
	if err := s.PlaceSessions(ctx, sessions, nil, nil); err != nil {
		return fmt.Errorf("place %d sessions that the sources name: %w", len(sessions), err)
	}
	return nil
}

func (s *Store) readSources(ctx context.Context, table string, ids []string, found func(int, displaymodel.SearchProtection)) error {
	class := RowSecurityClasses[table]
	column, kind := sourceID(table)
	owner, targets := "null::text, null::text[]", "null::text[], false, null::text[]"
	if RowSecurityClasses.HoldsOwner(table) {
		owner = "t." + class.OwnerColumn() + ", t." + class.PartiesColumn()
	}
	switch {
	case class.HasTargets():
		targets = "t." + class.TargetColumn() + ", coalesce(t.target_owner_required, false), t.target_parties"
	case table == "agent_sessions":
		targets = "t.target_project_keys, false, null::text[]"
	}
	rows, err := s.Pool.Query(ctx, "select named.place - 1, t."+class.KeyColumn()+", "+owner+", "+targets+
		" from unnest($1::text[]) with ordinality named(id, place) join public."+table+" t on t."+column+" = named.id::"+kind, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at int
		var read displaymodel.SearchProtection
		if err := rows.Scan(&at, &read.Project, &read.Owner, &read.Parties,
			&read.TargetProjectKeys, &read.TargetOwnerRequired, &read.TargetParties); err != nil {
			return err
		}
		found(at, SourceOf(table, ids[at], read))
	}
	return rows.Err()
}
