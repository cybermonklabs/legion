package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheCIRecordWatchIsReadAsTheServerRunsIt: on a Postgres that keeps pg_stat_statements, the server's
// own CI record watch takes the versions of a head's CI record, and loadgen ci-records finds the
// statement it ran for each and no head behind. A server that runs another statement fails here, where
// a run would only say that it found none.
func TestTheCIRecordWatchIsReadAsTheServerRunsIt(t *testing.T) {
	database := storetest.Open(t)
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	_, natsURL := testnats.Start(t)
	conn := testnats.Connect(t, natsURL)
	if err := bustest.Provision(conn, 1); err != nil {
		t.Fatal(err)
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	status, err := kv.Status()
	if err != nil {
		t.Fatal(err)
	}
	head := prHead{Repo: "acme/app", Number: 7, SHA: strings.Repeat("a", 40), State: "open"}
	for _, sql := range []string{
		`create extension if not exists ` + pgStatementsExtension,
		`insert into pull_request_heads (repo, number, head_sha, state) values ('acme/app', 7, repeat('a', 40), 'open')`,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	wait, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect:    func(name string) (*bus.Client, error) { return bus.Connect([]string{natsURL}, bus.WithName(name)) },
		Pool:       database.Pool,
		Leases:     leases,
		Attributor: delivery.NewAttributor(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); wait() })

	out, ended, done := filepath.Join(t.TempDir(), ciRecordsFile), make(chan os.Signal, 1), make(chan error, 1)
	go func() {
		done <- recordCIRecords(ciRecordsOptions{pg: database.Pool.Config().ConnString(), nats: natsURL, heads: []prHead{head}, out: out, ended: ended,
			windowStart: func() (time.Time, bool) { return time.Now(), true }})
	}()
	testwait.Eventually(t, "loadgen ci-records to write the window's start", func() bool {
		_, err := os.Stat(out)
		return err == nil
	})
	record, err := json.Marshal(cistore.State{Owner: "acme", Repo: "app", Number: "7", SHA: head.SHA})
	if err != nil {
		t.Fatal(err)
	}
	key := cistore.Key("acme", "app", "7", head.SHA)
	put := func() {
		t.Helper()
		if _, err := kv.Put(key, record); err != nil {
			t.Fatal(err)
		}
	}
	taken := func(expires time.Time) bool {
		t.Helper()
		var held bool
		if err := database.Pool.QueryRow(ctx, `select coalesce(ci_record_expires_at >= $1, false) from pull_request_heads where number = 7`, expires).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	testwait.Eventually(t, "the server's CI record watch to take a version", func() bool {
		put()
		return taken(time.Time{})
	})
	put()
	newest, err := kv.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the server's CI record watch to take the newest version", func() bool {
		return taken(newest.Created().Add(status.TTL()))
	})
	ended <- os.Interrupt
	if err := <-done; err != nil {
		t.Fatalf("loadgen ci-records: %v", err)
	}
	rec := readStepCIRecords(filepath.Dir(out))
	if rec == nil || rec.Start == nil || rec.End == nil || rec.Unread != "" {
		t.Fatalf("the record is %+v, want a reading at each edge", rec)
	}
	if rec.End.Unread != "" || rec.End.Heads != 1 || rec.End.Behind != 0 {
		t.Errorf("the end edge is %+v, want the one head on time", rec.End)
	}
	if w := rec.End.Watch; w == nil || w.Statements == 0 || w.Calls < 2 {
		t.Errorf("the watch's statement is %+v (%s), want its run for each version it took", w, rec.End.WatchUnread)
	}
	if share, why := rec.busy(); share <= 0 || why != "" {
		t.Errorf("the watch's busy share is %g (%q), want its statement's time over the window", share, why)
	}
}
