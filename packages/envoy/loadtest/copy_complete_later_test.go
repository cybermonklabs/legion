package main

import (
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

const (
	laterParts = 4
	laterLooks = 160
)

const followedThread = `
	insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ('comment', '0197c5a4-1111-7abc-8def-0123456789ab', 'comment', 'project', 'live', '{}', '2026-12-01T10:00:00Z', '{"kind":"user","id":"alice"}', 0, 'ROLL');
	insert into comments (id, issue_key, author, body, created_at, node_kind, node_address)
		values ('0197c5a4-1111-7abc-8def-0123456789ab', 'ROLL-1', '{"kind":"user","id":"alice"}', 'A thread.', '2026-12-01T10:00:00Z', 'comment', '0197c5a4-1111-7abc-8def-0123456789ab');
	with follows (session_id, follows, seq) as (values ('session-that-stays', true, 1), ('session-that-left', false, 2)),
		told as (insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
			select 'ROLL-1', seq, case when follows then 'thread.follower_added' else 'thread.follower_removed' end, jsonb_build_object('kind', 'session', 'id', session_id),
				jsonb_build_object('comment_id', '0197c5a4-1111-7abc-8def-0123456789ab', 'session_id', session_id, 'by', jsonb_build_object('kind', 'session', 'id', session_id)), false, '2026-12-01T11:00:00Z', '2026-12-01T11:00:01Z' from follows)
	insert into comment_thread_follows (comment_id, session_id, follows, since) select '0197c5a4-1111-7abc-8def-0123456789ab', session_id, follows, '2026-12-01T11:00:00Z' from follows;
	update issues set last_seq = 2 where key = 'ROLL-1'`

// TestAMultipliedCopyStaysCompleteThroughEachLaterMigration makes a copy at the schema of the newest build
// that a dump may come from, runs the later migrations of this tree and asks for -check-complete after each
// group of them, as the cluster runner does before each rollout and each hour of load. A group is one or a few,
// so that the time does not grow with the tree, and each of four copies asks after another one. The first name
// among their failures ends the group to look at. No worker runs here, so a step that a migration adds to the key
// fill counts as ended, and the old events get their delivery's rows here.
func TestAMultipliedCopyStaysCompleteThroughEachLaterMigration(t *testing.T) {
	t.Parallel()
	ledgers, err := supportedCopyLedgers()
	if err != nil {
		t.Fatal(err)
	}
	from := slices.MaxFunc(ledgers, func(a, b copyMigrationLedger) int { return len(a.Migrations) - len(b.Migrations) })
	recorded := map[string]bool{}
	for _, one := range from.Migrations {
		recorded[one.Name] = true
	}
	base, later := fstest.MapFS{}, map[string]*fstest.MapFile{}
	if err := fs.WalkDir(store.Migrations(), "migrations", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(store.Migrations(), name)
		if err != nil {
			return err
		}
		up := strings.Replace(path.Base(name), ".down.sql", ".up.sql", 1)
		if _, err := strconv.Atoi(strings.SplitN(up, "_", 2)[0]); err == nil && !recorded[up] {
			later[name] = &fstest.MapFile{Data: data}
			return nil
		}
		base[name] = &fstest.MapFile{Data: data}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(later))
	for name := range later {
		if strings.HasSuffix(name, ".up.sql") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	group := (len(names) + laterLooks - 1) / laterLooks
	t.Logf("%d migrations after %s, in groups of %d", len(names), from.ServerCommit, group)
	for part := range laterParts {
		t.Run(strconv.Itoa(part), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.OpenFrom(t, "loadtest-copy-at-"+from.ServerCommit, func(databaseURL string) error {
				older, err := store.Open(ctx, databaseURL)
				if err != nil {
					return err
				}
				defer older.Pool.Close()
				if err := older.MigrateSet(ctx, base); err != nil {
					return err
				}
				_, err = older.Pool.Exec(ctx, `insert into projects (key, name, next_number, default_assignee, visibility) values ('ROLL', 'A copy that is rolled', 3, 'alice', 'public');
					insert into issues (key, project_key, number, title, status, created_by, rank) values
						('ROLL-1', 'ROLL', 1, 'One', 'todo', '{"kind":"user","id":"alice"}', 'a'), ('ROLL-2', 'ROLL', 2, 'Two', 'todo', '{"kind":"user","id":"alice"}', 'b')`)
				if err != nil {
					return err
				}
				_, err = older.Pool.Exec(ctx, followedThread)
				return err
			})
			if err := checkImageMigratedCopyLedger(ctx, database.Pool); err != nil {
				t.Fatalf("the copy's schema is not the one of %s: %v", from.ServerCommit, err)
			}
			run := func(opts copyOptions) error {
				_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
				return err
			}
			if err := run(copyOptions{CopyID: "rolled", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, StoredKeys: copyStoredKeysCarry, RecoveryPoint: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update public.loadtest_copy_progress set
				record = case step when $1 then record || '{"image_migrated": true}' else record end, step = case step when $2 then $3 else step end`, copyStepCensus, copyStepSearch, copyStepSearchFill); err != nil {
				t.Fatal(err)
			}
			check := func(after string) {
				if err := run(copyOptions{CopyID: "rolled", CheckComplete: true}); err != nil {
					t.Errorf("-check-complete after %s, the last of its group of %d: %v", after, group, err)
				}
			}
			check("the copy")
			set := maps.Clone(base)
			for at, name := range names {
				set[name] = later[name]
				if back := strings.TrimSuffix(name, ".up.sql") + ".down.sql"; later[back] != nil {
					set[back] = later[back]
				}
				if last := at == len(names)-1; !last && (at%group != group-1 || at/group%laterParts != part) {
					continue
				}
				if err := database.MigrateSet(ctx, set); err != nil {
					t.Fatalf("%s, or one of the %d before it: %v", path.Base(name), group*laterParts-1, err)
				}
				var steps []string
				if err := database.Pool.QueryRow(ctx, `with ended as (
						update key_fills set started_at = coalesce(started_at, now()), done_at = now() where done_at is null returning table_name
					), goes as (
						update key_fill_control set paused = false, stopped_because = null where paused
					) select coalesce(array_agg(table_name order by 1), '{}') from ended`).Scan(&steps); err != nil {
					t.Fatal(err)
				}
				if err := onesource.Deliver(ctx, onesource.NewLog(io.Discard, time.Now), database.Pool.Config().ConnConfig, 1000); err != nil {
					t.Fatalf("after %s: %v", path.Base(name), err)
				}
				if len(steps) > 0 {
					t.Logf("%s leaves steps of the key fill to the worker, which count as ended here: %s", path.Base(name), strings.Join(steps, ", "))
				}
				check(path.Base(name))
				if t.Failed() {
					return
				}
			}
		})
	}
}
