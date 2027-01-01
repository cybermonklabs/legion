//go:build testhooks

package store

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	eventByPerson   = `'{"kind":"user","id":"carol"}'::jsonb`
	eventBySession  = `jsonb_build_object('kind', 'session', 'id', k.key)`
	eventOfItem     = `jsonb_build_object('id', k.key)`
	eventOfDocument = `jsonb_build_object('artifact', jsonb_build_object('id', k.key))`
)

type eventKeyFamily struct {
	function, arguments, index    string
	kind, actor, payload          string
	call                          string
	parameters                    []string
	searched, unserved, condition string
}

func (family eventKeyFamily) named() string {
	return "public." + family.function + "(" + family.arguments + ")"
}

// searchOf tells the families apart: a function that searches two indexes has one for each.
func (family eventKeyFamily) searchOf() string { return family.function + " " + family.index }

func (family eventKeyFamily) of(keys string) string {
	if strings.Contains(family.call, "k.key") {
		return "unnest(" + keys + ") k(key) cross join lateral public." + family.function + "(" + family.call + ") found"
	}
	return "public." + family.function + "(" + strings.ReplaceAll(family.call, "KEYS", keys) + ") found"
}

var eventKeyFamilies = []eventKeyFamily{
	{"dispatch_ask_event_keys", "text[]", "events_ask_payload_id",
		"ask.edited", eventByPerson, eventOfItem, "KEYS", []string{"ask_ids"},
		"t.payload->>'id' =", "(t.payload->>'id') || '' =", "'id'::text) ="},
	{"dispatch_ask_state_event_keys", "text[]", "events_ask_state",
		"ask.handed_back", eventByPerson, eventOfItem, "KEYS", []string{"ask_ids"},
		"t.payload->>'id' =", "(t.payload->>'id') || '' =", "'id'::text) ="},
	{"dispatch_ask_follower_event_keys", "text[]", "events_ask_follower",
		"ask.follower_added", eventByPerson, `jsonb_build_object('ask_id', k.key)`, "KEYS", []string{"ask_ids"},
		"t.payload->>'ask_id' =", "(t.payload->>'ask_id') || '' =", "'ask_id'::text) ="},
	{"dispatch_approval_document_event_keys", "text[]", "events_approval_documents",
		"ask.asked_of", eventByPerson,
		`jsonb_build_object('approval', jsonb_build_object('documents', jsonb_build_array(jsonb_build_object('artifact_id', k.key))))`,
		"KEYS", []string{"document_ids"},
		"'$.approval.artifact_id')) ?|", "'$.approval.artifact_id') || '[]'::jsonb) ?|", "?|"},
	{"dispatch_comment_created_event_keys", "text[]", "events_comment_created_id",
		"comment.created", eventByPerson, eventOfItem, "KEYS", []string{"comment_ids"},
		"t.payload->>'id' =", "(t.payload->>'id') || '' =", "'id'::text) ="},
	{"dispatch_comment_state_event_keys", "text[]", "events_comment_state",
		"comment.answered", eventByPerson, eventOfItem, "KEYS", []string{"comment_ids"},
		"t.payload->>'id' =", "(t.payload->>'id') || '' =", "'id'::text) ="},
	{"dispatch_comment_receipt_event_keys", "text[]", "events_comment_receipts",
		"comment.delivery", eventByPerson, `jsonb_build_object('comment_id', k.key)`, "KEYS", []string{"comment_ids"},
		"t.payload->>'comment_id' =", "(t.payload->>'comment_id') || '' =", "'comment_id'::text) ="},
	{"dispatch_comment_receipt_event_keys", "text[]", "events_comment_takes",
		"comment.withdrawn", eventByPerson, `jsonb_build_object('comment_id', k.key)`, "KEYS", []string{"comment_ids"},
		"t.payload->>'comment_id' =", "(t.payload->>'comment_id') || '' =", "'comment_id'::text) ="},
	{"dispatch_message_state_event_keys", "text[]", "events_message_state",
		"message.edited", eventByPerson, eventOfItem, "KEYS", []string{"message_ids"},
		"t.payload->>'id' =", "(t.payload->>'id') || '' =", "'id'::text) ="},
	{"dispatch_message_copy_event_keys", "text[]", "events_message_copy",
		"message.delivery", eventByPerson, `jsonb_build_object('message_id', k.key)`, "KEYS", []string{"message_ids"},
		"coalesce(t.payload->>'message_id', t.payload->>'id') =", "coalesce(t.payload->>'message_id', t.payload->>'id') || '' =", "'id'::text)) ="},
	{"dispatch_artifact_version_event_keys", "text[], text[]", "events_artifact_version_number",
		"artifact.version", eventByPerson, `jsonb_build_object('artifact_id', k.key, 'version', jsonb_build_object('number', 3))`,
		"KEYS, array_fill('3'::text, array[cardinality(KEYS)])", []string{"artifact_ids", "version_numbers"},
		"t.payload->>'artifact_id' =", "(t.payload->>'artifact_id') || '' =", "'artifact_id'::text) ="},
	{"dispatch_artifact_renamed_event_keys", "text[]", "events_artifact_renamed",
		"artifact.renamed", eventByPerson, eventOfDocument, "KEYS", []string{"artifact_ids"},
		"t.payload->'artifact'->>'id' =", "(t.payload->'artifact'->>'id') || '' =", "'id'::text) ="},
	{"dispatch_artifact_deleted_event_keys", "text[]", "events_artifact_deleted",
		"artifact.restored", eventByPerson, eventOfDocument, "KEYS", []string{"artifact_ids"},
		"t.payload->'artifact'->>'id' =", "(t.payload->'artifact'->>'id') || '' =", "'id'::text) ="},
	{"dispatch_issue_parent_event_keys", "text[], timestamptz", "events_issue_parent",
		"issue.updated", eventByPerson, `jsonb_build_object('parent', k.key)`, "KEYS, 'infinity'", []string{"parent_keys", "through"},
		"t.payload->>'parent' =", "(t.payload->>'parent') || '' =", "'parent'::text) ="},
	{"dispatch_issue_blocker_event_keys", "text, timestamptz", "events_issue_blocked_by",
		"issue.closed", eventByPerson, `jsonb_build_object('blocked_by', jsonb_build_array(k.key))`,
		"k.key, 'infinity'", []string{"blocker_key", "through"},
		"t.payload->'blocked_by' @>", "((t.payload->'blocked_by') || '[]'::jsonb) @>", "'blocked_by'::text) @>"},
	{"dispatch_session_last_event_keys", "text[]", "events_session_actor_created_at_idx",
		"artifact.created", eventBySession, `'{}'::jsonb`, "KEYS", []string{"session_ids"},
		"t.actor->>'id' =", "(t.actor->>'id') || '' =", "'id'::text) ="},
	{"dispatch_session_failed_delivery_event_keys", "text, timestamptz, timestamptz", "events_session_failed_message_deliveries",
		"message.delivery", eventBySession, `'{"state":"failed"}'::jsonb`,
		"k.key, '-infinity', 'infinity'", []string{"session_id", "since", "through"},
		"t.actor->>'id' =", "(t.actor->>'id') || '' =", "'id'::text) ="},
	{"dispatch_session_failed_delivery_event_keys", "text, timestamptz, timestamptz", "events_session_failed_comment_deliveries",
		"comment.delivery", eventBySession, `'{"state":"failed"}'::jsonb`,
		"k.key, '-infinity', 'infinity'", []string{"session_id", "since", "through"},
		"t.actor->>'id' =", "(t.actor->>'id') || '' =", "'id'::text) ="},
	{"dispatch_session_write_event_keys", "text, text, bigint, integer", "events_issue_session_writes",
		"ask.opened", eventBySession, `'{}'::jsonb`,
		"'KEYCASE-1', k.key, 0, 100", []string{"written_on", "session_id", "after_id", "most"},
		"t.actor->>'id' =", "(t.actor->>'id') || '' =", "'id'::text) ="},
	{"dispatch_person_words_event_keys", "text, timestamptz, timestamptz", "events_person_words_destinations",
		"message.answered", eventByPerson, `'{}'::jsonb`,
		"k.key, '-infinity', 'infinity'", []string{"topic", "since", "through"},
		"t.published_destinations @>", "(t.published_destinations || '{}'::text[]) @>", "published_destinations @>"},
	{"dispatch_person_words_form_event_keys", "text[], timestamptz, timestamptz", "events_person_words_destinations",
		"comment.created", eventByPerson, `'{}'::jsonb`,
		"KEYS, '-infinity', 'infinity'", []string{"forms", "since", "through"},
		"t.published_destinations &&", "(t.published_destinations || '{}'::text[]) &&", "published_destinations &&"},
}

