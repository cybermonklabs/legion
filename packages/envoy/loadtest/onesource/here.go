package onesource

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// Here is a rig whose servers are processes of this machine, on databases that stand already.
type Here struct {
	*Station
	Clones   [2]Standing
	Expected Expected
	Load     Load
	Pacing   Pacing
	Writing  time.Duration
	Settled  time.Duration
	Range    int64
	Indexed  time.Duration

	CloseRepair bool

	serving *Serving
	build   Build
	ended   map[Build][]string
	dropped []string
}

// Standing is a clone that stands already.
type Standing struct {
	Config *pgx.ConnConfig
	Cloned
}

// Rights has nothing to ask here: the processes and the databases are the program's own.
func (h *Here) Rights(context.Context) error { return nil }

func (h *Here) on(ctx context.Context, do func(*pgx.Conn) error) error {
	return onDatabase(ctx, h.Database, do)
}

// Clone takes the database of the half, which nobody has to make first.
func (h *Here) Clone(_ context.Context, half int, _ string) (Cloned, error) {
	clone := h.Clones[half-1]
	h.Database, h.build, h.dropped, h.ended = clone.Config, "", nil, nil
	if load, is := h.Load.(*Commands); is {
		load.Clone, load.Copy = clone.Name, clone.Copy
	}
	return clone.Cloned, nil
}

// Copied is the copy of production that the clone of this half was made from.
func (h *Here) Copied(_ context.Context, half int) (string, error) { return h.Clones[half-1].Copy, nil }

// Stands says why the database of the half cannot be reached.
func (h *Here) Stands(ctx context.Context, half int) error {
	return onDatabase(ctx, h.Clones[half-1].Config, func(*pgx.Conn) error { return nil })
}

// Fair refuses a clone on which a measurement would mean nothing.
func (h *Here) Fair(ctx context.Context) error {
	return h.on(ctx, func(db *pgx.Conn) error { return h.Expected.Fair(ctx, h.Log, db) })
}

// Repair runs a file that repairs rows of the clone.
func (h *Here) Repair(ctx context.Context, file string) (changed map[string]int64, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { changed, err = repair(ctx, h.Log, db, file); return err })
	return changed, err
}

// Shut takes from everybody what a restore leaves open.
func (h *Here) Shut(ctx context.Context) error {
	return h.on(ctx, func(db *pgx.Conn) error {
		if err := h.Expected.AtItsEnd(ctx, h.Log, db); err != nil {
			return err
		}
		return h.Restored.Shut(ctx, h.Log, db)
	})
}

// Now is the transaction that the database is at.
func (h *Here) Now(ctx context.Context) (at string, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { at, err = Now(ctx, db); return err })
	return at, err
}

// Due counts what is old enough for the jobs of the servers.
func (h *Here) Due(ctx context.Context, since string) (all []Due, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { all, err = DueWork(ctx, h.Log, db, since); return err })
	return all, err
}

// Behind gives the tables whose rows wait for a build's own work.
func (h *Here) Behind(ctx context.Context) (all []Waiting, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { all, err = Behind(ctx, db); return err })
	return all, err
}

// Going counts the short answers that the clone holds.
func (h *Here) Going(ctx context.Context) (rows int64, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { rows, err = StillGoing(ctx, db); return err })
	return rows, err
}

// Anew leaves the database as it is: the clone is not a server of its own.
func (h *Here) Anew(context.Context) error { return nil }

// Tables counts what has changed in each table of the clone, and says whether a half has run on it before.
func (h *Here) Tables(ctx context.Context) (tables map[string]TableRows, ran bool, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { tables, ran, err = ChangedSoFar(ctx, db); return err })
	return tables, ran, err
}

// Faults compares a part of the comments, and every row of the smaller tables, with the graph.
func (h *Here) Faults(ctx context.Context, percent int) (int64, error) {
	return Faults(ctx, h.Log, h.Database, percent)
}

// Serve runs the build's migrations and starts it.
func (h *Here) Serve(ctx context.Context, build Build) error {
	if err := h.Migrate(ctx, build); err != nil {
		return err
	}
	return h.start(ctx, build)
}

