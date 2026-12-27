package testnats_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

// heldStore is Dispatch's database for the items, on a real Postgres. A backup is a copy of the whole
// database, and a restore puts that copy in its place.
type heldStore struct {
	admin *pgx.Conn
	name  string
}

func startHeldStore(t *testing.T) *heldStore {
	t.Helper()
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("LEGION_TEST_PG_DSN names no server")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var random [6]byte
	_, _ = rand.Read(random[:])
	s := &heldStore{admin: admin, name: "held_" + hex.EncodeToString(random[:])}
	t.Cleanup(func() {
		for _, name := range []string{s.name, s.name + "_backup"} {
			_, _ = admin.Exec(ctx, `drop database if exists `+name+` with (force)`)
		}
		_ = admin.Close(ctx)
	})
	s.run(t, `create database `+s.name)
	s.with(t, func(db *pgx.Conn) {
		exec(t, db, `create table item (key text primary key, state text not null, try int not null, stored_id text)`)
		exec(t, db, `create table restore (id uuid primary key default gen_random_uuid(), at timestamptz not null default clock_timestamp(), worked_off boolean not null default false)`)
	})
	return s
}

func exec(t *testing.T, db *pgx.Conn, sql string, args ...any) int64 {
	t.Helper()
	tag, err := db.Exec(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return tag.RowsAffected()
}

func (s *heldStore) run(t *testing.T, sql string) {
	t.Helper()
	exec(t, s.admin, sql)
}

// with runs one process of Dispatch on the database. Its connection ends with it.
func (s *heldStore) with(t *testing.T, process func(db *pgx.Conn)) {
	t.Helper()
	config := s.admin.Config().Copy()
	config.Database = s.name
	db, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	process(db)
}

func (s *heldStore) backUp(t *testing.T) {
	t.Helper()
	s.run(t, `drop database if exists `+s.name+`_backup with (force)`)
	s.run(t, `create database `+s.name+`_backup template `+s.name)
}

// restore writes the record's row before any process of Dispatch can reach the restored database.
func (s *heldStore) restore(t *testing.T) {
	t.Helper()
	s.run(t, `drop database `+s.name)
	s.run(t, `create database `+s.name+` template `+s.name+`_backup`)
	s.with(t, func(db *pgx.Conn) { exec(t, db, `insert into restore default values`) })
}

// open starts a try, unless the record of a restore still waits.
func open(t *testing.T, db *pgx.Conn, key string) (id string, opened bool) {
	t.Helper()
	err := db.QueryRow(context.Background(), `
		update item set state = 'open', try = try + 1, stored_id = gen_random_uuid()::text
		where key = $1 and state = 'held' and not exists (select 1 from restore where not worked_off)
		returning stored_id`, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return id, true
}

func itemUnder(key, id string) *natsgo.Msg {
	msg := sealed(key, 0)
	msg.Header.Set(jetstream.MsgIDHeader, id)
	return msg
}

func noticeOf(key string) string { return "held.copy.notice." + key }

// workOff settles each item that the restored rows do not show as stored. guard is what goes to the
// stream before the search.
func workOff(t *testing.T, ctx context.Context, db *pgx.Conn, r heldRig, guard func(key string) error) {
	t.Helper()
	rows, err := db.Query(ctx, `select key from item where state in ('held', 'open')`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if err := guard(key); err != nil {
			t.Fatal(err)
		}
		stored, err := r.find(ctx, key, false)
		if err != nil {
			t.Fatal(err)
		}
		if stored {
			exec(t, db, `update item set state = 'stored' where key = $1`, key)
			continue
		}
		exec(t, db, `update item set state = 'unknown' where key = $1`, key)
		if _, err := r.untilAnswered(ctx, &natsgo.Msg{Subject: noticeOf(key), Data: []byte("notice"), Header: natsgo.Header{jetstream.MsgIDHeader: {key + ":notice"}}}); err != nil {
			t.Fatal(err)
		}
	}
	exec(t, db, `update restore set worked_off = true`)
}

// strand publishes through member from, whose bytes to member leader wait, and ends the publisher.
func (r heldRig) strand(t *testing.T, from, leader int, msg *natsgo.Msg) (release func()) {
	t.Helper()
	conn := testnats.Connect(t, r.cluster.URLs()[from])
	release = r.cluster.HoldRoute(t, from, leader)
	msg.Reply = natsgo.NewInbox()
	if err := errors.Join(conn.PublishMsg(msg), conn.FlushTimeout(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	return release
}

// leadBy moves the stream's leader to member. It does not wait for every copy to be current, since
// one of them cannot answer its leader while the route between them is held.
func (r heldRig) leadBy(t *testing.T, ctx context.Context, member int) {
	t.Helper()
	want := r.cluster.Name(member)
	request := []byte(fmt.Sprintf(`{"placement":{"preferred":%q}}`, want))
	began, told := time.Now(), time.Now()
	for {
		one, cancel := context.WithTimeout(ctx, 2*time.Second)
		info, err := r.stream.Info(one)
		cancel()
		if err == nil && info.Cluster != nil && info.Cluster.Leader == want {
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("%s did not lead the restored stream: %+v, %v", want, info, err)
		}
		if time.Since(told) > 10*time.Second {
			told = time.Now()
			if info != nil && info.Cluster != nil {
				state := fmt.Sprintf("leader %q", info.Cluster.Leader)
				for _, peer := range info.Cluster.Replicas {
					state += fmt.Sprintf(", %s current=%t offline=%t lag=%d", peer.Name, peer.Current, peer.Offline, peer.Lag)
				}
				t.Logf("%s: want %s to lead: %s, %v", time.Since(began).Round(time.Second), want, state, err)
			} else {
				t.Logf("%s: want %s to lead: no answer, %v; meta leader %d", time.Since(began).Round(time.Second), want, err, r.cluster.MetaLeader())
			}
		}
		if err == nil && info.Cluster != nil && info.Cluster.Leader != "" {
			_, _ = r.conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+heldStream, request, 2*time.Second)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A process publishes an item and is gone, and its publish waits between two servers. The database
// goes back to before that try, where the item was never tried. The next process works the restore's
// record off through a third server, and then the publish is let go.
func TestAPublishThatCrossesARestoreOfTheDatabase(t *testing.T) {
	const rounds = 12
	for _, seals := range []bool{true, false} {
		t.Run(fmt.Sprintf("seal=%t", seals), func(t *testing.T) {
			store := startHeldStore(t)
			r := startHeldRig(t, time.Hour)
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			defer cancel()
			for round := range rounds {
				key := fmt.Sprintf("db%d", round)
				store.with(t, func(db *pgx.Conn) { exec(t, db, `insert into item values ($1, 'held', 0, null)`, key) })
				store.backUp(t)
				info, err := r.stream.Info(ctx)
				if err != nil {
					t.Fatal(err)
				}
				leader := r.cluster.Member(info.Cluster.Leader)
				var release func()
				store.with(t, func(db *pgx.Conn) {
					id, opened := open(t, db, key)
					if !opened {
						t.Fatalf("%s was not opened before the restore", key)
					}
					release = r.strand(t, (leader+1)%3, leader, itemUnder(key, id))
				})
				store.restore(t)
				next := r.through(t, (leader+2)%3)
				store.with(t, func(db *pgx.Conn) {
					var state string
					var try int
					if err := db.QueryRow(ctx, `select state, try from item where key = $1`, key).Scan(&state, &try); err != nil || state != "held" || try != 0 {
						t.Fatalf("the restored row reads %s at try %d, %v; want an item that was never tried", state, try, err)
					}
					if _, opened := open(t, db, key); opened {
						t.Fatal("a try was opened before the restore's record was worked off")
					}
					workOff(t, ctx, db, next, func(key string) error {
						if seals {
							return next.seal(ctx, key)
						}
						return next.seal(ctx, "barrier-"+key)
					})
					if _, opened := open(t, db, key); opened {
						t.Fatal("an unknown item was opened again")
					}
				})
				release()
				time.Sleep(200 * time.Millisecond)
			}
			time.Sleep(3 * time.Second)
			copies := r.copies(t)
			items, notices := 0, 0
			for round := range rounds {
				key := fmt.Sprintf("db%d", round)
				items += copies[copyOf(key)]
				notices += copies[noticeOf(key)]
			}
			t.Logf("%d notices, and %d items stored after their notice", notices, items)
			if notices != rounds {
				t.Fatalf("%d notices, want %d", notices, rounds)
			}
			if seals && items != 0 {
				t.Fatalf("%d of %d publishes crossed the restore and were stored", items, rounds)
			}
			if !seals && items == 0 {
				t.Fatal("no publish landed without the seal, so this shows nothing")
			}
		})
	}
}

// The first try of an item waits between two servers. A marker settles it, and the second try is
// stored and shown. Then the stream goes back to before both, so it forgot the marker and the second
// copy. The item's row is whole and says that it was tried within a day, so the item is sealed.
func TestAPublishThatCrossesARestoreOfTheStream(t *testing.T) {
	const rounds = 6
	for _, first := range []string{"seal", "publish", "every server stopped"} {
		t.Run(first+" first", func(t *testing.T) {
			r := startHeldRig(t, time.Hour)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			landed := 0
			for round := range rounds {
				key := fmt.Sprintf("stream%d", round)
				leader := r.cluster.MetaLeader()
				from, other := (leader+1)%3, (leader+2)%3
				r.cluster.MoveStreamLeader(t, heldStream, leader)
				next := r.through(t, other)
				snap, err := testnats.SnapshotStream(ctx, next.conn, heldStream)
				if err != nil {
					t.Fatal(err)
				}
				release := r.strand(t, from, leader, sealed(key, 1))
				marker := &natsgo.Msg{Subject: "held.fence.marker-" + key, Data: []byte("marker"), Header: natsgo.Header{jetstream.MsgIDHeader: {key + ":try-1"}}}
				if ack, err := next.untilAnswered(ctx, marker); err != nil || ack.Duplicate {
					t.Fatalf("the marker of the first try was answered %+v, %v; want it stored", ack, err)
				}
				if ack, err := next.untilAnswered(ctx, sealed(key, 2)); err != nil || ack.Duplicate {
					t.Fatalf("the second try was answered %+v, %v; want it stored", ack, err)
				}
				if first == "every server stopped" {
					next.conn.Close()
					for _, server := range r.cluster.Servers {
						server.Stop(t)
					}
					// The bytes that the route held have no server to go to.
					release()
					// None is ready alone, so they start side by side.
					var starts sync.WaitGroup
					for _, server := range r.cluster.Servers {
						starts.Add(1)
						go func() { defer starts.Done(); server.Start(t) }()
					}
					starts.Wait()
					t.Logf("round %d: every server stopped and started", round)
					r.cluster.AwaitReady(t)
					leader = r.cluster.MetaLeader()
					from, other = (leader+1)%3, (leader+2)%3
					next = r.through(t, other)
					next.leadBy(t, ctx, leader)
					t.Logf("round %d: %s leads the stream again", round, r.cluster.Name(leader))
				}
				next.loseAndRestore(t, ctx, snap)
				t.Logf("round %d: the stream is restored", round)
				next = r.through(t, other)
				next.leadBy(t, ctx, leader)
				if stored, err := next.find(ctx, key, false); err != nil || stored {
					t.Fatalf("the restored stream holds the item: %t, %v", stored, err)
				}
				if first == "seal" {
					if err := next.seal(ctx, key); err != nil {
						t.Fatal(err)
					}
				}
				release()
				time.Sleep(time.Second)
				stored, err := next.find(ctx, key, false)
				if err != nil {
					t.Fatal(err)
				}
				if stored {
					landed++
				}
				t.Logf("round %d: the late first try was stored: %t", round, stored)
				r = heldRig{cluster: r.cluster, conn: r.conn, js: r.js, stream: next.stream}
			}
			t.Logf("%d of %d late first tries were stored in the restored stream, beside the second try that the agent had", landed, rounds)
			if first == "every server stopped" && landed != 0 {
				t.Fatalf("%d publishes outlived the stop of every server", landed)
			}
			if first == "seal" && landed != 0 {
				t.Fatalf("%d publishes landed after their item was sealed", landed)
			}
			if first == "publish" && landed == 0 {
				t.Fatal("no publish crossed the restore, so this shows nothing")
			}
		})
	}
}
