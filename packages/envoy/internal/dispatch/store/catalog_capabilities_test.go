package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireCatalogTable(t *testing.T, ctx context.Context, database *store.Store, q store.Queryer, table string, want bool) {
	t.Helper()
	got, err := database.HasTable(ctx, q, table)
	if err != nil || got != want {
		t.Fatalf("HasTable(%q) = (%t, %v), want (%t, nil)", table, got, err, want)
	}
}

func requireCatalogColumn(t *testing.T, ctx context.Context, database *store.Store, q store.Queryer, table, column string, want bool) {
	t.Helper()
	got, err := database.HasColumn(ctx, q, table, column)
	if err != nil || got != want {
		t.Fatalf("HasColumn(%q, %q) = (%t, %v), want (%t, nil)", table, column, got, err, want)
	}
}

func requireCommentSendKeyForm(t *testing.T, ctx context.Context, database *store.Store, q store.Queryer, commentID, want string) {
	t.Helper()
	got, err := database.CommentSendKeyForm(ctx, q, commentID)
	if err != nil || got != want {
		t.Fatalf("CommentSendKeyForm(%q) = (%q, %v), want (%q, nil)", commentID, got, err, want)
	}
}

func TestCatalogCapabilitiesDiscoverCommittedSchema(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	installer := storetest.SecondProcess(t, database)
	reader := enterPostAttemptBegin(t, ctx, database)

	for range 2 {
		requireCatalogTable(t, ctx, database, reader, "comments", false)
		requireCatalogColumn(t, ctx, database, reader, "comments", "send_key_form", false)
		requireCommentSendKeyForm(t, ctx, database, reader, enterPostAttemptTestA, "")
	}
	if _, err := reader.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("absent-table discovery aborted its transaction: %v", err)
	}

	if _, err := installer.Pool.Exec(ctx, `create table public.comments (id uuid primary key)`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		requireCatalogTable(t, ctx, database, reader, "comments", true)
		requireCatalogColumn(t, ctx, database, reader, "comments", "send_key_form", false)
		requireCommentSendKeyForm(t, ctx, database, reader, enterPostAttemptTestA, "")
	}
	if _, err := reader.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("absent-column discovery aborted its transaction: %v", err)
	}

	if _, err := installer.Pool.Exec(ctx, `alter table public.comments add column send_key_form text`); err != nil {
		t.Fatal(err)
	}
	if _, err := installer.Pool.Exec(ctx, `insert into public.comments (id, send_key_form) values ($1, 'message')`, enterPostAttemptTestA); err != nil {
		t.Fatal(err)
	}
	requireCatalogColumn(t, ctx, database, reader, "comments", "send_key_form", true)
	requireCommentSendKeyForm(t, ctx, database, reader, enterPostAttemptTestA, "message")
}

func TestCommentSendKeyFormReadsStoredValues(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	if _, err := database.Pool.Exec(ctx, `create table public.comments (id uuid primary key, send_key_form text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into public.comments (id, send_key_form) values ($1, null), ($2, 'message'), ($3, 'comment')`,
		enterPostAttemptTestA, enterPostAttemptTestB, enterPostAttemptTestC); err != nil {
		t.Fatal(err)
	}
	processes := []*store.Store{database, storetest.SecondProcess(t, database)}
	for _, process := range processes {
		for _, row := range []struct {
			id, form string
		}{
			{enterPostAttemptTestA, ""},
			{enterPostAttemptTestB, "message"},
			{enterPostAttemptTestC, "comment"},
		} {
			requireCommentSendKeyForm(t, ctx, process, process.Pool, row.id, row.form)
		}
		if form, err := process.CommentSendKeyForm(ctx, process.Pool, "00000000-0000-4000-8000-000000000000"); form != "" || !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("missing comment form = (%q, %v), want (empty, pgx.ErrNoRows)", form, err)
		}
		if form, err := process.CommentSendKeyForm(ctx, process.Pool, "not-a-uuid"); form != "" || err == nil {
			t.Fatalf("invalid comment id = (%q, %v), want an error", form, err)
		} else {
			enterPostAttemptRequirePgError(t, err, "22P02")
		}
	}
	if _, err := processes[1].Pool.Exec(ctx, `update public.comments set send_key_form = 'comment' where id = $1`, enterPostAttemptTestB); err != nil {
		t.Fatal(err)
	}
	for _, process := range processes {
		requireCommentSendKeyForm(t, ctx, process, process.Pool, enterPostAttemptTestB, "comment")
	}
}

func TestCatalogCapabilitiesUsePublicSchema(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	tx := enterPostAttemptBegin(t, ctx, database)
	enterPostAttemptExec(t, ctx, tx, `
		create schema catalog_decoy;
		create table catalog_decoy.comments (id uuid primary key, send_key_form text);
		create table catalog_decoy.decoy_only (send_key_form text);
		set local search_path = catalog_decoy, public`)
	enterPostAttemptExec(t, ctx, tx, `insert into catalog_decoy.comments (id, send_key_form) values ($1, 'message')`, enterPostAttemptTestA)

	requireCatalogTable(t, ctx, database, tx, "comments", false)
	requireCatalogTable(t, ctx, database, tx, "decoy_only", false)
	requireCatalogColumn(t, ctx, database, tx, "comments", "send_key_form", false)
	requireCommentSendKeyForm(t, ctx, database, tx, enterPostAttemptTestA, "")

	enterPostAttemptExec(t, ctx, tx, `create table public.comments (id uuid primary key)`)
	requireCatalogTable(t, ctx, database, tx, "comments", true)
	requireCatalogColumn(t, ctx, database, tx, "comments", "send_key_form", false)
	requireCommentSendKeyForm(t, ctx, database, tx, enterPostAttemptTestA, "")

	enterPostAttemptExec(t, ctx, tx, `alter table public.comments add column send_key_form text`)
	enterPostAttemptExec(t, ctx, tx, `insert into public.comments (id, send_key_form) values ($1, 'comment')`, enterPostAttemptTestA)
	requireCatalogColumn(t, ctx, database, tx, "comments", "send_key_form", true)
	requireCommentSendKeyForm(t, ctx, database, tx, enterPostAttemptTestA, "comment")

	requireCatalogTable(t, ctx, database, tx, "comments' OR true --", false)
	requireCatalogColumn(t, ctx, database, tx, "comments", "send_key_form' OR true --", false)
	enterPostAttemptExec(t, ctx, tx, `set local search_path = ''`)
	requireCatalogTable(t, ctx, database, tx, "comments", true)
	requireCatalogColumn(t, ctx, database, tx, "comments", "send_key_form", true)
	requireCommentSendKeyForm(t, ctx, database, tx, enterPostAttemptTestA, "comment")
}

