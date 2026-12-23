package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testpool"
)

// loopTestPG is the Postgres a test that needs one writes to: $LEGION_TEST_PG_DSN, the pod's own
// test server, with connect_timeout set to the test binary's deadline (testdb.WithConnectDeadline),
// so every connect to it and to the databases made from it waits that long, not pgx's default
// (two minutes in a pool, no bound through pgx.Connect). A test skips without it, since this
// package's checks run where there is none.
func loopTestPG(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("LEGION_TEST_PG_DSN must be set to run the issue reads' Postgres tests")
	}
	return testdb.WithConnectDeadline(t, dsn)
}

// loopTestDB opens a database of this test's own on that server and drops it afterwards, so a
// test's dispatch-shaped rows are nobody else's.
func loopTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := loopTestDBAt(t)
	return pool
}

// loopTestDBAt is that database with its URL, for a test that opens a second pool on it: a
// session setting the database carries (search_path) reaches the sessions opened after it alone.
func loopTestDBAt(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	admin, err := testpool.NewPool(ctx, loopTestPG(t))
	if err != nil {
		t.Fatalf("open the test server: %v", err)
	}
	defer admin.Close()
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "loopseed_test_" + hex.EncodeToString(suffix[:])
	if _, err := admin.Exec(ctx, "create database "+name+" strategy file_copy"); err != nil {
		t.Fatalf("create the test database: %v", err)
	}
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		_, _ = admin.Exec(ctx, "drop database "+name+" with (force)")
		t.Fatalf("turn JIT off on the test database: %v", err)
	}
	u, err := url.Parse(loopTestPG(t))
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the loop test's DSN does not parse")
	}
	u.Path = "/" + name
	dsn := u.String()
	pool, err := testpool.NewPool(ctx, dsn)
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropper, err := testpool.NewPool(context.Background(), loopTestPG(t))
		if err != nil {
			t.Errorf("open the test server to drop %s: %v", name, err)
			return
		}
		defer dropper.Close()
		if _, err := dropper.Exec(context.Background(), "drop database "+name+" with (force)"); err != nil {
			t.Errorf("drop the test database: %v", err)
		}
	})
	return pool, dsn
}
