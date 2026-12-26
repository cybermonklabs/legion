package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func guardRead(ctx context.Context, run pgmigrate.Locking, name, what string, read func(context.Context) error) error {
	err := run.RetryLockTimeouts(ctx, name, func(ctx context.Context) error {
		err := read(ctx)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.LockNotAvailable {
			return &pgmigrate.LockTimeoutError{Migration: name, Timeout: cmp.Or(run.Timeout, pgmigrate.LockTimeout),
				Err: fmt.Errorf("the large-table guard's read of %s: %w", what, err)}
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("the large-table guard's read of %s: %w", what, err)
	}
	return nil
}

func inPublic(n pgmigrate.RelationName) bool { return n.Known() && n.Schema == "" }

func recordedDefinitions(migrations []pgmigrate.Migration, recorded map[int]bool) []string {
	seen := map[string]bool{}
	var names []string
	for _, migration := range migrations {
		if !recorded[migration.Version] {
			continue
		}
		for _, name := range recordedDefinitionReadings.get(migration.SQL, readRecordedDefinitions) {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}

var recordedDefinitionReadings memo[[]string]

func readRecordedDefinitions(sql string) []string {
	lowered := strings.ToLower(sql)
	if !strings.Contains(lowered, "function") && !strings.Contains(lowered, "procedure") && !strings.Contains(lowered, "do") {
		return nil
	}
	statements, err := pgmigrate.ReadStatements(sql)
	if err != nil {
		return nil
	}
	var names []string
	for _, statement := range statements {
		if f, ok := statement.(pgmigrate.CreateFunction); ok && inPublic(f.Name) {
			names = append(names, f.Name.Name)
		}
	}
	return names
}

const catalogDefinitionsQuery = `select p.proname::text, p.oid::text, pg_get_functiondef(p.oid)
	from pg_proc p
	where p.prokind in ('f', 'p') and p.pronamespace = 'public'::regnamespace and p.proname = any($1::text[])
		and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	order by p.proname, p.oid`

type overloads struct{ all pgmigrate.Overloads }

func (o *overloads) read(st pgmigrate.Statement) {
	if f, ok := st.(pgmigrate.CreateFunction); ok && !inPublic(f.Name) {
		return
	}
	o.all.Read(st)
}

func (o *overloads) define(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
	if !inPublic(call) {
		return nil
	}
	return o.all.Define(call)
}

const catalogDefinitionReads = 3

func catalogOverloads(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string, names []string) (*overloads, error) {
	o := &overloads{}
	if len(names) == 0 {
		return o, nil
	}
	type definition struct{ name, oid, text string }
	var definitions []definition
	if err := guardRead(ctx, run, name, "the functions the recorded migrations define", func(ctx context.Context) error {
		var dropped []string
		for range catalogDefinitionReads {
			definitions, dropped = nil, nil
			rows, err := q.Query(ctx, catalogDefinitionsQuery, names)
			if err != nil {
				return err
			}
			var fn, oid string
			var text *string
			if _, err := pgx.ForEachRow(rows, []any{&fn, &oid, &text}, func() error {
				if text == nil {
					dropped = append(dropped, fn)
				} else {
					definitions = append(definitions, definition{fn, oid, *text})
				}
				return nil
			}); err != nil {
				return err
			}
			if len(dropped) == 0 {
				return nil
			}
		}
		return fmt.Errorf("another process dropped %s while each of %d reads of the definitions ran", strings.Join(dropped, ", "), catalogDefinitionReads)
	}); err != nil {
		return nil, err
	}
	for _, d := range definitions {
		o.read(catalogFunction(d.name, d.oid, d.text))
	}
	return o, nil
}

func catalogFunction(name, oid, text string) pgmigrate.CreateFunction {
	if statements, err := pgmigrate.ReadStatements(text); err == nil {
		for _, statement := range statements {
			if f, ok := statement.(pgmigrate.CreateFunction); ok {
				return f
			}
		}
	}
	return pgmigrate.CreateFunction{Name: pgmigrate.RelationName{Name: name}, Args: "the catalog's oid " + oid, Language: "unread"}
}

type migrationRead struct {
	migration pgmigrate.Migration
	admitted  bool
	listed    bool
	pieces    []pieceRead
}

type pieceRead struct {
	text       string
	placed     []pgmigrate.Placed
	err        error
	followed   []pgmigrate.FollowedStatement
	executed   []pgmigrate.FollowedStatement
	retained   []pgmigrate.FollowedStatement
	unfollowed error
}

type pieceStatement struct {
	statement pgmigrate.Statement
	placed    int
	effect    bool
}

func (p pieceRead) statements() iter.Seq[pieceStatement] {
	return func(yield func(pieceStatement) bool) {
		for i, placed := range p.placed {
			if !yield(pieceStatement{placed.Statement, i, !placed.Function && (placed.InBody || placed.Template)}) {
				return
			}
		}
		for i, statements := range [3][]pgmigrate.FollowedStatement{p.followed, p.executed, p.retained} {
			for _, followed := range statements {
				if !yield(pieceStatement{followed.Statement, -1, i != 0}) {
					return
				}
			}
		}
	}
}

func readPieces(pending []pgmigrate.Migration) []pgmigrate.Reading {
	readings := make([]pgmigrate.Reading, len(pending))
	onProcessors(len(pending), func(i int) {
		reading, err := pgmigrate.ReadPieces(pending[i].SQL)
		if err != nil {
			reading = pgmigrate.Reading{Pieces: []pgmigrate.Piece{{Text: pending[i].SQL, Err: err}}}
		}
		readings[i] = reading
	})
	return readings
}

func onProcessors(count int, read func(i int)) {
	workers := min(runtime.GOMAXPROCS(0), count)
	if workers < 2 {
		for i := range count {
			read(i)
		}
		return
	}
	var wait sync.WaitGroup
	next := make(chan int)
	for range workers {
		wait.Go(func() {
			for i := range next {
				read(i)
			}
		})
	}
	for i := range count {
		next <- i
	}
	close(next)
	wait.Wait()
}

func readPending(pending []pgmigrate.Migration, overloads *overloads, admitted pgmigrate.AdmittedTexts) []migrationRead {
	var bodies pgmigrate.FunctionBodies
	var possible []pgmigrate.CreateFunction
	var retainedRoots []pgmigrate.RelationName
	define := func(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
		found := overloads.define(call)
		if !inPublic(call) {
			return found
		}
		for _, candidate := range possible {
			if candidate.Name == call && !slices.Contains(found, candidate) {
				found = append(found, candidate)
			}
		}
		return found
	}
	reads := make([]migrationRead, len(pending))
	for i, reading := range readPieces(pending) {
		entry, ok := admitted.EntryOf(pending[i].Version, reading.Checksum)
		read := migrationRead{migration: pending[i], admitted: ok && entry.Landed, listed: ok && !entry.Landed}
		for _, piece := range reading.Pieces {
			p := pieceRead{text: piece.Text, placed: piece.Placed, err: piece.Err}
			if piece.Err == nil {
				changed := false
				candidate := func(st pgmigrate.Statement) {
					if f, ok := st.(pgmigrate.CreateFunction); ok && inPublic(f.Name) {
						if !slices.Contains(possible, f) {
							possible = append(possible, f)
							changed = true
						}
						return
					}
					overloads.read(st)
				}
				for _, placed := range piece.Placed {
					if placed.Function {
						continue
					}
					if placed.InBody || placed.Template {
						candidate(placed.Statement)
						continue
					}
					if f, ok := placed.Statement.(pgmigrate.CreateFunction); ok {
						possible = slices.DeleteFunc(possible, func(old pgmigrate.CreateFunction) bool { return old.Overload() == f.Overload() })
						changed = true
					}
					overloads.read(placed.Statement)
				}
				var executedErr, rootsErr, retainedErr error
				p.executed, executedErr = bodies.FollowExecutedCalls(piece.ExecutedCalls, define)
				for _, followed := range p.executed {
					if !followed.Retained {
						candidate(followed.Statement)
					}
				}
				roots, rootsErr := bodies.FollowedRetainedCalls(piece.ExecutedCalls, define)
				var unknown []pgmigrate.RelationName
				for _, root := range slices.Concat(roots, piece.RetainedCalls) {
					switch {
					case root.Placeholder != "":
						unknown = append(unknown, root)
					case !slices.Contains(retainedRoots, root):
						retainedRoots = append(retainedRoots, root)
						changed = true
					}
				}
				if len(unknown) > 0 {
					_, err := bodies.FollowRetainedCalls(unknown, define)
					rootsErr = errors.Join(rootsErr, err)
				}
				if changed && len(retainedRoots) > 0 {
					nested, err := bodies.FollowedRetainedCalls(retainedRoots, define)
					rootsErr = errors.Join(rootsErr, err)
					for _, root := range nested {
						if !slices.Contains(retainedRoots, root) {
							retainedRoots = append(retainedRoots, root)
						}
					}
					p.retained, retainedErr = bodies.FollowRetainedCalls(retainedRoots, define)
				}
				if !read.admitted {
					p.followed, p.unfollowed = bodies.FollowCalls(piece.Calls, define)
				}
				p.unfollowed = errors.Join(p.unfollowed, executedErr, rootsErr, retainedErr)
			}
			read.pieces = append(read.pieces, p)
		}
		reads[i] = read
	}
	return reads
}

var guardFactsQuery = `with recursive req as (select $1::jsonb as r),
wanted as (
	select c.oid
	from req
	cross join jsonb_array_elements_text(req.r->'relations') as q(name)
	join pg_class c on c.relname = q.name and c.relnamespace = 'public'::regnamespace
),
rels(oid) as (
	select oid from wanted
	union
	select i.indrelid from wanted w join pg_index i on i.indexrelid = w.oid
	union
	select h.inhrelid from rels join pg_inherits h on h.inhparent = rels.oid
)
select jsonb_build_object(
	'relations', coalesce((select jsonb_agg(jsonb_build_object(
		'oid', c.oid::bigint,
		'name', c.relname::text,
		'public', c.relnamespace = 'public'::regnamespace,
		'kind', c.relkind::text,
		'table', (select i.indrelid::bigint from pg_index i where i.indexrelid = c.oid),
		'parents', (select coalesce(jsonb_agg(h.inhparent::bigint), '[]') from pg_inherits h where h.inhrelid = c.oid)))
		from rels join pg_class c on c.oid = rels.oid), '[]'),
	'types', coalesce((select jsonb_agg(jsonb_build_object(
		'schema', (q.r->>'schema'),
		'name', (q.r->>'name'),
		'found', exists (select from pg_type t where t.typname = (q.r->>'name')
			and t.typnamespace in (select n.oid from pg_namespace n where n.nspname = any(s.schemas))),
		'domains', dom.domains, 'default_calls', dom.calls))
		from req
		cross join jsonb_array_elements(req.r->'types') as q(r)
		cross join lateral (select array(select jsonb_array_elements_text(q.r->'schemas')) as schemas) s
		cross join lateral (with recursive ` + fmt.Sprintf(domainChain, "(q.r->>'name')", "s.schemas") + `
			select coalesce(jsonb_agg(distinct d.typname::text), '[]') as domains,
				coalesce((select jsonb_agg(distinct p.proname::text) from dispatch_measure_d c2 join pg_type d2 on d2.oid = c2.dispatch_measure_oid
					cross join lateral regexp_matches(coalesce(d2.typdefaultbin::text, ''), ` + storedCallsPattern + `, 'g') as m(match)
					join pg_proc p on p.oid = (m.match)[2]::oid), '[]') as calls
			from dispatch_measure_d chain join pg_type d on d.oid = chain.dispatch_measure_oid) dom), '[]'))`

type factsRequest struct {
	Relations []string      `json:"relations"`
	Types     []typeRequest `json:"types"`
}

type typeRequest struct {
	Schema  string   `json:"schema"`
	Name    string   `json:"name"`
	Schemas []string `json:"schemas"`
}

type guardFacts struct {
	Relations []catalogRelation `json:"relations"`
	Types     []catalogType     `json:"types"`
}

type catalogRelation struct {
	OID     int64   `json:"oid"`
	Name    string  `json:"name"`
	Public  bool    `json:"public"`
	Kind    string  `json:"kind"`
	Table   int64   `json:"table"`
	Parents []int64 `json:"parents"`
}

type typeKey struct{ schema, name string }

type catalogType struct {
	Schema       string   `json:"schema"`
	Name         string   `json:"name"`
	Found        bool     `json:"found"`
	Domains      []string `json:"domains"`
	DefaultCalls []string `json:"default_calls"`
}

func readGuardFacts(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string, statements []pgmigrate.Statement) (guardFacts, error) {
	request := factsRequest{Relations: []string{}, Types: []typeRequest{}}
	seen := map[string]bool{}
	seenTypes := map[typeKey]bool{}
	for _, statement := range statements {
		for _, touch := range pgmigrate.Touches(statement) {
			if n := touch.Relation; (touch.Kind == pgmigrate.TouchRelation || touch.Kind == pgmigrate.TouchPart || touch.Kind == pgmigrate.TouchIdentity) && inPublic(n) && !seen[n.Name] {
				seen[n.Name] = true
				request.Relations = append(request.Relations, n.Name)
			}
		}
		if s, ok := statement.(pgmigrate.AddColumn); ok && !s.Column.Catalog {
			if key := (typeKey{s.Column.TypeSchema, s.Column.Type}); !seenTypes[key] {
				seenTypes[key] = true
				request.Types = append(request.Types, typeRequest{Schema: key.schema, Name: key.name, Schemas: searchPath(key.schema)})
			}
		}
	}
	text, err := json.Marshal(request)
	if err != nil {
		return guardFacts{}, err
	}
	var facts guardFacts
	err = guardRead(ctx, run, name, "the catalog's facts of what the pending migrations name", func(ctx context.Context) error {
		facts = guardFacts{}
		return q.QueryRow(ctx, guardFactsQuery, string(text)).Scan(&facts)
	})
	return facts, err
}
