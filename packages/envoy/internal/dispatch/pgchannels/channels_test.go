package pgchannels

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

type entry struct {
	sends []string
	form  string
	why   string
}

const (
	rowNumber = `[0-9]+`
	randomID  = `[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}`
	anything  = `(?s).*`
	// moment is a timestamptz as row_to_json writes it.
	moment = `[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?[+-][0-9]{2}(?::[0-9]{2})?`
)

var entries = map[string]entry{
	"delivery_changes":                {},
	"dispatch_access_changed":         {},
	"dispatch_backlink_marks":         {},
	"dispatch_block_schema":           {},
	"dispatch_broker_revocations":     {},
	"dispatch_build_announced":        {},
	"dispatch_ci_serving":             {},
	"dispatch_delivery_intents":       {},
	"dispatch_delivery_settings":      {},
	"dispatch_deploy_fan_out":         {},
	"dispatch_edit_notices":           {},
	"dispatch_embeddings":             {},
	"dispatch_excerpts_owed":          {},
	"dispatch_github_authority":       {},
	"dispatch_legion_settings":        {},
	"dispatch_merge_group_cancel":     {},
	"dispatch_merge_window":           {},
	"dispatch_merge_window_refresh":   {},
	"dispatch_rank_orders":            {},
	"dispatch_server_processes":       {},
	"dispatch_session_access_changed": {},
	"dispatch_task_progress_owed":     {},
	"dispatch_upkeep":                 {},

	"delivery_freshness": {
		sends: []string{"json_build_object( 'last_event_at', new.last_event_at, 'last_reconcile_at', new.last_reconcile_at, 'last_error', case when new.last_error is not null then 'The last delivery reconcile failed.' end)::text"},
		form:  `\{"last_event_at" : [^,]+, "last_reconcile_at" : [^,]+, "last_error" : (?:null|"The last delivery reconcile failed\.")\}`,
		why:   "two times, and one fixed sentence while the last reconcile failed",
	},
	"dispatch_block_index_owed": {
		sends: []string{"artifact_id::text"}, form: randomID,
		why: "the random id of a document whose block index is behind",
	},
	"dispatch_check_states_owed": {
		sends: []string{"'review_checks'"}, form: `(?:review_checks)?`,
		why: "one fixed word, or nothing",
	},
	"dispatch_ci_receipt_coverage": {
		sends: []string{"row_to_json(recorded)::text"},
		form: `\{"stream_epoch":[0-9]+,"consumer_created":[0-9]+,"covered_through_seq":[0-9]+,"covered_at":(?:null|"` + moment + `"),` +
			`"last_receipt_fetch_at":"` + moment + `"\}`,
		why: "the numbers of the CI receipt stream's position and two times, one row for all repositories: they name no repository, head, issue or person",
	},
	"dispatch_delivery_settled": {
		sends: []string{"{intent.ID}"}, form: randomID,
		why: "a random id, of one delivery intent",
	},
	"dispatch_duty_holds": {
		sends: []string{"split_part(name, ':', 1)"}, form: `[a-z-]+`,
		why: "a hold's name up to its first colon, which duty.TryHold's rule keeps fixed: whom a hold is for stands after it",
	},
	"dispatch_event_commits": {
		sends: []string{"stamps"}, form: `\[\[[0-9]+,[0-9]+,[0-9]+\](?:,\[[0-9]+,[0-9]+,[0-9]+\])*\]`,
		why: "of each event just committed, its number in the one log of all projects and the moments it was written and committed",
	},
	"dispatch_github_read_attempts": {
		sends: []string{"new.read"}, form: `webhook_redelivery|architecture_import|delivery_reconcile|ci_reconcile`,
		why: "one of four fixed words",
	},
	"dispatch_going_run_events": {
		sends: []string{"{id}::uuid::text"}, form: randomID,
		why: "the random id of one command-bar run, which the server gives only to the person who asked",
	},
	"dispatch_going_runs": {
		sends: []string{"id::text", "{id}", "{record.Run}", "{written.ID}"}, form: randomID,
		why: "the random id of one command-bar run, which the server gives only to the person who asked",
	},
	"dispatch_legion_state": {
		sends: []string{"id::text"}, form: `[0-9]*`,
		why: "the number of a new legion_reads row, from one counter for all projects; nothing for a changed setting",
	},
	"dispatch_workflow_runs": {
		sends: []string{"{strconv.FormatInt(written.newest, 10)}"}, form: rowNumber,
		why: "the number of a new workflow_tuples row, from one counter for all projects",
	},

	"dispatch_doc_awareness": {
		sends: []string{"{sealed}"}, form: `[A-Za-z0-9+/]{66,}`,
		why: "base64 of what the room bus's keys seal: who has which document open goes unread, and only its length and its moment show; " +
			"docs' TestALoginHearsNoTypedTextAndNoSessionTitle listens to it",
	},

	"dispatch_server_deregistered": {sends: []string{"{r.ID}"}, form: randomID, why: "only a test build sends it"},
	"dispatch_test_hook_acks":      {sends: []string{"{string(payload)}"}, form: anything, why: "only a test build sends it"},
	"dispatch_test_hooks":          {sends: []string{"{part}"}, form: anything, why: "only a test build sends it"},
}

