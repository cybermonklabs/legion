package onesource

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// Stop is one fault on which a migration has to stop. It names the row, and changes nothing.
type Stop struct {
	Name   Word
	Row    func(a *Acts, seeded Seeded) string
	Change string
}

// Stops are the faults of the check, by name.
func Stops() []Stop {
	document := func(a *Acts, _ Seeded) string { return a.Long }
	comment := func(_ *Acts, seeded Seeded) string { return seeded.Comment }
	question := func(_ *Acts, seeded Seeded) string { return seeded.ByAgent }
	return []Stop{
		{"a document address of 513 bytes", document, `with long as (select ref_key as before, rpad(ref_key, 513, 'x') as after from public.artifacts where id::text = $1),
			told as (update public.graph_tuples set to_id = after from long where to_id = before), said as (update public.graph_tuples set from_id = after from long where from_id = before and to_id <> before),
			nodes as (update public.graph_nodes set id = after from long where id = before)
			update public.artifacts set ref_key = after from long where id::text = $1`},
		{"a comment without its node", comment, `delete from public.graph_nodes where kind = 'comment' and id = $1`},
		{"a comment whose author differs from its node", comment, `update public.graph_nodes set made_by = jsonb_set(made_by, '{id}', '"another@measures.invalid"') where kind = 'comment' and id = $1`},
		{"a comment whose time differs from its node", comment, `update public.graph_nodes set made_at = made_at + interval '1 microsecond' where kind = 'comment' and id = $1`},
		{"a comment without the fact of its document", comment, `delete from public.graph_tuples where from_kind = 'comment' and from_id = $1 and kind = 'owned_by'`},
		{"a question without its node", question, `delete from public.graph_nodes where kind = 'ask' and id = $1`},
		{"a question whose author differs from its node", question, `update public.graph_nodes set made_by = jsonb_set(made_by, '{id}', '"another"') where kind = 'ask' and id = $1`},
		{"a question whose time differs from its node", question, `update public.graph_nodes set made_at = made_at + interval '1 microsecond' where kind = 'ask' and id = $1`},
		{"a question without the fact of its document", question, `delete from public.graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'owned_by'`},
		{"a follower without its fact", question, `delete from public.graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'followed_by'`},
		{"a follow whose row is gone", question, `delete from public.ask_followers where ask_id::text = $1`},
		{"a follow at another time than its fact", question, `update public.ask_followers set since = since + interval '1 microsecond' where ask_id::text = $1`},
		{"a question whose state differs from its fact", question, `delete from public.graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'answer_state'`},
		{"an answer whose text differs from its fact", question, `update public.graph_tuples set to_id = to_id || ' ' where from_kind = 'ask' and from_id = $1 and kind = 'answer'`},
		{"an answer whose time differs from its fact", question, `update public.graph_tuples set to_id = '2026-01-01T00:00:00Z' where from_kind = 'ask' and from_id = $1 and kind = 'answered_at'`},
		{"an answer by another person than its fact", question, `update public.graph_tuples set to_id = 'another@measures.invalid' where from_kind = 'ask' and from_id = $1 and kind = 'answered_by'`},
	}
}

// Stopping shows that the head's migrations stop on each of these faults by an error that they raise
// themselves, and name its row in it, each in a
// database of its own on this server. Their rows are made up, so the migration's own words may name them.
type Stopping struct {
	*Station
	Admin       *pgx.ConnConfig
	Older, Head Build
	Domain      string
	Stops       []Stop
}

const (
	stopsFrom = "values_kept_from"
	stopsCase = "values_kept_case"
)

func (s *Stopping) make(ctx context.Context, name, from string) error {
	return onDatabase(ctx, s.Admin, func(db *pgx.Conn) error {
		for _, statement := range []string{"drop database if exists " + name, "create database " + name + from} {
			if _, err := db.Exec(ctx, statement); err != nil {
				return Fail("a database for a fault", err)
			}
		}
		return nil
	})
}

