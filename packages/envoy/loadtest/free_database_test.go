package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestACopyAndADropWaitForADatabaseThatAnotherSessionHolds: a session on the source for longer than
// Postgres's own 5 s delays the copy and does not fail it; one of our own login's on the copy does not
// stop its drop; and a source held past the wait is refused naming who holds it.
func TestACopyAndADropWaitForADatabaseThatAnotherSessionHolds(t *testing.T) {
	admin := shapeTestAdmin(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	source := fmt.Sprintf("loadtest_free_%d", time.Now().UnixNano())
	made := source + "_copy"
	quiet := log.New(io.Discard, "", 0)
	for _, name := range []string{source, made} {
		t.Cleanup(func() {
			c, err := pgx.Connect(ctx, admin)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close(ctx)
			if _, err := c.Exec(ctx, "drop database if exists "+name+" with (force)"); err != nil {
				t.Error(err)
			}
		})
	}
	hold := func(name string) *pgx.Conn {
		dsn, err := pgx.ParseConfig(admin)
		if err != nil {
			t.Fatal(err)
		}
		dsn.Database = name
		dsn.RuntimeParams["application_name"] = "the-holder"
		c, err := pgx.ConnectConfig(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if _, err := conn.Exec(ctx, "create database "+source); err != nil {
		t.Fatal(err)
	}
	copySQL := "create database " + made + " template " + source
	holder := hold(source)
	if err := execWhenFree(ctx, conn, source, copySQL, 0, quiet); err == nil || !strings.Contains(err.Error(), "the-holder") {
		t.Errorf("a source held past the wait answered %v, want a refusal naming its holder", err)
	}
	time.AfterFunc(7*time.Second, func() { _ = holder.Close(ctx) })
	if err := execWhenFree(ctx, conn, source, copySQL, time.Minute, quiet); err != nil {
		t.Fatalf("a copy of a source held for 7 s: %v", err)
	}
	left := hold(made)
	defer left.Close(ctx)
	if err := execWhenFree(ctx, conn, made, "drop database "+made+" with (force)", time.Minute, quiet); err != nil {
		t.Errorf("a drop of a database that a session of our own holds: %v", err)
	}
}

func TestOnlyAHeldDatabaseIsTriedAgain(t *testing.T) {
	for _, c := range []struct {
		code, message string
		busy          bool
	}{
		{"55006", `database "dispatch_rank" is being accessed by other users`, true},
		{"42501", "permission denied to terminate process", true},
		{"42501", "must be owner of database dispatch_rank", false},
		{"3D000", `database "dispatch_rank" does not exist`, false},
	} {
		if got := databaseBusy(fmt.Errorf("drop: %w", &pgconn.PgError{Code: c.code, Message: c.message})); got != c.busy {
			t.Errorf("%s %s counts as held %t, want %t", c.code, c.message, got, c.busy)
		}
	}
}