func eventKeyFamilyOf(t *testing.T, function string) eventKeyFamily {
	t.Helper()
	index := slices.IndexFunc(eventKeyFamilies, func(family eventKeyFamily) bool { return family.function == function })
	if index < 0 {
		t.Fatalf("no family of %s", function)
	}
	return eventKeyFamilies[index]
}

const (
	eventSeenByAll = "subject_project = 'SEEDA', target_project_keys = '{}', target_owner_required = false, target_parties = '{}', actor = actor || '{\"project\":\"SEEDA\"}'"
	eventHidden    = "subject_project = 'SEEDB', target_project_keys = '{}', target_owner_required = false, target_parties = '{}', actor = actor || '{\"project\":\"SEEDB\"}'"
)

// eventProtections gives each event a writer whom every reader of the event sees, so that its policy alone decides.
var eventProtections = []struct{ label, columns string }{
	{"copied", "subject_project = 'SEEDA', target_project_keys = '{SEEDB}', target_owner_required = false, target_parties = '{}'"},
	{"hidden", eventHidden},
	{"open", eventSeenByAll},
	{"owned", "owner = 'person:carol', parties = '{person:carol}', target_project_keys = '{}', target_owner_required = false, target_parties = '{}', actor = actor || '{\"owner\":\"carol\"}'"},
	{"unfilled", "subject_project = null"},
}