func (s *Stopping) use(name string) error {
	address, err := url.Parse(s.Admin.ConnString())
	if err != nil || address.Scheme == "" {
		return Refuse("the address of the server is no postgres://...")
	}
	address.Path = "/" + name
	if s.Database, err = pgx.ParseConfig(address.String()); err != nil {
		return Refuse("the address of the server is no postgres://...")
	}
	return nil
}

// Run makes the rows once, and each fault in a copy of them. A copy without a fault has to migrate.
func (s *Stopping) Run(ctx context.Context) error {
	if err := s.make(ctx, stopsFrom, ""); err != nil {
		return err
	}
	if err := s.use(stopsFrom); err != nil {
		return err
	}
	acts, seeded, err := s.seed(ctx)
	if err != nil {
		return err
	}
	wrong := 0
	for _, stop := range append([]Stop{{Name: "no fault"}}, s.Stops...) {
		if err := s.make(ctx, stopsCase, " template "+stopsFrom); err != nil {
			return err
		}
		if err := s.use(stopsCase); err != nil {
			return err
		}
		stopped, named, err := s.try(ctx, stop, acts, seeded)
		if err != nil {
			return Fail(stop.Name, err)
		}
		good := stopped && named
		if stop.Row == nil {
			good = !stopped
		}
		if !good {
			wrong++
		}
		s.Log.Say("a fault before the migration", Name("fault", stop.Name), Yes("stops", stopped), Yes("names_the_row", named), Yes("as_wanted", good))
	}
	s.Log.Say("the result", Count("faults", len(s.Stops)), Count("not_as_wanted", wrong))
	if wrong > 0 {
		return Refuse("a migration does not stop as it has to")
	}
	return nil
}

func (s *Stopping) seed(ctx context.Context) (acts *Acts, seeded Seeded, err error) {
	if err := s.Migrate(ctx, s.Older); err != nil {
		return nil, seeded, err
	}
	serving, err := s.Serve(ctx, s.Older, "all", s.dsn())
	if err != nil {
		return nil, seeded, err
	}
	err = onDatabase(ctx, s.Database, func(db *pgx.Conn) error {
		if acts, err = OpenActs(ctx, db, NewClient(serving.Base, s.Agent, s.people()), s.Domain); err != nil {
			return err
		}
		seeded, err = acts.Seed(ctx)
		return err
	})
	if stop := serving.Stop(); err == nil {
		err = stop
	}
	return acts, seeded, err
}

func (s *Stopping) try(ctx context.Context, stop Stop, acts *Acts, seeded Seeded) (stopped, named bool, err error) {
	id, address := "", ""
	if stop.Row != nil {
		id = stop.Row(acts, seeded)
		if err := onDatabase(ctx, s.Database, func(db *pgx.Conn) error {
			if _, err := db.Exec(ctx, `set session_replication_role = replica`); err != nil {
				return err
			}
			changed, err := db.Exec(ctx, stop.Change, id)
			if err != nil {
				return err
			}
			if changed.RowsAffected() == 0 {
				return Refuse("the fault changes no row")
			}
			return db.QueryRow(ctx, `select coalesce((select ref_key from public.artifacts where id::text = $1), '')`, id).Scan(&address)
		}); err != nil {
			return false, false, err
		}
	}
	name := Word("migrate-" + string(s.Head))
	from := s.logSize(name)
	if s.Migrate(ctx, s.Head) == nil {
		return false, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, string(name)+".log"))
	if err != nil {
		return true, false, Fail("the words of the migration", err)
	}
	return true, comparedAndNamed(string(raw[from:]), id, address), nil
}

const ownWords = "items_follow_graph: "

var ownCodes = []string{pgerrcode.RaiseException, pgerrcode.CheckViolation, pgerrcode.ObjectNotInPrerequisiteState}

func comparedAndNamed(said string, names ...string) bool {
	for line := range strings.Lines(said) {
		_, words, own := strings.Cut(line, ownWords)
		if own && slices.ContainsFunc(ownCodes, func(code string) bool { return strings.Contains(words, "(SQLSTATE "+code+")") }) &&
			slices.ContainsFunc(names, func(name string) bool { return name != "" && strings.Contains(words, name) }) {
			return true
		}
	}
	return false
}