// unsent holds the channels that a constant names and nothing in the server notifies, with the reason.
var unsent = map[string]string{
	"dispatch_events":             "a process wakes its own readers of the event log on it (events.LogWaker), and no connection of the server listens on it",
	"dispatch_search_items_queue": "a process wakes its own loops on it (events.LogWaker), and no connection listens on it",
	"dispatch_test_block_index":   "only a test build listens on it",
}

// wakesOfTheLane is the statement in cievents.SetServing, which reads its channels from an argument and
// sends each an empty message. callsOf reads the channels off the callers.
var wakesOfTheLane = call{"packages/envoy/internal/dispatch/cievents/serving.go", "channel", ""}

func faultsOf(calls []call, constants []string) []string {
	var faults []string
	notified := map[string]bool{}
	for _, sent := range calls {
		if sent == wakesOfTheLane {
			continue
		}
		held, listed := entries[sent.channel]
		switch {
		case sent.channel == unreadStatement:
			faults = append(faults, fmt.Sprintf("%s runs %q: send with pg_notify, whose channel and message this test reads", sent.where, sent.payload))
		case !listed:
			faults = append(faults, fmt.Sprintf("%s, a channel with no entry: say in entries what its message may carry, and why every login that can connect to the database may hear it", sent))
		case sent.payload != "" && !slices.Contains(held.sends, sent.payload):
			faults = append(faults, fmt.Sprintf("%s, and its entry allows %q", sent, held.sends))
		}
		notified[sent.channel] = true
	}
	if !slices.Contains(calls, wakesOfTheLane) {
		faults = append(faults, wakesOfTheLane.where+" no longer sends as wakesOfTheLane says: take the exemption out")
	}
	for _, channel := range slices.Sorted(maps.Keys(entries)) {
		if !notified[channel] {
			faults = append(faults, "nothing notifies "+channel+": take its entry out")
		}
		if held := entries[channel]; len(held.sends) > 0 && (held.why == "" || held.form == "") {
			faults = append(faults, "the entry of "+channel+" lets a message through without its form or its reason")
		}
	}
	for _, channel := range constants {
		if _, listed := entries[channel]; !listed && unsent[channel] == "" {
			faults = append(faults, "a constant names the channel "+channel+", which has no entry")
		}
	}
	for _, channel := range slices.Sorted(maps.Keys(unsent)) {
		if !slices.Contains(constants, channel) {
			faults = append(faults, "no constant names "+channel+": take it out of unsent")
		}
	}
	slices.Sort(faults)
	return slices.Compact(faults)
}

