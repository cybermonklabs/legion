package store

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const unpauseKeyFill = `update key_fill_control set paused = false`

// TestARowWrittenBetweenTwoFilesOfTheReleaseEndsWithTheLastKeys writes as a server of the release before does while the
// files run, and looks at the rows after the key fill.
func TestARowWrittenBetweenTwoFilesOfTheReleaseEndsWithTheLastKeys(t *testing.T) {
	t.Parallel()
	const stampsStand = 20261229080218
	write := func(t *testing.T, database *Store) {
		t.Helper()
		changeRow(t, database, `insert into events (type, actor, payload, notify, seq)
			values ('user_agent_state.updated', '{"kind":"user","id":"carol"}', '{"login":"carol","session_id":"nobody"}', false, 1)`)
		changeRow(t, database, `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
			values ('issue', 'KEYCASE-1', 'user', 'carol', 'related', 1, 'session', 'nobody')`)
		changeRow(t, database, `insert into issue_sessions (issue_key, session_id, first_at) values ('KEYCASE-1', 'nobody', now())`)
	}
	tables := []string{"events", "write_suggestions", "issue_sessions"}
	for _, stage := range []struct {
		name, before string
		stale        []string
	}{
		{name: "as the files stand"},
		{name: "with the stamps of an earlier rule", before: "events write_suggestions", stale: []string{"events", "write_suggestions"}},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, stampsStand)
			seedContentProjects(t, database)
			earlier := beforeSessionTuples(contentSQLRegistry())
			for _, name := range strings.Fields(stage.before) {
				stamp, err := earlier.stampSQL(name)
				if err != nil {
					t.Fatal(err)
				}
				changeRow(t, database, stamp)
			}
			write(t, database)
			contentWant(t, database, `select count(*)::text from issue_sessions where project_key is null`, "1")
			for _, name := range strings.Fields(stage.before) {
				stamp, err := RowSecurityClasses.stampSQL(name)
				if err != nil {
					t.Fatal(err)
				}
				changeRow(t, database, stamp)
			}
			migrateAbove(t, database, stampsStand, latestVersion)
			changeRow(t, database, unpauseKeyFill)
			fillRowSecurityKeys(t, database)
			for _, name := range tables {
				rows := countRowSecurityRows(t, database, name, rowSecurityExpectedKeyDifferenceSQL(rowSecurityMetadataOf(t, name)))
				if stale := slices.Contains(stage.stale, name); (rows != 0) != stale {
					t.Errorf("%s: %d rows hold other keys than the last rule gives, want some: %t", name, rows, stale)
				}
			}
			contentWant(t, database, `select project_key from issue_sessions`, "SEEDA")
		})
	}
}

// TestARowWrittenBeforeItsTableIsStampedEndsWithTheLastKeys: the tables of contentStampedAlone take writes without a
// stamp while the tables that take keys from them have theirs. A change of a parent passes such a row by, and the key
// fill comes after the last migration.
func TestARowWrittenBeforeItsTableIsStampedEndsWithTheLastKeys(t *testing.T) {
	t.Parallel()
	const others = 20261229080211
	database := openMigratedTestStore(t, others)
	phase := time.Now()
	stamped := readNames(t, database.Pool, `select tgrelid::regclass::text from pg_catalog.pg_trigger where tgname = 'zz_row_security_stamp'`)
	var followers []string
	for name, table := range RowSecurityClasses {
		if slices.Contains(contentStampedAlone, name) {
			if slices.Contains(stamped, name) {
				t.Fatalf("%s has its stamp at migration %d, so no row is written before it", name, others)
			}
			continue
		}
		if slices.Contains(stamped, name) && slices.ContainsFunc(table.edges(), func(edge RowSecurityParent) bool { return slices.Contains(contentStampedAlone, edge.Table) }) {
			followers = append(followers, name)
		}
	}
	slices.Sort(followers)
	if want := []string{"outbox_role_copy_expiries", "project_access_changes", "word_questions"}; !slices.Equal(followers, want) {
		t.Fatalf("the tables that take keys from %v are %v, want %v: write a row of each new one below", contentStampedAlone, followers, want)
	}
	tables := slices.Concat(contentStampedAlone, followers)
	seedContentProjects(t, database)
	seedContentCatalog(t, database, tables)
	for _, statement := range []string{
		`insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ('7c000000-0000-4000-8000-000000000001', 'SEEDA', 'gap', 'gap', 'file', '{"kind":"user","id":"carol"}')`,
		`insert into events (type, artifact_id, actor, payload, notify, seq)
			values ('artifact.created', '7c000000-0000-4000-8000-000000000001', '{"kind":"user","id":"carol"}', '{}', false, 900001)`,
		`insert into events (type, actor, payload, notify, seq)
			select 'role.undelivered', '{"kind":"system","id":"dispatch"}', jsonb_build_object('event_id', id, 'role', 'nobody'), false, 900002 from events where seq = 900001`,
		`insert into project_access_changes (event_id) select id from events where seq = 900001`,
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
			select id, 'nobody', 1, 900001, 'gap', now(), now() from events where seq = 900001`,
		`insert into word_questions (person, source, event_id, text_key, written_at, day)
			select 'carol', 'event', id, 'gap', now(), current_date from events where seq = 900001`,
		`update artifacts set project_key = 'SEEDB' where id = '7c000000-0000-4000-8000-000000000001'`,
	} {
		contentExec(t, database, statement)
	}
	for _, name := range tables {
		if countRowSecurityRows(t, database, name, "("+rowSecurityMetadataOf(t, name).Complete+") is not true") == 0 {
			t.Errorf("every row of %s has its keys at migration %d, so the fill has nothing to do", name, others)
		}
	}
	phase = storeTemplatePhase(t, "seed-and-check-unstamped-rows", phase)
	migrateAbove(t, database, others, latestVersion)
	phase = storeTemplatePhase(t, "migrate-above-fixture-version", phase)
	changeRow(t, database, unpauseKeyFill)
	fillRowSecurityKeys(t, database)
	phase = storeTemplatePhase(t, "fill-row-security-keys", phase)
	requireRowSecurityExpectedKeys(t, database, tables)
	contentWant(t, database, `select string_agg(coalesce(subject_project, array_to_string(target_project_keys, ',')), ' ' order by seq) from events where seq in (900001, 900002)`, "SEEDB *")
	contentWant(t, database, `select concat_ws(' ', c.project_key, x.project_key, w.subject_project) from events e join project_access_changes c on c.event_id = e.id
		join outbox_role_copy_expiries x on x.event_id = e.id join word_questions w on w.event_id = e.id where e.seq = 900001`, "SEEDB SEEDB SEEDB")
	storeTemplatePhase(t, "check-final-keys", phase)
}