func (family eventKeyFamily) write(t *testing.T, database *Store, keys []string, columns string) []int64 {
	t.Helper()
	var ids []int64
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "alter table public.events disable trigger user"); err != nil {
			return err
		}
		rows, err := tx.Query(t.Context(), `insert into public.events (issue_key, seq, type, actor, payload, notify, published_destinations)
			select 'KEYCASE-1', (select coalesce(max(seq), 0) from public.events where issue_key = 'KEYCASE-1') + k.n, $1::text,
				`+family.actor+`, `+family.payload+`, false, array[k.key]
			from unnest($2::text[]) with ordinality k(key, n) order by k.n returning id`, family.kind, keys)
		if err != nil {
			return err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), "update public.events set "+columns+" where id = any($1)", ids); err != nil {
			return err
		}
		_, err = tx.Exec(t.Context(), "alter table public.events enable trigger user")
		return err
	}); err != nil {
		t.Fatalf("write the events of %s: %v", family.function, err)
	}
	return ids
}

func readEventIDs(t *testing.T, tx pgx.Tx, from string) []int64 {
	t.Helper()
	rows, err := tx.Query(t.Context(), "select found.id from "+from+" order by found.id")
	if err != nil {
		t.Fatalf("read the event ids of %s: %v", from, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the event ids of %s: %v", from, err)
	}
	return ids
}

func TestAnEventKeyFunctionGivesTheIDsItsPolicyAdmits(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	labels := make([]string, len(eventProtections))
	for index, protection := range eventProtections {
		labels[index] = protection.label
	}
	written := map[string]map[int64]string{}
	familyKeys := map[string]string{}
	for _, family := range eventKeyFamilies {
		written[family.searchOf()] = map[int64]string{}
		keys := make([]string, len(eventProtections))
		for index, protection := range eventProtections {
			key := family.searchOf() + ":" + protection.label
			keys[index] = key
			written[family.searchOf()][family.write(t, database, []string{key}, protection.columns)[0]] = protection.label
		}
		familyKeys[family.searchOf()] = "array['" + strings.Join(keys, "', '") + "', 'nothing names this']::text[]"
	}
	outsider := Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}
	for _, reader := range []struct {
		name    string
		viewer  Viewer
		asOwner bool
		want    []string
	}{
		{"a full member of the private project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, false, []string{"copied", "hidden", "open", "owned", "unfilled"}},
		{"a full member outside it", outsider, false, []string{"open", "owned", "unfilled"}},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, false, []string{"open"}},
		{"a limited member who is a party of a row with no project", Viewer{Sees: []string{"SEEDA"}, Person: "carol"}, false, []string{"open", "owned"}},
		{"a session of the private project", Viewer{Sees: []string{"SEEDB"}, Session: "event-key-session"}, false, []string{"hidden"}},
		{"no viewer", Viewer{}, false, []string{}},
		{"the owner's work inside a request with a viewer", outsider, true, labels},
		{"the owner's work with no viewer", Viewer{}, true, labels},
	} {
		for _, family := range eventKeyFamilies {
			t.Run(reader.name+"/"+family.searchOf(), func(t *testing.T) {
				readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
					if reader.asOwner {
						if _, err := tx.Exec(t.Context(), switchToOwnerSQL); err != nil {
							t.Fatal(err)
						}
					}
					got := []string{}
					for _, id := range readEventIDs(t, tx, family.of(familyKeys[family.searchOf()])) {
						if label, own := written[family.searchOf()][id]; own {
							got = append(got, label)
						}
					}
					slices.Sort(got)
					if !slices.Equal(got, reader.want) {
						t.Errorf("%s gives the events %v, want %v", family.function, got, reader.want)
					}
					if stray := readEventIDs(t, tx, family.of("array['not-a-uuid']::text[]")); len(stray) != 0 {
						t.Errorf("%s gives %v for a name that no event holds, want nothing", family.function, stray)
					}
				})
			})
		}
	}
}