func TestCatalogCapabilitiesUseSuppliedQueryerAcrossDatabases(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	installed := enterPostAttemptDatabase(t)
	empty := enterPostAttemptDatabase(t)
	if _, err := installed.Pool.Exec(ctx, `create table public.comments (id uuid primary key, send_key_form text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := installed.Pool.Exec(ctx, `insert into public.comments (id, send_key_form) values ($1, 'message')`, enterPostAttemptTestA); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		for _, receiver := range []*store.Store{installed, empty} {
			requireCatalogTable(t, ctx, receiver, installed.Pool, "comments", true)
			requireCatalogColumn(t, ctx, receiver, installed.Pool, "comments", "send_key_form", true)
			requireCommentSendKeyForm(t, ctx, receiver, installed.Pool, enterPostAttemptTestA, "message")
			requireCatalogTable(t, ctx, receiver, empty.Pool, "comments", false)
			requireCatalogColumn(t, ctx, receiver, empty.Pool, "comments", "send_key_form", false)
			requireCommentSendKeyForm(t, ctx, receiver, empty.Pool, enterPostAttemptTestA, "")
		}
	}
}

func TestCatalogCapabilitiesForgetRolledBackSchema(t *testing.T) {
	t.Parallel()
	for _, existingTable := range []bool{false, true} {
		name := "table"
		if existingTable {
			name = "column"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := enterPostAttemptDatabase(t)
			if existingTable {
				if _, err := database.Pool.Exec(ctx, `create table public.comments (id uuid primary key)`); err != nil {
					t.Fatal(err)
				}
			}
			tx := enterPostAttemptBegin(t, ctx, database)
			if existingTable {
				enterPostAttemptExec(t, ctx, tx, `alter table public.comments add column send_key_form text`)
			} else {
				enterPostAttemptExec(t, ctx, tx, `create table public.comments (id uuid primary key, send_key_form text)`)
			}
			enterPostAttemptExec(t, ctx, tx, `insert into public.comments (id, send_key_form) values ($1, 'message')`, enterPostAttemptTestA)
			requireCatalogTable(t, ctx, database, tx, "comments", true)
			requireCatalogColumn(t, ctx, database, tx, "comments", "send_key_form", true)
			requireCommentSendKeyForm(t, ctx, database, tx, enterPostAttemptTestA, "message")
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			requireCatalogTable(t, ctx, database, database.Pool, "comments", existingTable)
			requireCatalogColumn(t, ctx, database, database.Pool, "comments", "send_key_form", false)
			requireCommentSendKeyForm(t, ctx, database, database.Pool, enterPostAttemptTestA, "")
		})
	}
}

func TestCatalogCapabilitiesReturnQueryErrors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	if _, err := database.Pool.Exec(ctx, `create table public.comments (id uuid primary key, send_key_form text)`); err != nil {
		t.Fatal(err)
	}
	requireCatalogTable(t, ctx, database, database.Pool, "comments", true)
	requireCatalogColumn(t, ctx, database, database.Pool, "comments", "send_key_form", true)

	tx := enterPostAttemptBegin(t, ctx, database)
	_, err := tx.Exec(ctx, `select 1 / 0`)
	enterPostAttemptRequirePgError(t, err, "22012")
	if found, err := database.HasTable(ctx, tx, "comments"); found || err == nil {
		t.Fatalf("table discovery on failed transaction = (%t, %v), want an error", found, err)
	} else {
		enterPostAttemptRequirePgError(t, err, "25P02")
	}
	if found, err := database.HasColumn(ctx, tx, "comments", "send_key_form"); found || err == nil {
		t.Fatalf("column discovery on failed transaction = (%t, %v), want an error", found, err)
	} else {
		enterPostAttemptRequirePgError(t, err, "25P02")
	}
	if form, err := database.CommentSendKeyForm(ctx, tx, enterPostAttemptTestA); form != "" || err == nil {
		t.Fatalf("form discovery on failed transaction = (%q, %v), want an error", form, err)
	} else {
		enterPostAttemptRequirePgError(t, err, "25P02")
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if found, err := database.HasTable(canceled, database.Pool, "comments"); found || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled table discovery = (%t, %v), want context.Canceled", found, err)
	}
	if found, err := database.HasColumn(canceled, database.Pool, "comments", "send_key_form"); found || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled column discovery = (%t, %v), want context.Canceled", found, err)
	}
	if form, err := database.CommentSendKeyForm(canceled, database.Pool, enterPostAttemptTestA); form != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled form discovery = (%q, %v), want context.Canceled", form, err)
	}
}
