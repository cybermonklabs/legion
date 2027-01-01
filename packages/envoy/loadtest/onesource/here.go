package onesource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Here is a rig whose servers are processes of this machine, on databases that stand already.
type Here struct {
	*Station
	Clones   [2]*pgx.ConnConfig
	IDs      [2]string
	Copies   [2]string
	Expected Expected
	Load     Load
	Pacing   Pacing
	Writing  time.Duration
	Settled  time.Duration
	Indexed  time.Duration
	Early    string

	name    string
	serving *Serving
	build   Build
	dropped []string
}

// Rights has nothing to ask here: the processes and the databases are the program's own.
func (h *Here) Rights(context.Context) error { return nil }

func (h *Here) on(ctx context.Context, do func(*pgx.Conn) error) error {
	return onDatabase(ctx, h.Database, do)
}

// Clone takes the database of the half and checks it.
func (h *Here) Clone(ctx context.Context, half int) (string, error) {
	h.Station.Database, h.chosen, h.known = h.Clones[half-1], nil, nil
	h.name = fmt.Sprintf("clone-%d", half)
	if load, is := h.Load.(*Commands); is {
		load.Clone = h.IDs[half-1]
	}
	return h.Copies[half-1], h.on(ctx, func(db *pgx.Conn) error { return h.Expected.Ready(ctx, h.Log, db) })
}

// Name is how the files with the minutes of the processors name the clone of the half.
func (h *Here) Name() string { return h.name }

// Answers says whether the database of the half can be reached.
func (h *Here) Answers(ctx context.Context, half int) bool {
	return onDatabase(ctx, h.Clones[half-1], func(*pgx.Conn) error { return nil }) == nil
}

// Serve starts the original build.
func (h *Here) Serve(ctx context.Context) error {
	if h.serving == nil {
		if err := h.Migrate(ctx, Original); err != nil {
			return err
		}
	}
	return h.start(ctx, Original)
}

func (h *Here) start(ctx context.Context, build Build) (err error) {
	if h.serving != nil {
		if h.build == build {
			return nil
		}
		if err := h.stop(); err != nil {
			return err
		}
	}
	h.serving, err = h.Station.Serve(ctx, build, "all", h.dsn())
	h.build = build
	if err != nil {
		return err
	}
	return h.on(ctx, func(db *pgx.Conn) error {
		if err := Searched(ctx, h.Log, db, searchedStill, searchedEvery); err != nil {
			return err
		}
		return Indexed(ctx, h.Log, db, IndexWait{Still: indexedStill, Repair: h.Indexed, Every: searchedEvery})
	})
}

func (h *Here) stop() error {
	serving := h.serving
	h.serving = nil
	if serving == nil {
		return nil
	}
	return serving.Stop()
}

// Faults compares the rows with the graph.
func (h *Here) Faults(ctx context.Context) (int64, error) { return Faults(ctx, h.Log, h.Database) }

// Alone stops the servers first: a worker would add its own pages to those of a write.
func (h *Here) Alone(ctx context.Context, build Build) ([]Item, error) {
	if err := h.stop(); err != nil {
		return nil, err
	}
	if err := h.on(ctx, func(db *pgx.Conn) error { return Whole(ctx, db, h.dropped...) }); err != nil {
		return nil, err
	}
	return h.Station.Alone(ctx, build)
}

