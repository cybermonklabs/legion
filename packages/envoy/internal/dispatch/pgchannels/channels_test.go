package pgchannels

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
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
	"dispatch_events":                 {},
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
	"dispatch_check_states_owed": {
		sends: []string{"'review_checks'"}, form: `(?:review_checks)?`,
		why: "one fixed word, or nothing",
	},
	"dispatch_delivery_settled": {
		sends: []string{"{intent.ID}"}, form: randomID,
		why: "the random id of one delivery intent, which stands nowhere outside the database",
	},
	"dispatch_duty_holds": {
		sends: []string{"split_part(name, ':', 1)"}, form: `[a-z-]+`,
		why: "the fixed part of a hold's name; whom a hold is for follows the colon and stays out",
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
	"dispatch_workflow_plans": {
		sends: []string{"{strconv.FormatInt(written.newest, 10)}"}, form: rowNumber,
		why: "the number of a new workflow_tuples row, from one counter for all projects",
	},
	"dispatch_workflow_runs": {
		sends: []string{"{strconv.FormatInt(written.newest, 10)}"}, form: rowNumber,
		why: "the number of a new workflow_tuples row, from one counter for all projects",
	},

	"dispatch_doc_awareness": {
		sends: []string{"{payload}"}, form: anything,
		why: "a document's id, and in the base64 field d the login, colour and cursor of whoever has it open; " +
			"the server forwards d unread, so what a page puts there every login that can connect to the database may hear, " +
			"only while a server has lost NATS, and about 25 seconds after; " +
			"docs' TestALoginHearsNoTypedTextAndNoSessionTitle listens to it",
	},

	"dispatch_server_deregistered": {sends: []string{"{r.ID}"}, form: randomID, why: "only a test build sends it"},
	"dispatch_test_hook_acks":      {sends: []string{"{string(payload)}"}, form: anything, why: "only a test build sends it"},
	"dispatch_test_hooks":          {sends: []string{"{part}"}, form: anything, why: "only a test build sends it"},
}

var listenedOnly = map[string]string{
	"dispatch_test_block_index": "only a test build listens on it",
}

func faultsOf(calls []call, constants []string) []string {
	var faults []string
	notified := map[string]bool{}
	for _, sent := range calls {
		if sent.channel == "channel" && sent.payload == "" {
			continue
		}
		held, listed := entries[sent.channel]
		switch {
		case !listed:
			faults = append(faults, fmt.Sprintf("%s, a channel with no entry: say in entries what its message may carry, and why every login that can connect to the database may hear it", sent))
		case sent.payload != "" && !slices.Contains(held.sends, sent.payload):
			faults = append(faults, fmt.Sprintf("%s, and its entry allows %q", sent, held.sends))
		}
		notified[sent.channel] = true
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
		if _, listed := entries[channel]; !listed && listenedOnly[channel] == "" {
			faults = append(faults, "a constant names the channel "+channel+", which has no entry")
		}
	}
	for _, channel := range slices.Sorted(maps.Keys(listenedOnly)) {
		if !slices.Contains(constants, channel) {
			faults = append(faults, "no constant names "+channel+": take it out of listenedOnly")
		}
	}
	slices.Sort(faults)
	return slices.Compact(faults)
}

func serverSources(t *testing.T) map[string][]byte {
	t.Helper()
	const root = "../../../../.."
	files := map[string][]byte{}
	if err := filepath.WalkDir(root+"/packages/envoy", func(at string, found fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if found.IsDir() {
			if name == "packages/envoy/internal/cipher" || strings.HasSuffix(path.Base(name), "test") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		files[name], err = os.ReadFile(at)
		return err
	}); err != nil {
		t.Fatalf("read the server's sources: %v", err)
	}
	return files
}

func sourceCalls(t *testing.T, files map[string][]byte) (calls []call, constants []string) {
	t.Helper()
	read := readSources(files)
	calls, err := read.calls()
	if err != nil {
		t.Fatalf("read the server's calls of pg_notify: %v", err)
	}
	return calls, read.channelConstants()
}

func databaseCalls(t *testing.T, database *store.Store) []call {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `select p.oid::regprocedure::text, p.prosrc from pg_proc p
		where p.prosrc ~ 'pg_notify' and p.pronamespace <> 'pg_catalog'::regnamespace`)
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
	files := serverSources(t)
	fromSource, constants := sourceCalls(t, files)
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
		{"a project's key in a state's announcement", "legion/store.go", "pg_notify($8, id::text)", "pg_notify($8, $1)",
			"legion/store.go sends {project} on dispatch_legion_state"},
		{"a repository's name in the window's wake", "delivery/window_mergeable.go", "`select pg_notify($1, '')`, mergewindow.MergeWindowChannel", "`select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, target.repo",
			"delivery/window_mergeable.go sends {target.repo} on dispatch_merge_window"},
		{"a person's login in a hold's release", "duty/hold.go", "split_part(name, ':', 1)) from released", "name) from released",
			"duty/hold.go sends name on dispatch_duty_holds"},
		{"a new channel", "legion/store.go", `"dispatch_legion_settings"`, `"dispatch_planted"`,
			"legion/store.go sends nothing on dispatch_planted, a channel with no entry"},
	} {
		planted := maps.Clone(files)
		name := "packages/envoy/internal/dispatch/" + plant.file
		planted[name] = []byte(strings.Replace(string(files[name]), plant.old, plant.new, 1))
		if string(planted[name]) == string(files[name]) {
			t.Errorf("control: %s: %s does not hold %q", plant.name, name, plant.old)
			continue
		}
		calls, constants := sourceCalls(t, planted)
		faults := faultsOf(slices.Concat(calls, fromDatabase), constants)
		if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, plant.fault) }) {
			t.Errorf("control: with %s the faults are %q, want one with %q", plant.name, faults, plant.fault)
		}
	}

	if _, err := database.Pool.Exec(testwait.Context(t), `create function planted_notify() returns trigger language plpgsql as
		$$ begin perform pg_notify('dispatch_events', new.issue_key); return null; end $$`); err != nil {
		t.Fatalf("plant a function that sends a key: %v", err)
	}
	faults := faultsOf(slices.Concat(fromSource, databaseCalls(t, database)), constants)
	if len(faults) != 1 || !strings.Contains(faults[0], "planted_notify() sends new.issue_key on dispatch_events") {
		t.Errorf("control: with a function that sends an issue's key the faults are %q, want that one", faults)
	}
}