func TestOnlyARequestAndTheOwnerRunTheEventKeyFunctions(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, family := range eventKeyFamilies {
		var definer, stable, parallel, public, limited, request bool
		var result string
		var grantees, settings []string
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef, p.provolatile = 's', p.proparallel = 's', p.proconfig,
			has_function_privilege('public'::name, p.oid, 'EXECUTE'), has_function_privilege($2::name, p.oid, 'EXECUTE'),
			has_function_privilege($3::name, p.oid, 'EXECUTE'), pg_get_function_result(p.oid),
			array(select distinct granted.grantee::regrole::text from aclexplode(p.proacl) granted where granted.grantee <> p.proowner order by 1)
			from pg_catalog.pg_proc p where p.oid = ($1::text)::regprocedure`, family.named(), LimitedReaderRole, RequestRole).
			Scan(&definer, &stable, &parallel, &settings, &public, &limited, &request, &result, &grantees); err != nil {
			t.Fatalf("%s: %v", family.function, err)
		}
		pinned := []string{"search_path=pg_catalog, public, pg_temp"}
		if strings.HasPrefix(family.arguments, "text[]") {
			pinned = append(pinned, "plan_cache_mode=force_generic_plan")
		}
		if !slices.Equal(settings, pinned) {
			t.Errorf("%s runs with %v, want %v", family.function, settings, pinned)
		}
		if !definer || !stable || !parallel || public || limited || !request || !slices.Equal(grantees, []string{RequestRole, OpenRole}) {
			t.Errorf("%s: owner-run %t, stable %t, parallel safe %t, PUBLIC %t, read login %t, request %t, granted to %v; want true, true, true, false, false, true and the two request roles alone",
				family.function, definer, stable, parallel, public, limited, request, grantees)
		}
		if want := "TABLE(id bigint)"; result != want {
			t.Errorf("%s returns %s, want %s", family.function, result, want)
		}
	}
}

func (family eventKeyFamily) body(t *testing.T, q Queryer) string {
	t.Helper()
	var body string
	if err := q.QueryRow(t.Context(), `select prosrc from pg_catalog.pg_proc where oid = ($1::text)::regprocedure`, family.named()).Scan(&body); err != nil {
		t.Fatalf("read the body of %s: %v", family.function, err)
	}
	return body
}

func (family eventKeyFamily) prepared(body string) string {
	for index, parameter := range family.parameters {
		body = regexp.MustCompile(`\b`+parameter+`\b`).ReplaceAllString(body, "$$"+strconv.Itoa(index+1))
	}
	return body
}

func TestTheSessionWritesFunctionStopsAtItsCap(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	writes := eventKeyFamilyOf(t, "dispatch_session_write_event_keys")
	writes.write(t, database, slices.Repeat([]string{"worker"}, 1000), eventSeenByAll)
	changeRow(t, database, "analyze public.events")
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	const most = 100
	plan := explaintest.AnalyzedGenericPlan(t, t.Context(), connection, "session_writes", writes.prepared(writes.body(t, database.Pool)),
		strings.Split(writes.arguments, ", "), []string{"'KEYCASE-1'", "'worker'", "0", strconv.Itoa(most)}, "set local enable_seqscan = off")
	var rows float64
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation == "events" {
			rows += read.RowsRead
		}
	}
	if rows != most {
		t.Errorf("the function reads %.0f of the session's 1000 writes for its newest %d, want those alone:\n%s", rows, most, plan)
	}
}

func TestEachEventKeyFunctionSearchesItsIndexUnderAGenericPlan(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	others := make([]string, 200)
	for index := range others {
		others[index] = "other-" + strconv.Itoa(index)
	}
	for _, family := range eventKeyFamilies {
		family.write(t, database, others, eventSeenByAll)
	}
	changeRow(t, database, "analyze public.events")
	for _, family := range eventKeyFamilies {
		t.Run(family.searchOf(), func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			exec := func(statement string) {
				t.Helper()
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			exec("set local plan_cache_mode = force_generic_plan")
			exec("set local enable_seqscan = off")
			var rivals []string
			if err := tx.QueryRow(t.Context(), `select array_agg(c.oid::regclass::text) from pg_catalog.pg_index i
				join pg_catalog.pg_class c on c.oid = i.indexrelid
				where i.indrelid = 'public.events'::regclass and not i.indisunique and c.relname <> $1`, family.index).Scan(&rivals); err != nil {
				t.Fatal(err)
			}
			exec("drop index " + strings.Join(rivals, ", "))
			body := family.body(t, tx)
			control := strings.ReplaceAll(body, family.searched, family.unserved)
			if control == body {
				t.Fatalf("%s does not compare %s, so the control changes nothing:\n%s", family.function, family.searched, body)
			}
			timeInIndex := slices.Contains(family.parameters, "since") && !strings.Contains(body, "found.created_at >= since")
			searches := func(name, body string) (bool, []byte) {
				t.Helper()
				exec("prepare " + name + "(" + family.arguments + ") as " + family.prepared(body))
				var raw []byte
				values := strings.TrimSuffix(strings.Repeat("null, ", len(family.parameters)), ", ")
				if err := tx.QueryRow(t.Context(), "explain (format json) execute "+name+"("+values+")").Scan(&raw); err != nil {
					t.Fatalf("explain the body of %s: %v", family.function, err)
				}
				exec("deallocate " + name)
				return slices.ContainsFunc(explaintest.IndexScans(t, explaintest.OnePlan(t, raw)), func(scan explaintest.IndexScan) bool {
					return scan.Index == family.index && strings.Contains(scan.Cond, family.condition) &&
						(!timeInIndex || strings.Contains(scan.Cond, "created_at >=") && strings.Contains(scan.Cond, "created_at <="))
				}), raw
			}
			if searched, raw := searches("event_keys_body", body); !searched {
				t.Errorf("%s searches %s under no condition on %s:\n%s", family.function, family.index, family.condition, raw)
			}
			if searched, raw := searches("event_keys_control", control); searched {
				t.Errorf("the control, whose condition no index serves, searches %s:\n%s", family.index, raw)
			}
		})
	}
}

func eventRowsRead(t *testing.T, raw []byte) (rows, calls float64) {
	t.Helper()
	plan := explaintest.OnePlan(t, raw)
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation == "events" {
			rows += read.RowsRead
		}
	}
	for _, node := range explaintest.Nodes(t, plan) {
		if strings.HasSuffix(node.FunctionName, "_event_keys") {
			calls += node.Loops
		}
	}
	return rows, calls
}

func TestAPageReadsItsEventsOnceByTheirIDs(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	asks := eventKeyFamilyOf(t, "dispatch_ask_event_keys")
	const asked, others = 20, 4000
	page, noise := make([]string, asked), make([]string, others)
	for index := range page {
		page[index] = "asked-" + strconv.Itoa(index+1)
	}
	for index := range noise {
		noise[index] = "other-" + strconv.Itoa(index+1)
	}
	asks.write(t, database, page, eventSeenByAll)
	asks.write(t, database, noise, eventSeenByAll)
	changeRow(t, database, "analyze public.events")
	readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), "set local enable_seqscan = off"); err != nil {
			t.Fatal(err)
		}
		explain := func(statement string) []byte {
			t.Helper()
			var raw []byte
			if err := tx.QueryRow(t.Context(), "explain (analyze, buffers, format json) "+statement).Scan(&raw); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
			return raw
		}
		ids := fmt.Sprintf(`select 'asked-' || n as id from generate_series(1, %d) n`, asked)
		once := explain(`with edits as materialized (
				select e.id, e.payload from events e
				where e.id = any(array(select found.id from public.dispatch_ask_event_keys(array(` + ids + `)) found))
			)
			select distinct on (payload->>'id') id from edits order by payload->>'id', id desc`)
		if rows, calls := eventRowsRead(t, once); rows != asked || calls != 1 {
			t.Errorf("the page reads %.0f events in %.0f calls of the function, want %d in 1:\n%s", rows, calls, asked, once)
		}
		lateral := explain(`select k.id, newest.id from (` + ids + `) k cross join lateral (
				select e.id from events e
				where e.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited') and e.type = 'ask.edited'
				  and e.payload->>'id' = k.id
				order by e.id desc limit 1
			) newest`)
		if rows, _ := eventRowsRead(t, lateral); rows < asked*others {
			t.Errorf("the control, a read by the payload's id for each ask, reads %.0f events, want at least %d", rows, asked*others)
		}
	})
}

func TestTheLastEventOfASessionIsTheNewestTheReaderMaySee(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	sessions := eventKeyFamilyOf(t, "dispatch_session_last_event_keys")
	oldest := sessions.write(t, database, []string{"worker", "idle"}, eventSeenByAll+", created_at = '2026-12-01T10:00:00Z'")
	newest := sessions.write(t, database, []string{"worker"}, eventSeenByAll+", created_at = '2026-12-01T12:00:00Z'")
	sessions.write(t, database, []string{"worker"}, eventSeenByAll+", created_at = '2026-12-01T11:00:00Z'")
	hidden := sessions.write(t, database, []string{"worker", "secret"}, eventHidden+", created_at = '2026-12-01T13:00:00Z'")
	for _, reader := range []struct {
		name   string
		viewer Viewer
		want   []int64
	}{
		{"a full member outside the private project", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, []int64{oldest[1], newest[0]}},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, []int64{oldest[1], newest[0]}},
		{"a member of it", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, []int64{oldest[1], hidden[0], hidden[1]}},
	} {
		readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
			got := readEventIDs(t, tx, sessions.of("array['worker', 'idle', 'secret', 'unknown', 'worker']::text[]"))
			if !slices.Equal(got, reader.want) {
				t.Errorf("%s: the sessions' last events are %v, want %v", reader.name, got, reader.want)
			}
		})
	}
}

func TestTheVersionEventsAreThoseOfThePairsAsked(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	version := func(number int) eventKeyFamily {
		family := eventKeyFamilyOf(t, "dispatch_artifact_version_event_keys")
		family.payload = `jsonb_build_object('artifact_id', k.key, 'version', jsonb_build_object('number', ` + strconv.Itoa(number) + `))`
		return family
	}
	first := version(1).write(t, database, []string{"plan", "spec"}, eventSeenByAll)
	second := version(2).write(t, database, []string{"plan", "spec"}, eventSeenByAll)
	readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, func(tx pgx.Tx) {
		got := readEventIDs(t, tx, "public.dispatch_artifact_version_event_keys(array['plan', 'spec', 'plan', null], array['1', '2', '1', '1']) found")
		if want := []int64{first[0], second[1]}; !slices.Equal(got, want) {
			t.Errorf("the events of plan's version 1 and spec's version 2 are %v, want %v", got, want)
		}
	})
}

func TestTheSessionWritesAreCappedAfterThePolicyAndTheCommentsLeftOut(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
	comments := func(body string) eventKeyFamily {
		family := eventKeyFamilyOf(t, "dispatch_session_write_event_keys")
		family.kind, family.payload = "comment.created", `jsonb_build_object('body', '`+strings.ReplaceAll(body, "'", "''")+`')`
		return family
	}
	kept := comments("A finding").write(t, database, []string{"worker", "worker", "worker"}, eventSeenByAll)
	comments("Accepted for the merge train: sjawhar/legion#12 at "+strings.Repeat("a1", 20)+"\nThe record's text").write(t, database, []string{"worker", "worker"}, eventSeenByAll)
	comments("A secret").write(t, database, []string{"worker", "worker"}, eventHidden)
	comments("Of another session").write(t, database, []string{"other"}, eventSeenByAll)
	readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, func(tx pgx.Tx) {
		for _, read := range []struct {
			after int64
			most  int
			want  []int64
		}{
			{0, 2, kept[1:]},
			{0, 100, kept},
			{kept[1], 100, kept[2:]},
		} {
			got := readEventIDs(t, tx, fmt.Sprintf(
				"public.dispatch_session_write_event_keys('KEYCASE-1', 'worker', %d, %d) found", read.after, read.most))
			if !slices.Equal(got, read.want) {
				t.Errorf("the newest %d writes after event %d are %v, want %v", read.most, read.after, got, read.want)
			}
		}
	})
}

