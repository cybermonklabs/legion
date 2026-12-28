package store

import (
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// firstOfRequestRoles begins the migrations that put requests under row policies.
const firstOfRequestRoles = "20261225163000"

// writtenAgain names what a later migration writes again, with the reason why its first form stands until then.
var writtenAgain = map[string]string{
	"function dispatch_privacy_active": "the release that made it keeps its file, and the later form differs only for a value that no check allows yet",
	"function dispatch_role_for_build": "the release that made it answers its own servers by the first form",
	"function session_content_visible": "servers of the release before read a transcript by the first form until the tables behind the last one stand",
}

// stampRepairs names, for each table whose stamp a later migration writes again, the step of the key fill that takes the
// rows which the earlier form keyed.
var stampRepairs = map[string]string{
	"events":            "events_undelivered_copies",
	"messages":          "messages_undelivered_copies",
	"write_suggestions": "write_suggestions_added_sources",
}

var stampOfTable = regexp.MustCompile(`^(?:function (\w+)_row_security_stamp|trigger zz_row_security_stamp(?:_unfilled)? on (\w+))$`)

var (
	sqlComment   = regexp.MustCompile(`(?m)--[^\n]*`)
	writtenNames = map[string]*regexp.Regexp{
		"function": regexp.MustCompile(`(?i)\bcreate (?:or replace )?function (?:"?public"?\.)?"?(\w+)"?\s*\(`),
		"view":     regexp.MustCompile(`(?i)\bcreate (?:or replace )?view (?:"?public"?\.)?"?(\w+)"?`),
		"policy":   regexp.MustCompile(`(?i)\bcreate policy "?(\w+)"? on (?:only )?(?:"?public"?\.)?"?(\w+)"?`),
		"trigger":  regexp.MustCompile(`(?i)\bcreate (?:or replace )?(?:constraint )?trigger "?(\w+)"?\s[^;]*?\son (?:only )?(?:"?public"?\.)?"?(\w+)"?`),
	}
)

// writtenByMore is each function, view, policy and trigger that more than one of the files writes, with the files.
func writtenByMore(files map[string]string) map[string][]string {
	written := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		text := sqlComment.ReplaceAllString(files[name], "")
		for kind, pattern := range writtenNames {
			for _, found := range pattern.FindAllStringSubmatch(text, -1) {
				object := kind + " " + strings.Join(found[1:], " on ")
				if !slices.Contains(written[object], name) {
					written[object] = append(written[object], name)
				}
			}
		}
	}
	maps.DeleteFunc(written, func(_ string, names []string) bool { return len(names) < 2 })
	return written
}

// TestNoMigrationWritesAgainWhatAnotherWrote: a server of the release before writes rows between two files of a release,
// and the key fill passes over a row that got its keys by the first form of a stamp.
func TestNoMigrationWritesAgainWhatAnotherWrote(t *testing.T) {
	t.Parallel()
	paths, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, at := range paths {
		if name := path.Base(at); name >= firstOfRequestRoles {
			files[name] = heldMigration(t, at)
		}
	}
	again := writtenByMore(files)
	var steps []string
	for _, fill := range rowSecurityKeyFills() {
		steps = append(steps, fill.progress)
	}
	repaired := map[string]bool{}
	for _, object := range slices.Sorted(maps.Keys(again)) {
		if stamp := stampOfTable.FindStringSubmatch(object); stamp != nil {
			table := stamp[1] + stamp[2]
			repaired[table] = true
			if step := stampRepairs[table]; step == "" || !slices.Contains(steps, step) {
				t.Errorf("%v write %s, and no step of the key fill takes the rows of the earlier form: the step is %q", again[object], object, step)
			}
			continue
		}
		if writtenAgain[object] == "" {
			t.Errorf("%v write %s: write it once, in its last form, where what it reads exists, or say in writtenAgain why not", again[object], object)
		}
	}
	for table := range stampRepairs {
		if !repaired[table] {
			t.Errorf("only one file writes the stamp of %s by now, and stampRepairs still names it", table)
		}
	}
	for object := range writtenAgain {
		if again[object] == nil {
			t.Errorf("only one file writes %s by now, and writtenAgain still names it", object)
		}
	}

	control := writtenByMore(map[string]string{
		"1.up.sql": `create function public.f() returns int; -- create view public.commented as select 1;
			create policy p on public.a using (true); create trigger g before insert on "public"."a" for each row execute function public.f(); create view public.commented as select 1;`,
		"2.up.sql": `create or replace function f() returns int; create policy "p" on "public"."a" using (false); create policy p on public.b using (true);
			create or replace trigger g before update on public.a for each row execute function public.f(); -- create view public.commented as select 1;`,
	})
	if got, want := slices.Sorted(maps.Keys(control)), []string{"function f", "policy p on a", "trigger g on a"}; !slices.Equal(got, want) {
		t.Errorf("control: the reader finds %v written twice, want %v", got, want)
	}
}

// TestARowWrittenBetweenTwoFilesOfTheReleaseEndsWithTheLastKeys writes as a server of the release before does while the
// files run, and looks at the rows after the key fill.
func TestARowWrittenBetweenTwoFilesOfTheReleaseEndsWithTheLastKeys(t *testing.T) {
	t.Parallel()
	const stampsStand = 20261225193612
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