func (h *Here) start(ctx context.Context, build Build) (err error) {
	if h.serving != nil {
		if h.build == build {
			return nil
		}
		if err := h.Down(ctx); err != nil {
			return err
		}
	}
	role := "all"
	if len(h.dropped) > 0 {
		role = "api"
	}
	h.serving, err = h.Station.Serve(ctx, build, role, h.dsn())
	if h.build = build; err != nil || len(h.dropped) > 0 {
		return err
	}
	if err := h.on(ctx, func(db *pgx.Conn) error { return h.index(ctx, h.Log, db) }); err != nil {
		return err
	}
	h.Log.built(h.serving.said(indexBuilt))
	return nil
}

func (h *Here) index(ctx context.Context, log *Log, db *pgx.Conn) error {
	looked := time.Now().Add(workerLooks)
	owing := func(context.Context) ([]string, error) {
		return SearchesOwed([][][]byte{h.serving.said(searchIndexes)}, looked, time.Now()), nil
	}
	keys, err := settling{
		Range: h.Range, Owing: owing, Wait: IndexWait{Still: indexedStill, Most: indexedMost, Repair: h.Indexed, Every: searchedEvery, Close: h.CloseRepair},
	}.end(ctx, log, db)
	h.ended = endedBy(h.ended, h.build, keys)
	return err
}

// Alone stops the servers first: a worker would add its own pages to those of a write.
func (h *Here) Alone(ctx context.Context, build Build, pass Pass) ([]Item, error) {
	if err := h.Down(ctx); err != nil {
		return nil, err
	}
	if err := h.on(ctx, func(db *pgx.Conn) error { return Whole(ctx, db, h.dropped...) }); err != nil {
		return nil, err
	}
	return h.Station.Alone(ctx, build, pass)
}

// Hour runs the load on the build's server.
func (h *Here) Hour(ctx context.Context, build Build, name string) (Hour, error) {
	if _, err := h.learn(ctx, build); err != nil {
		return Hour{}, Fail("what the build sends", err)
	}
	if err := h.start(ctx, build); err != nil {
		return Hour{}, err
	}
	journal, err := h.journal(name)
	if err != nil {
		return Hour{}, err
	}
	pacing := h.Pacing
	pacing.Hour = longFor(name, pacing.Hour)
	hour, err := withSpeed(ctx, h.Log, h.Database, func() (Hour, error) {
		return h.Station.Hour(ctx, build, name, h.serving.Base, h.Load, pacing, journal)
	})
	return hour, errors.Join(err, journal.Close())
}

func (h *Here) client(ctx context.Context, build Build) (*Client, error) {
	if err := h.start(ctx, build); err != nil {
		return nil, err
	}
	return NewClient(h.serving.Base, h.Agent, h.people()), nil
}

// Followed stops before a later build that refuses the follows of this clone.
func (h *Here) Followed(ctx context.Context) error {
	return Followed(ctx, h.Log, h.Database, h.Expected.Follows)
}

// Held asks the build that serves for the rows of each item.
func (h *Here) Held(ctx context.Context) (Before, error) {
	client, err := h.client(ctx, h.build)
	if err != nil {
		return Before{}, err
	}
	return h.Station.Held(ctx, client)
}

// Roll migrates the clone while the older build serves and somebody writes, and then starts the later one.
func (h *Here) Roll(ctx context.Context, from, to Build) (Waits, error) {
	client, err := h.client(ctx, from)
	if err != nil {
		return Waits{}, err
	}
	waits, err := h.WriteBeside(ctx, client, h.Writing, nil, func() error { return h.Migrate(ctx, to) })
	if err != nil {
		return waits, err
	}
	return waits, h.start(ctx, to)
}

// Unfilled names the steps of the key fill that the program counted as ended after a start of each build.
func (h *Here) Unfilled() map[Build][]string { return h.ended }

// Changed asks the build that serves now.
func (h *Here) Changed(ctx context.Context, before Before) ([]ItemOf, error) {
	client, err := h.client(ctx, h.build)
	if err != nil {
		return nil, err
	}
	return h.Station.Changed(ctx, client, before)
}

// Settle waits until the worker has copied the old messages, where this build copies any.
func (h *Here) Settle(ctx context.Context) error {
	return h.on(ctx, func(db *pgx.Conn) error { return Settle(ctx, h.Log, db, h.Settled, settledEvery) })
}

// Analyze reads the statistics anew.
func (h *Here) Analyze(ctx context.Context, vacuum bool) error {
	return h.on(ctx, func(db *pgx.Conn) error { return Freshen(ctx, db, vacuum) })
}