func serverSources(t *testing.T) map[string][]byte {
	t.Helper()
	const root = "../../../../.."
	files := map[string][]byte{}
	visit := func(at string, found fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if found.IsDir() {
			if name == "packages/envoy/internal/cipher" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		files[name], err = os.ReadFile(at)
		return err
	}
	for _, tree := range []string{"/packages/envoy", "/dispatch"} {
		if err := filepath.WalkDir(root+tree, visit); err != nil {
			t.Fatalf("read the server's sources: %v", err)
		}
	}
	return withoutTestPackages(files)
}

var (
	testDirectory  = regexp.MustCompile(`test(?:/|$)`)
	importsTesting = regexp.MustCompile(`(?m)^(?:import\s+|\s+)"testing"$`)
)

// withoutTestPackages takes out the packages that help tests. The path alone does not tell: a package of
// the server can have a name that ends in test, and its senders would then go unread without a fault.
func withoutTestPackages(files map[string][]byte) map[string][]byte {
	helpsTests := map[string]bool{}
	for name, text := range files {
		if directory := path.Dir(name); testDirectory.MatchString(directory) && importsTesting.Match(text) {
			helpsTests[directory] = true
		}
	}
	maps.DeleteFunc(files, func(name string, _ []byte) bool { return helpsTests[path.Dir(name)] })
	return files
}

func databaseCalls(t *testing.T, database *store.Store) []call {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select p.oid::regprocedure::text, body.text
		from pg_proc p cross join lateral (select coalesce(pg_get_function_sqlbody(p.oid), p.prosrc)) body (text)
		where body.text ~* 'notify' and p.pronamespace <> 'pg_catalog'::regnamespace`)
	if err != nil {
		t.Fatalf("read the database's functions: %v", err)
	}
	var calls []call
	var function, body string
	if _, err := pgx.ForEachRow(rows, []any{&function, &body}, func() error {
		calls = append(calls, callsIn("the database's "+function, body, func(n int) string { return fmt.Sprintf("$%d", n) })...)
		return nil
	}); err != nil {
		t.Fatalf("read the database's functions: %v", err)
	}
	return calls
}

func TestEachChannelCarriesOnlyWhatItsEntryAllows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	source := readSources(serverSources(t))
	fromSource, err := source.calls()
	if err != nil {
		t.Fatalf("read the server's calls of pg_notify: %v", err)
	}
	constants := source.channelConstants()
	fromDatabase := databaseCalls(t, database)
	if len(fromSource) == 0 || len(fromDatabase) == 0 {
		t.Fatalf("read %d calls of pg_notify in the source and %d in the database, want some of each", len(fromSource), len(fromDatabase))
	}
	for _, fault := range faultsOf(slices.Concat(fromSource, fromDatabase), constants) {
		t.Error(fault)
	}

	for _, plant := range []struct{ name, file, old, new, fault string }{
		{"an issue's key in a run's signal", "workflowstore/write.go", "RunsChannel, strconv.FormatInt(written.newest, 10)", "RunsChannel, write.Issue",
			"workflowstore/write.go sends {write.Issue} on dispatch_workflow_runs"},
		{"a project's key in a state's announcement", "legion/store.go", ", id::text) from recorded", ", $1) from recorded",
			"legion/store.go sends {project} on dispatch_legion_state"},
		{"a repository's name in the refresh's wake", "delivery/window_facts.go", "`select pg_notify($1, '')`, MergeWindowRefreshChannel", "`select pg_notify($1, $2)`, MergeWindowRefreshChannel, e.repo",
			"delivery/window_facts.go sends {e.repo} on dispatch_merge_window_refresh"},
		{"a page's state without its seal", "docs/room_sync.go", "documentAwarenessChannel, sealed", "documentAwarenessChannel, body",
			"docs/room_sync.go sends {body} on dispatch_doc_awareness"},
		{"a person's login in a hold's release", "duty/hold.go", "split_part(name, ':', 1)) from released", "name) from released",
			"duty/hold.go sends name on dispatch_duty_holds"},
		{"a new channel", "legion/store.go", `"dispatch_legion_settings"`, `"dispatch_planted"`,
			"legion/store.go sends nothing on dispatch_planted, a channel with no entry"},
		{"a call in capitals", "legion/store.go", "`select pg_notify($1, '')`, SettingsChannel", "`select PG_NOTIFY($1, $2)`, SettingsChannel, project",
			"legion/store.go sends {project} on dispatch_legion_settings"},
		{"a NOTIFY statement", "legion/store.go", "`select pg_notify($1, '')`, SettingsChannel", "`select 1;\nNOTIFY dispatch_legion_settings, 'QUILL'`",
			"legion/store.go runs \"NOTIFY dispatch_legion_settings\": send with pg_notify"},
		{"a NOTIFY put together at run time", "legion/store.go", "`select pg_notify($1, '')`, SettingsChannel", "fmt.Sprintf(`notify %s, '%s'`, SettingsChannel, project)",
			"legion/store.go runs \"notify %s\": send with pg_notify"},
		{"a NOTIFY that a block in Go text puts together", "legion/store.go", "`select pg_notify($1, '')`, SettingsChannel", "`do $$ begin execute 'notify dispatch_delivery_intents, ' || quote_literal('`+project+`'); end $$`",
			"legion/store.go runs \"notify dispatch_delivery_intents\": send with pg_notify"},
		{"a NOTIFY on a channel added at run time", "legion/store.go", "`select pg_notify($1, '')`, SettingsChannel", "`notify `+channel",
			"legion/store.go runs \"notify {channel}\": send with pg_notify"},
		{"a NOTIFY on a channel whose end is added at run time", "legion/store.go", "`select pg_notify($1, '')`, SettingsChannel", "`NOTIFY dispatch_`+project+`, 'x'`",
			"legion/store.go runs \"NOTIFY dispatch_{project}\": send with pg_notify"},
		{"a channel that only an argument names", "delivery/window_facts.go", "`select pg_notify($1, '')`, MergeWindowRefreshChannel", "`select pg_notify(channel, '') from unnest($1::text[]) channel`, MergeWindowRefreshChannel",
			"delivery/window_facts.go sends nothing on channel, a channel with no entry"},
		{"a channel that only SetServing's caller names", "../../cmd/dispatch/ci_lane.go", "event, delivery.MergeWindowRefreshChannel,", `event, "dispatch_planted_wake",`,
			"cmd/dispatch/ci_lane.go sends nothing on dispatch_planted_wake, a channel with no entry"},
		{"an exemption that nothing needs", "cievents/serving.go", "pg_notify(channel, '') from unnest($1::text[]) channel", "pg_notify($1, '')",
			"cievents/serving.go no longer sends as wakesOfTheLane says"},
	} {
		name := path.Join("packages/envoy/internal/dispatch", plant.file)
		before := string(source.files[name])
		after := strings.Replace(before, plant.old, plant.new, 1)
		if after == before {
			t.Errorf("control: %s: %s does not hold %q", plant.name, name, plant.old)
			continue
		}
		planted := source.with(name, []byte(after))
		calls, err := planted.packageCalls(path.Dir(name))
		if err != nil {
			t.Fatalf("control: %s: %v", plant.name, err)
		}
		elsewhere := slices.DeleteFunc(slices.Clone(fromSource), func(sent call) bool { return path.Dir(sent.where) == path.Dir(name) })
		faults := faultsOf(slices.Concat(calls, elsewhere, fromDatabase), planted.channelConstants())
		if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, plant.fault) }) {
			t.Errorf("control: with %s the faults are %q, want one with %q", plant.name, faults, plant.fault)
		}
	}

	server := withoutTestPackages(map[string][]byte{
		"packages/envoy/internal/dispatch/latest/wake.go":     []byte("package latest\n\nimport \"context\"\n"),
		"packages/envoy/internal/dispatch/api/apitest/rig.go": []byte("package apitest\n\nimport (\n\t\"context\"\n\t\"testing\"\n)\n"),
		"packages/envoy/internal/dispatch/api/apitest/sql.go": []byte("package apitest\n"),
	})
	if read := slices.Collect(maps.Keys(server)); !slices.Equal(read, []string{"packages/envoy/internal/dispatch/latest/wake.go"}) {
		t.Errorf("control: of a server's package named latest and a package apitest this test reads %q, want the first alone", read)
	}

	for _, plant := range []struct{ body, fault string }{
		{"plpgsql as $$ begin perform pg_notify('dispatch_delivery_intents', key); end $$", "planted_notify(text) sends key on dispatch_delivery_intents"},
		{"sql begin atomic select pg_notify('dispatch_delivery_intents', key); end", "planted_notify(text) sends key on dispatch_delivery_intents"},
		{"plpgsql as $$ begin notify dispatch_delivery_intents, 'QUILL-7'; end $$", `planted_notify(text) runs "notify dispatch_delivery_intents": send with pg_notify`},
		{"plpgsql as $$ begin execute 'notify dispatch_delivery_intents, ' || quote_literal(key); end $$", `planted_notify(text) runs "notify dispatch_delivery_intents": send with pg_notify`},
		{"plpgsql as $$ begin execute 'notify ' || quote_ident('dispatch_delivery_intents') || ', ' || quote_literal(key); end $$", `planted_notify(text) runs "notify ": send with pg_notify`},
		{"plpgsql as $$ begin execute $text$notify dispatch_delivery_intents, $text$ || quote_literal(key); end $$", `planted_notify(text) runs "notify dispatch_delivery_intents": send with pg_notify`},
		{"plpgsql as $$ begin execute format('notify %I, %L', 'dispatch_delivery_intents', key); end $$", `planted_notify(text) runs "notify %I": send with pg_notify`},
	} {
		if _, err := database.Pool.Exec(testwait.Context(t), "create function planted_notify(key text) returns void language "+plant.body); err != nil {
			t.Fatalf("plant a function that sends a key: %v", err)
		}
		faults := faultsOf(slices.Concat(fromSource, databaseCalls(t, database)), constants)
		if len(faults) != 1 || !strings.Contains(faults[0], plant.fault) {
			t.Errorf("control: with a function in %s the faults are %q, want one with %q", plant.body, faults, plant.fault)
		}
		if _, err := database.Pool.Exec(testwait.Context(t), "drop function planted_notify(text)"); err != nil {
			t.Fatalf("drop the planted function: %v", err)
		}
	}
}
