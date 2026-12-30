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

const (
	keptFile            = "the release that made it keeps its file, and "
	passesKeysFurther   = keptFile + "this form also passes keys on to tables that get theirs later"
	answersByRepository = keptFile + "this form holds an event about a repository to the rule of that repository"
	takesNoMark         = keptFile + "in this form an event about a repository passes no '*' on"
)

// writtenAgain names what a later migration writes again, with the reason why its first form stands until then.
var writtenAgain = map[string]string{
	"function dispatch_privacy_active":                      "the release that made it keeps its file, and the later form differs only for a value that no check allows yet",
	"function dispatch_role_for_build":                      "the release that made it answers its own servers by the first form",
	"function session_content_visible":                      "servers of the release before read a transcript by the first form until the tables behind the last one stand",
	"function agent_sessions_row_security_propagate":        passesKeysFurther,
	"function artifact_versions_row_security_propagate":     keptFile + "in this form one version at a time passes its keys on below a file of a conversation",
	"function artifacts_row_security_propagate":             passesKeysFurther,
	"function asks_row_security_propagate":                  passesKeysFurther,
	"function check_results_row_security_propagate":         passesKeysFurther,
	"function comments_row_security_propagate":              passesKeysFurther,
	"function components_row_security_propagate":            keptFile + "in this form a component that is stored again leaves alone what holds its keys already",
	"function dispatch_approval_document_event_keys":        answersByRepository,
	"function dispatch_artifact_deleted_event_keys":         answersByRepository,
	"function dispatch_artifact_renamed_event_keys":         answersByRepository,
	"function dispatch_artifact_version_event_keys":         answersByRepository,
	"function dispatch_ask_event_keys":                      answersByRepository,
	"function dispatch_ask_follower_event_keys":             answersByRepository,
	"function dispatch_ask_state_event_keys":                answersByRepository,
	"function dispatch_comment_created_event_keys":          answersByRepository,
	"function dispatch_comment_state_event_keys":            answersByRepository,
	"function dispatch_issue_blocker_event_keys":            answersByRepository,
	"function dispatch_issue_inherited_values":              keptFile + "this form reads priorities by the policy that they get later",
	"function dispatch_issue_parent_event_keys":             answersByRepository,
	"function dispatch_lock_going_inputs":                   keptFile + "this form reads no table that its input does not name",
	"function dispatch_message_state_event_keys":            answersByRepository,
	"function dispatch_person_words_event_keys":             answersByRepository,
	"function dispatch_person_words_form_event_keys":        answersByRepository,
	"function dispatch_session_failed_delivery_event_keys":  answersByRepository,
	"function dispatch_session_last_event_keys":             answersByRepository,
	"function dispatch_session_write_event_keys":            answersByRepository,
	"function events_row_security_propagate":                keptFile + "in this form an event also passes the rule of its repository on",
	"function events_row_security_stamp":                    keptFile + "in this form an event about a repository takes the rule of its row",
	"function handoffs_row_security_propagate":              passesKeysFurther,
	"function messages_row_security_propagate":              passesKeysFurther,
	"function messages_row_security_stamp":                  keptFile + "in this form a message also takes the keys of its undelivered events",
	"function outbox_role_copy_expiries_row_security_stamp": takesNoMark,
	"function word_questions_row_security_stamp":            takesNoMark,
	"function write_suggestions_row_security_stamp":         keptFile + "in this form a suggestion for a component takes no lock on it",
	"trigger zz_row_security_propagate on components":       keptFile + "in this form a component passes its keys on at its insert alone",
	"trigger zz_row_security_stamp on events":               keptFile + "in this form the rule of its repository stamps an event as well",
	"trigger zz_row_security_stamp on messages":             keptFile + "in this form its undelivered events stamp a message as well",
	"trigger zz_row_security_stamp_unfilled on events":      keptFile + "in this form an event without the rule of its repository is not filled",
}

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

// decidesEveryRow says whether a migration writes the stamps that public.session_use_judged answers for. They need no
// first form: while the walk over old entries (StepSessionUseWork) is not past a table, no preparation finishes, and the
// walk stamps each entry again whatever form stamped it.
func decidesEveryRow(name string) bool {
	return strings.HasPrefix(name, sessionUseFunctions) || strings.HasPrefix(name, sessionUseStamps)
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
		if name := path.Base(at); name >= firstOfRequestRoles && !decidesEveryRow(name) {
			files[name] = heldMigration(t, at)
		}
	}
	again := writtenByMore(files)
	for _, object := range slices.Sorted(maps.Keys(again)) {
		if writtenAgain[object] == "" {
			t.Errorf("%v write %s: write it once, in its last form, where what it reads exists, or say in writtenAgain why not", again[object], object)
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

// unpauseKeyFill is what an operator runs once a release is on: the fill of a database that holds rows starts paused.
const unpauseKeyFill = `update key_fill_control set paused = false`

// TestARowWrittenBetweenTwoFilesOfTheReleaseEndsWithTheLastKeys writes as a server of the release before does while the
// files run, and looks at the rows after the key fill.
func TestARowWrittenBetweenTwoFilesOfTheReleaseEndsWithTheLastKeys(t *testing.T) {
	t.Parallel()
	const stampsStand = 20261225193626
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
	const others = 20261225193612
	database := openMigratedTestStore(t, others)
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
	migrateAbove(t, database, others, latestVersion)
	changeRow(t, database, unpauseKeyFill)
	fillRowSecurityKeys(t, database)
	requireRowSecurityExpectedKeys(t, database, tables)
	contentWant(t, database, `select string_agg(coalesce(subject_project, array_to_string(target_project_keys, ',')), ' ' order by seq) from events where seq in (900001, 900002)`, "SEEDB *,SEEDB")
	contentWant(t, database, `select concat_ws(' ', c.project_key, x.project_key, w.project) from events e join project_access_changes c on c.event_id = e.id
		join outbox_role_copy_expiries x on x.event_id = e.id join word_questions w on w.event_id = e.id where e.seq = 900001`, "SEEDB SEEDB SEEDB")
}
