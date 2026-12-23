package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// guardRead runs read, one statement of the guard's read of what, under run, tried again within
// the run's retry budget where it waits for a lock past the run's lock_timeout (SQLSTATE 55P03):
// each size it reads takes ACCESS SHARE on its table, so behind a holder of ACCESS EXCLUSIVE it
// waits only lock_timeout. name is the run's first pending migration, which the retry's lines name.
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

// inPublic says whether n names an object of public: the reader reads a written public as empty.
func inPublic(n pgmigrate.RelationName) bool { return n.Known() && n.Schema == "" }

// recordedDefinitions is the name of each function or procedure of public a recorded migration of
// migrations defines, whose definitions the catalog holds: the set's text says which names are
// migrations', so no extension's function is followed. A text the reader refuses defines nothing,
// as PostgreSQL refuses it too.
func recordedDefinitions(migrations []pgmigrate.Migration, recorded map[int]bool) []string {
	seen := map[string]bool{}
	var names []string
	for _, migration := range migrations {
		if !recorded[migration.Version] {
			continue
		}
		statements, err := pgmigrate.ReadStatements(migration.SQL)
		if err != nil {
			continue
		}
		for _, statement := range statements {
			if f, ok := statement.(pgmigrate.CreateFunction); ok && inPublic(f.Name) && !seen[f.Name.Name] {
				seen[f.Name.Name] = true
				names = append(names, f.Name.Name)
			}
		}
	}
	return names
}

// catalogDefinitionsQuery is PostgreSQL's writing (pg_get_functiondef) of every overload of each
// function and procedure of public named in $1 that no extension owns: an aggregate has no
// definition to write, and prosrc is empty for a begin atomic body, which pg_get_functiondef
// writes out.
const catalogDefinitionsQuery = `select p.proname::text, p.oid::text, pg_get_functiondef(p.oid)
	from pg_proc p
	where p.prokind in ('f', 'p') and p.pronamespace = 'public'::regnamespace and p.proname = any($1::text[])
		and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	order by p.proname, p.oid`

// overloadKey is one overload of a function of public: its name and its arguments' types
// (CreateFunction.Args).
type overloadKey struct{ name, args string }

// overloads is each function of public the guard follows a call to, by overload: the catalog's
// definition of each function a recorded migration defines, replaced or joined, statement by
// statement of the run, by each pending migration's definitions.
type overloads struct {
	order []overloadKey
	defs  map[overloadKey]pgmigrate.CreateFunction
}

func (o *overloads) add(f pgmigrate.CreateFunction) {
	if !inPublic(f.Name) {
		return
	}
	key := overloadKey{f.Name.Name, f.Args}
	if _, ok := o.defs[key]; !ok {
		o.order = append(o.order, key)
	}
	o.defs[key] = f
}

// define is pgmigrate.FollowCalls' lookup: every overload of call's name in public. A call of
// another schema's function reaches no migration's, since the reader refuses a definition outside
// public at any size.
func (o *overloads) define(call pgmigrate.RelationName) []pgmigrate.CreateFunction {
	if !inPublic(call) {
		return nil
	}
	var found []pgmigrate.CreateFunction
	for _, key := range o.order {
		if key.name == call.Name {
			found = append(found, o.defs[key])
		}
	}
	return found
}

// catalogDefinitionReads is how many times catalogOverloads reads the definitions in a row where
// each read finds a function dropped while it ran.
const catalogDefinitionReads = 3

// catalogOverloads reads, in one statement, the catalog's definition of every overload of each of
// names into the overloads the guard follows. A definition the reader cannot read is followed as a
// body of a language it does not read, which it refuses wherever a migration of the run calls it.
// pg_get_functiondef reads the catalog as it stands, not the statement's snapshot, so a function
// that another process's migration drops while the statement runs comes back with no definition;
// that migration may have made it again under a new oid, which only a later snapshot lists, so the
// statement runs again, up to catalogDefinitionReads times, until it reads every definition it lists.
func catalogOverloads(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string, names []string) (*overloads, error) {
	o := &overloads{defs: map[overloadKey]pgmigrate.CreateFunction{}}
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
		o.add(catalogFunction(d.name, d.oid, d.text))
	}
	return o, nil
}

// catalogFunction is the CreateFunction the reader reads from text, PostgreSQL's writing of the
// function name of public of oid; where it reads none, one of that name in a language it does not
// read, under an Args of its own, so a call of it is refused rather than passed.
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

// migrationRead is a pending migration as the guard reads it: whether the store's list admits it as
// a landed text, written as it is, or lists it as a new text, whose do bodies' DDL alone the entry
// lifts (pgmigrate.BodyDDL), and each piece of its text.
type migrationRead struct {
	migration pgmigrate.Migration
	admitted  bool
	listed    bool
	pieces    []pieceRead
}

// pieceRead is one piece of a migration's text, a top-level statement's text
// (pgmigrate.StatementTexts): the text, each statement it runs with its place, or why the reader
// cannot read it, and the statements of each body its calls reach (pgmigrate.FollowCalls), or why
// the guard cannot follow one.
type pieceRead struct {
	text       string
	placed     []pgmigrate.Placed
	err        error
	followed   []pgmigrate.FollowedStatement
	unfollowed error
}