// Keep keeps the statistics in the clone, as they are at its start or one set for each round of part 3.
func (h *Here) Keep(ctx context.Context, sets bool) error {
	return h.on(ctx, func(db *pgx.Conn) error {
		if sets {
			return KeepSets(ctx, db)
		}
		return KeepStart(ctx, db)
	})
}

// Drift says what the clone has otherwise than the kept statistics.
func (h *Here) Drift(ctx context.Context) (drift Drift, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { drift, err = DriftFrom(ctx, db); return err })
	return drift, err
}

// Free ends each statement that an earlier try left behind. Nobody else works on the clone once its
// servers are down, and PostgreSQL goes on for a client that is gone.
func (h *Here) Free(ctx context.Context) (ended int64, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { ended, err = freed(ctx, db, leftAfter); return err })
	return ended, err
}

// Indexes lists the indexes of the tables that this issue changes.
func (h *Here) Indexes(ctx context.Context) (all []string, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { all, err = indexesOf(ctx, db); return err })
	return all, err
}

// Drop learns what the build sends while the indexes are there, and drops them once no worker runs.
func (h *Here) Drop(ctx context.Context, indexes []string) error {
	if _, err := h.learn(ctx, h.build); err != nil {
		return Fail("what the build sends", err)
	}
	if err := h.Down(ctx); err != nil {
		return err
	}
	h.dropped = indexes
	return h.on(ctx, func(db *pgx.Conn) error { return drop(ctx, db, indexes) })
}

// Down stops the servers.
func (h *Here) Down(context.Context) error {
	serving := h.serving
	h.serving = nil
	if serving == nil {
		return nil
	}
	return serving.Stop()
}

// Settle waits until the old messages are copied and every comment has its node. The build's own
// migrate copies them, and its worker makes the nodes.
func Settle(ctx context.Context, log *Log, db *pgx.Conn, within, every time.Duration) error {
	const (
		step    = "the copying of the old messages"
		copying = "moved_posts_copy"
		lacking = `select count(*) from public.comments c where c.node_kind is null and c.node_address is null
			or not exists (select from public.graph_nodes n where n.kind = 'comment' and n.id = c.id::text)`
	)
	found, err := column(ctx, db, `select 'yes' where to_regclass('public.`+copying+`') is not null`)
	if err != nil {
		return Fail(step, err)
	}
	if len(found) == 0 {
		log.Say("this build copies no old messages")
		return nil
	}
	for end := time.Now().Add(within); ; {
		var done bool
		var nodeless int64
		if err := db.QueryRow(ctx, `select coalesce(bool_and(done), false), (`+lacking+`) from public.`+copying).Scan(&done, &nodeless); err != nil {
			return Fail(step, err)
		}
		if log.Say(step, Yes("done", done), Count("comments_without_a_node", nodeless)); done && nodeless == 0 {
			return nil
		}
		if !time.Now().Before(end) {
			return Refuse("the old messages were not all copied in time, or not each comment has its node")
		}
		if err := pause(ctx, every); err != nil {
			return err
		}
	}
}

// InFile keeps the record of a run in files of this machine, one for each half.
type InFile string

func (f InFile) of(half int) string { return fmt.Sprintf("%s-%d", string(f), half) }

// Read gives the record, with nothing for a half that has no file yet.
func (f InFile) Read(context.Context) (record Record, err error) {
	for i := range record {
		raw, err := os.ReadFile(f.of(i + 1))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Record{}, Fail("the file of the record", err)
		}
		if record[i], err = decode(raw); err != nil {
			return Record{}, err
		}
	}
	return record, nil
}

// Write replaces the files.
func (f InFile) Write(_ context.Context, record Record) error {
	for i, half := range record {
		if half == nil {
			continue
		}
		raw, err := encode(half)
		if err != nil {
			return err
		}
		if err := errors.Join(os.WriteFile(f.of(i+1)+".next", raw, 0o600), os.Rename(f.of(i+1)+".next", f.of(i+1))); err != nil {
			return Fail("the file of the record", err)
		}
	}
	return nil
}

// Aside renames the file of a half.
func (f InFile) Aside(_ context.Context, half int, copied string) error {
	if err := os.Rename(f.of(half), f.of(half)+"-"+aside(copied)); err != nil {
		return Fail("the file of the record", err)
	}
	return nil
}

// Beat touches the files, whose time says that the program lives.
func (f InFile) Beat(_ context.Context, at time.Time) error {
	for half := range 2 {
		if err := os.Chtimes(f.of(half+1), at, at); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Fail("the file of the record", err)
		}
	}
	return nil
}