func TestTheFunctionsWithATimeBoundFindNothingAfterIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	for _, bounded := range []struct{ function, call string }{
		{"dispatch_issue_parent_event_keys", "KEYS, '2026-12-01T10:00:00Z'"},
		{"dispatch_issue_blocker_event_keys", "k.key, '2026-12-01T10:00:00Z'"},
		{"dispatch_session_failed_delivery_event_keys", "k.key, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z'"},
		{"dispatch_person_words_event_keys", "k.key, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z'"},
		{"dispatch_person_words_form_event_keys", "KEYS, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z'"},
	} {
		family := eventKeyFamilyOf(t, bounded.function)
		family.call = bounded.call
		key := []string{family.function}
		at := family.write(t, database, key, eventSeenByAll+", created_at = '2026-12-01T10:00:00Z'")
		family.write(t, database, key, eventSeenByAll+", created_at = '2026-12-01T10:00:00.000001Z'")
		readAsTextSearcher(t, database, Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, func(tx pgx.Tx) {
			if got := readEventIDs(t, tx, family.of("array['"+family.function+"']::text[]")); !slices.Equal(got, at) {
				t.Errorf("%s gives %v through the time of the event %v, want it alone", family.function, got, at)
			}
		})
	}
}

func TestEventKeyMigrationMatchesItsGenerator(t *testing.T) {
	up, err := RowSecurityEventKeySQL(beforeDirectPosts(RowSecurityClasses))
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, "migrations/20261229080517_event_keys.up.sql", up)
	matchContentMigration(t, "migrations/20261229080517_event_keys.down.sql", RowSecurityEventKeyDownSQL())
}
