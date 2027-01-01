//go:build testhooks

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
	"function events_controller_feed":      "both write the same events, and the later one only asks first whether a controller can receive one",
	"function events_controller_feed_lock": "the later one only locks fewer projects, and no row keeps a lock",
	"function events_row_security_stamp":   "the releases before knew no node.changed or no issue.role_failed, and left such an event to the readers of every project",
	"function issue_blocker_deliveries":    "the later one gives the same answers with the text of the shared merge walk, and the function only reads",
	"function session_clause_visible":      "the first one takes a row that only a migration made for a record of a session, and no row keeps what it answered",
	"function messages_row_security_stamp": "the first one names fewer readers of a message to an agent that its writer may not see, and nobody writes one before a project is private or a person is limited",
}

// writtenAgainBy names a file that writes many of them again, with the one reason for all.
var writtenAgainBy = map[string]string{
	"20261229191607_event_delivery_insert_schedule.up.sql": "both keep the same rows of an event's delivery, and the later one only skips the reads that an insert does not need",
	"20270101084000_search_records_policies.up.sql":        "the first form hides from an agent a search that it made for its person, and no row keeps what a policy answered",
}

var (
	sqlComment   = regexp.MustCompile(`(?m)--[^\n]*`)
	writtenNames = map[string]*regexp.Regexp{
		"function": regexp.MustCompile(`(?i)\bcreate (?:or replace )?function (?:"?public"?\.)?"?(\w+)"?\s*\(`),
		"view":     regexp.MustCompile(`(?i)\bcreate (?:or replace )?view (?:"?public"?\.)?"?(\w+)"?`),
		"policy":   regexp.MustCompile(`(?i)\b(?:create|alter) policy "?(\w+)"? on (?:only )?(?:"?public"?\.)?"?(\w+)"?`),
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
		// A database runs a baseline or the files that it covers, never both.
		if name := path.Base(at); name >= firstOfRequestRoles && !strings.HasSuffix(name, "_baseline.up.sql") {
			files[name] = heldMigration(t, at)
		}
	}
	again := writtenByMore(files)
	for _, object := range slices.Sorted(maps.Keys(again)) {
		unexplained := slices.DeleteFunc(slices.Clone(again[object]), func(file string) bool { return writtenAgainBy[file] != "" })
		if writtenAgain[object] == "" && len(unexplained) > 1 {
			t.Errorf("%v write %s: write it once, in its last form, where what it reads exists, or say in writtenAgain why not", again[object], object)
		}
	}
	for object := range writtenAgain {
		if again[object] == nil {
			t.Errorf("only one file writes %s by now, and writtenAgain still names it", object)
		}
	}
	for file := range writtenAgainBy {
		if files[file] == "" {
			t.Errorf("no file %s is there by now, and writtenAgainBy still names it", file)
		}
	}

	control := writtenByMore(map[string]string{
		"1.up.sql": `create function public.f() returns int; -- create view public.commented as select 1;
			create policy p on public.a using (true); create policy q on public.b using (false); create trigger g before insert on "public"."a" for each row execute function public.f(); create view public.commented as select 1;`,
		"2.up.sql": `create or replace function f() returns int; create policy "p" on "public"."a" using (false); create policy p on public.b using (true); alter policy q on public.b using (true);
			create or replace trigger g before update on public.a for each row execute function public.f(); -- create view public.commented as select 1;`,
	})
	if got, want := slices.Sorted(maps.Keys(control)), []string{"function f", "policy p on a", "policy q on b", "trigger g on a"}; !slices.Equal(got, want) {
		t.Errorf("control: the reader finds %v written twice, want %v", got, want)
	}
}
