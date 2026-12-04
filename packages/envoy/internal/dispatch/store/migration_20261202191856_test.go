package store

import (
	"context"
	"testing"
	"time"
)

// projectsPrivateSinceVersion adds projects.private_since, writes it on each closing or private
// project, and keeps it for every later writer through the trigger projects_private_since.
const projectsPrivateSinceVersion = 20261202191856

// Over a closing project (SHUT), a private one (PRIV) and a public one (PUB), the census of
// 20261202191856 answers 0 and passes, and the migration gives SHUT its closing_since, PRIV the
// migration's time and PUB none. From then on the trigger gives a project an SQL statement alone
// makes private, or inserts private, the statement's time; keeps the time of a project that stays
// closing or private, the switch's completion among them; and clears it once a project is public
// and not closing.
func TestEachClosingOrPrivateProjectHasAPrivateSinceFrom20261202191856(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, projectsPrivateSinceVersion-1)
	closing := time.Date(2026, 11, 30, 10, 0, 0, 500000000, time.UTC)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, visibility) values
			('SHUT', 'Shut', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private'), ('PUB', 'Public', 'alice', 'public');
		update projects set closing_since = '2026-11-30T10:00:00.5Z' where key = 'SHUT';
	`); err != nil {
		t.Fatalf("seed a closing, a private and a public project: %v", err)
	}

	if count, refused := censusOfOne(t, store, projectsPrivateSinceVersion); count != 0 || refused {
		t.Fatalf("census of %d = %d (refused %t), want 0 and no refusal", projectsPrivateSinceVersion, count, refused)
	}
	var before time.Time
	if err := store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&before); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, projectsPrivateSinceVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", projectsPrivateSinceVersion, err)
	}

	privateSince := func(key string) *time.Time {
		t.Helper()
		var since *time.Time
		if err := store.Pool.QueryRow(ctx, `select private_since from projects where key = $1`, key).Scan(&since); err != nil {
			t.Fatalf("read %s's private_since: %v", key, err)
		}
		return since
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	if got := privateSince("SHUT"); got == nil || !got.Equal(closing) {
		t.Fatalf("SHUT, closing since %s, is private since %v after the migration, want its closing_since", closing, got)
	}
	priv := privateSince("PRIV")
	if priv == nil || priv.Before(before) {
		t.Fatalf("PRIV, private, is private since %v after the migration, want the migration's time, after %s", priv, before)
	}
	if got := privateSince("PUB"); got != nil {
		t.Fatalf("PUB, public, is private since %s after the migration, want none", got)
	}

	exec(`update projects set visibility = 'private', closing_since = null where key = 'SHUT'`)
	if got := privateSince("SHUT"); got == nil || !got.Equal(closing) {
		t.Fatalf("SHUT, its switch to private completed, is private since %v, want %s, the time it kept", got, closing)
	}
	exec(`update projects set visibility = 'public' where key = 'PRIV'`)
	if got := privateSince("PRIV"); got != nil {
		t.Fatalf("PRIV, made public, is private since %s, want none", got)
	}
	exec(`update projects set visibility = 'private' where key = 'PUB'`)
	pub := privateSince("PUB")
	if pub == nil || !pub.After(*priv) {
		t.Fatalf("PUB, made private by an SQL statement alone, is private since %v, want that statement's time, after %s", pub, priv)
	}
	exec(`update projects set visibility = 'private', slack_channels = '{C0PUB00001}' where key = 'PUB'`)
	if got := privateSince("PUB"); got == nil || !got.Equal(*pub) {
		t.Fatalf("PUB, written again while private, is private since %v, want %s, the time it kept", got, pub)
	}
	exec(`insert into projects (key, name, default_assignee, visibility) values ('NEW', 'New', 'alice', 'private')`)
	if got := privateSince("NEW"); got == nil || !got.After(*pub) {
		t.Fatalf("NEW, inserted private, is private since %v, want the insert's time, after %s", got, pub)
	}
}