// readPieces reads each of pending (onProcessors) from one lexing of its text
// (pgmigrate.ReadPieces): the checksum of its tokens, by which the store's list names it, and each
// top-level statement's text and reading, so the text of each is at hand where the runner measures
// a table right before it (guardPlan). A text the lexer refuses is one piece that holds the lexer's
// error. On a cold migration this read of every migration's text is almost all of the guard's time.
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

// onProcessors runs read(i) once for each i below count, on as many processors as the process may
// use, and returns once every call has: the guard's and the step's reads of a run's migration
// texts, one after another, leave the other processors idle while the database waits. Each read is
// of one text alone, so it reads what it would read in order. A single text, and a process that
// may use one processor, are read where they stand.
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

// readPending reads each pending migration (readPieces), with its entry of admitted, and, but for a
// landed text, follows each call of its pieces in order to the definitions of overloads, which each
// top-level definition of a piece joins for the pieces after it.
func readPending(pending []pgmigrate.Migration, overloads *overloads, admitted pgmigrate.AdmittedTexts) []migrationRead {
	var bodies pgmigrate.FunctionBodies
	reads := make([]migrationRead, len(pending))
	for i, reading := range readPieces(pending) {
		entry, ok := admitted.EntryOf(pending[i].Version, reading.Checksum)
		read := migrationRead{migration: pending[i], admitted: ok && entry.Landed, listed: ok && !entry.Landed}
		for _, piece := range reading.Pieces {
			p := pieceRead{text: piece.Text, placed: piece.Placed, err: piece.Err}
			if piece.Err == nil && !read.admitted {
				p.followed, p.unfollowed = bodies.FollowCalls(piece.Calls, overloads.define)
			}
			read.pieces = append(read.pieces, p)
			for _, placed := range piece.Placed {
				if f, ok := placed.Statement.(pgmigrate.CreateFunction); ok && !placed.InBody && !placed.Template {
					overloads.add(f)
				}
			}
		}
		reads[i] = read
	}
	return reads
}

// guardFactsQuery reads, in one statement, the catalog's facts the guard's read before the run
// places the run's statements with, for what $1 (factsRequest) names: each relation of public of
// those names, the table of each index among them, and each table one of these is a partition or an
// inheritance child of at any depth (pg_inherits), with its kind, whether public holds it, an
// index's table and the tables it is a partition or an inheritance child of; and each type an added
// column names, by its written schema and name, with whether a schema its written schema reaches
// (searchPath) holds a type of that name, the domains of each chain of each of those types, and the
// functions a default of a chain calls (the funcid and opfuncid of typdefaultbin, since PostgreSQL
// records no pg_depend row for a built-in function). Sizes and the entries' conditions are the
// measure's to read (measureVerdict).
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
	select h.inhparent from rels join pg_inherits h on h.inhrelid = rels.oid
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

// factsRequest is what the guard asks guardFactsQuery about: the name of each relation of public
// the run's statements name and each type an added column names.
type factsRequest struct {
	Relations []string      `json:"relations"`
	Types     []typeRequest `json:"types"`
}

// typeRequest is a type an added column names: its written schema (AddedColumn.TypeSchema), its
// name, and the schemas the written schema reaches (searchPath).
type typeRequest struct {
	Schema  string   `json:"schema"`
	Name    string   `json:"name"`
	Schemas []string `json:"schemas"`
}

// guardFacts is what guardFactsQuery read.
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

// typeKey is a type as an added column names it: its written schema (AddedColumn.TypeSchema) and
// its name (typeName).
type typeKey struct{ schema, name string }

// catalogType is what the schemas a type's written schema reaches hold of the type an added column
// names: whether a type bears its name, the domains of its chains and the functions their defaults
// call.
type catalogType struct {
	Schema       string   `json:"schema"`
	Name         string   `json:"name"`
	Found        bool     `json:"found"`
	Domains      []string `json:"domains"`
	DefaultCalls []string `json:"default_calls"`
}

// typeName is the name pg_type knows a type by as a statement writes it (AddedColumn.Type,
// AlterColumnType.Type): without its modifier or the [] of an array, and whether it was an array.
func typeName(written string) (name string, array bool) {
	name, array = strings.CutSuffix(written, "[]")
	if i := strings.IndexByte(name, '('); i >= 0 {
		name = name[:i]
	}
	return name, array
}

// readGuardFacts reads, in one statement under run (guardRead), the catalog's facts the guard's
// read before the run places statements with.
func readGuardFacts(ctx context.Context, q pgmigrate.Querier, run pgmigrate.Locking, name string, statements []pgmigrate.Statement) (guardFacts, error) {
	request := factsRequest{Relations: []string{}, Types: []typeRequest{}}
	seen := map[string]bool{}
	seenTypes := map[typeKey]bool{}
	for _, statement := range statements {
		for _, touch := range pgmigrate.Touches(statement) {
			if n := touch.Relation; (touch.Kind == pgmigrate.TouchRelation || touch.Kind == pgmigrate.TouchPart) && inPublic(n) && !seen[n.Name] {
				seen[n.Name] = true
				request.Relations = append(request.Relations, n.Name)
			}
		}
		if s, ok := statement.(pgmigrate.AddColumn); ok && !s.Column.Catalog {
			typ, _ := typeName(s.Column.Type)
			if key := (typeKey{s.Column.TypeSchema, typ}); !seenTypes[key] {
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
