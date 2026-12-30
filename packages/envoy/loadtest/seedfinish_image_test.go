package main

import (
	"context"
	"flag"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type imageFinishDB struct {
	present bool
	answers []string
	readErr error
	reads   int
}

func (db *imageFinishDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if strings.HasPrefix(sql, "select to_regclass(") {
		return imageFinishRow{value: db.present}
	}
	db.reads++
	if db.readErr != nil {
		return imageFinishRow{err: db.readErr}
	}
	answer := db.answers[0]
	if len(db.answers) > 1 {
		db.answers = db.answers[1:]
	}
	return imageFinishRow{value: answer}
}

func (db *imageFinishDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	panic("unexpected Query")
}
func (db *imageFinishDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	panic("unexpected Exec")
}

type imageFinishRow struct {
	value any
	err   error
}

func (r imageFinishRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	switch d := dest[0].(type) {
	case *bool:
		*d = r.value.(bool)
	case *string:
		*d = r.value.(string)
	default:
		panic("unexpected destination")
	}
	return nil
}

func TestImageSeedFinishWaitsAndRefusesEachLiveDebt(t *testing.T) {
	for _, work := range imageSeedWorks {
		t.Run(work.name, func(t *testing.T) {
			for _, settles := range []bool{false, true} {
				clock := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
				fin := seedFinisher{timeout: 4 * time.Second, poll: 2 * time.Second,
					now:   func() time.Time { return clock },
					sleep: func(_ context.Context, d time.Duration) bool { clock = clock.Add(d); return true },
					lg:    log.New(io.Discard, "", 0)}
				db := &imageFinishDB{present: true, answers: []string{"pending:fixture_owed"}}
				if settles {
					db.answers = append(db.answers, "ready")
				}
				err := fin.waitImageWork(context.Background(), db, work)
				if settles {
					if err != nil || db.reads != 2 {
						t.Fatalf("settled control: %v, reads %d", err, db.reads)
					}
				} else if err == nil || !strings.Contains(err.Error(), work.name) || !strings.Contains(err.Error(), "fixture_owed") || !strings.Contains(err.Error(), "4 s") {
					t.Fatalf("owed control: %v", err)
				}
			}
		})
	}
}

func TestImageSeedFinishFlagAndOnlyServerWork(t *testing.T) {
	for _, args := range [][]string{{"-image-migrated"}, {"-image-migrated", "-only", "server_work"}, {"-image-migrated", "-only", "meaning_vectors"}} {
		var f seedFinishFlags
		fs := flag.NewFlagSet("seed-finish", flag.ContinueOnError)
		f.register(fs)
		err := fs.Parse(append([]string{"-pg", "postgres://dispatch@localhost/dispatch"}, args...))
		if err == nil {
			err = f.resolve(fs)
		}
		if err != nil || !f.imageMigrated {
			t.Fatalf("%v: %+v, %v", args, f, err)
		}
	}
	var f seedFinishFlags
	fs := flag.NewFlagSet("seed-finish", flag.ContinueOnError)
	f.register(fs)
	if err := fs.Parse([]string{"-pg", "postgres://dispatch@localhost/dispatch", "-only", "server_work"}); err != nil {
		t.Fatal(err)
	}
	if err := f.resolve(fs); err == nil {
		t.Fatal("server_work without image mode was accepted")
	}
}