// Hour runs the load on the build's server.
func (h *Here) Hour(ctx context.Context, build Build, name string) (Hour, error) {
	if _, err := h.learn(ctx, build); err != nil {
		return Hour{}, Fail("what the build sends", err)
	}
	if err := h.start(ctx, build); err != nil {
		return Hour{}, err
	}
	journal, err := os.OpenFile(filepath.Join(h.Dir, name+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return Hour{}, Fail("the file for the records of an hour", err)
	}
	pacing := h.Pacing
	pacing.Hour = longFor(name, pacing.Hour)
	hour, err := h.Station.Hour(ctx, build, name, h.serving.Base, h.Load, pacing, io.Writer(journal))
	return hour, errors.Join(err, journal.Close())
}

// Roll migrates the clone while the older build serves and somebody writes, and then starts the later one.
func (h *Here) Roll(ctx context.Context, to Build) (Waits, error) {
	from := h.build
	if h.serving == nil {
		if from == "" {
			from = Original
		}
		if err := h.start(ctx, from); err != nil {
			return Waits{}, err
		}
	}
	client := NewClient(h.serving.Base, h.Agent, h.people())
	waits, err := h.writeBeside(ctx, client, h.Writing, func() error { return h.Migrate(ctx, to) })
	if err != nil {
		return waits, err
	}
	return waits, h.start(ctx, to)
}

func (s *Station) writeBeside(ctx context.Context, client *Client, every time.Duration, migrate func() error) (Waits, error) {
	db, err := pgx.ConnectConfig(ctx, s.Database)
	if err != nil {
		return Waits{}, Fail("connecting to the database", err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	chosen := s.chosen
	if chosen == nil {
		chosen = &Chosen{Reader: ownSession + "@measures.invalid"}
		if chosen.Stock, err = Stocked(ctx, db, nil); err != nil {
			return Waits{}, err
		}
	}
	shop, err := OpenShop(ctx, db, client, chosen.Reader, chosen.Stock)
	if err != nil {
		return Waits{}, err
	}
	over := make(chan struct{})
	waits := Waits{}
	var writing sync.WaitGroup
	writing.Go(func() {
		writes, answers := Writes(), 0
		for turn := 0; ; turn++ {
			select {
			case <-over:
				return
			case <-time.After(every):
			}
			write := writes[turn%len(writes)]
			if write.Name == writeShortAnswer {
				if answers++; answers > shortAnswersBeside {
					continue
				}
			}
			calls, err := write.Make(ctx, shop, 1)
			var answer Answer
			began := time.Now()
			if err == nil {
				answer, err = client.Do(ctx, calls[0])
			}
			waits.Writes++
			if err != nil {
				waits.Failed++
				s.Log.Say("a write beside the migration failed", Name("write", write.Name), Failure("why", err))
			} else {
				shop.Made(calls[0], answer)
			}
			if took := milliseconds(time.Since(began)); took > waits.Longest {
				waits.Longest, waits.Kind = took, string(write.Name)
			}
		}
	})
	err = migrate()
	close(over)
	writing.Wait()
	if left, clean := shop.Clean(ctx); clean != nil {
		s.Log.Say("some of what the writes made is left", Failure("why", clean), Count("left", left))
	}
	return waits, err
}

const shortAnswersBeside = 5

// Settle waits until the worker has copied the old messages, where this build copies any.
func (h *Here) Settle(ctx context.Context) error {
	return h.on(ctx, func(db *pgx.Conn) error { return Settle(ctx, h.Log, db, h.Settled) })
}

// Analyze reads the statistics anew.
func (h *Here) Analyze(ctx context.Context, vacuum bool) error {
	return h.on(ctx, func(db *pgx.Conn) error { return Freshen(ctx, db, vacuum) })
}

// Indexes lists the indexes of the tables that this issue changes.
func (h *Here) Indexes(ctx context.Context) (all []string, err error) {
	err = h.on(ctx, func(db *pgx.Conn) error { all, err = indexesOf(ctx, db); return err })
	return all, err
}

// Drop drops these indexes.
func (h *Here) Drop(ctx context.Context, indexes []string) error {
	h.dropped = indexes
	return h.on(ctx, func(db *pgx.Conn) error { return drop(ctx, db, indexes) })
}

// Down stops the servers.
func (h *Here) Down(context.Context) error { return h.stop() }

// Settle waits until the old messages are copied and no comment is without a node.
func Settle(ctx context.Context, log *Log, db *pgx.Conn, within time.Duration) error {
	const copying = "moved_posts_copy"
	found, err := column(ctx, db, `select to_regclass('public.`+copying+`')::text where to_regclass('public.`+copying+`') is not null`)
	if err != nil {
		return Fail("the copying of the old messages", err)
	}
	if len(found) == 0 {
		log.Say("this build copies no old messages")
		return nil
	}
	for end := time.Now().Add(within); time.Now().Before(end); {
		states, err := column(ctx, db, `select state from `+copying)
		if err != nil {
			return Fail("the copying of the old messages", err)
		}
		if len(states) > 0 && !slices.ContainsFunc(states, func(state string) bool { return state != "done" }) {
			return nil
		}
		if err := pause(ctx, 10*time.Second); err != nil {
			return err
		}
	}
	return Refuse("the old messages were not all copied in time")
}

// InFile keeps the record of a run in a file of this machine.
type InFile string

// Read gives the record, or an empty one where there is no file yet.
func (f InFile) Read(context.Context) (record Record, err error) {
	raw, err := os.ReadFile(string(f))
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, nil
	}
	if err != nil {
		return Record{}, Fail("the file of the record", err)
	}
	return record, decode(raw, &record)
}

// Write replaces the file.
func (f InFile) Write(_ context.Context, record Record) error {
	raw, err := encode(record)
	if err != nil {
		return err
	}
	if err := errors.Join(os.WriteFile(string(f)+".next", raw, 0o600), os.Rename(string(f)+".next", string(f))); err != nil {
		return Fail("the file of the record", err)
	}
	return nil
}
