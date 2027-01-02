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

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var contentStampedAlone = []string{
	"doc_updates", "document_block_versions", "embedding_window_states", "embeddings", "events", "search_items", "write_suggestions",
}

// TestARowWrittenBeforeItsTableIsStampedEndsWithTheLastKeys: production wrote rows into the tables of contentStampedAlone
// while these had no stamp yet and the tables that take keys from them had theirs. A change of a parent passes such a row
// by, and the key fill comes after the last migration.
func TestARowWrittenBeforeItsTableIsStampedEndsWithTheLastKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var followers []string
	for name, table := range RowSecurityClasses {
		if !slices.Contains(contentStampedAlone, name) && slices.ContainsFunc(table.edges(), func(edge RowSecurityParent) bool { return slices.Contains(contentStampedAlone, edge.Table) }) {
			followers = append(followers, name)
		}
	}
	slices.Sort(followers)
	if want := []string{"outbox_role_copy_expiries", "project_access_changes", "word_questions"}; !slices.Equal(followers, want) {
		t.Fatalf("the tables that take keys from %v are %v, want %v: write a row of each new one below", contentStampedAlone, followers, want)
	}
	tables := slices.Concat(contentStampedAlone, followers)
	facts.LoadHandWrittenRows(t, database.Pool)
	stamps := func(turn string) {
		for _, name := range contentStampedAlone {
			changeRow(t, database, "alter table "+name+" "+turn+" trigger zz_row_security_stamp")
		}
	}
	stamps("disable")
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
			t.Errorf("every row of %s has its keys, so the fill has nothing to do", name)
		}
	}
	stamps("enable")
	fillRowSecurityKeys(t, database)
	requireRowSecurityExpectedKeys(t, database, tables)
	contentWant(t, database, `select string_agg(coalesce(subject_project, array_to_string(target_project_keys, ',')), ' ' order by seq) from events where seq in (900001, 900002)`, "SEEDB *")
	contentWant(t, database, `select concat_ws(' ', c.project_key, x.project_key, w.subject_project) from events e join project_access_changes c on c.event_id = e.id
		join outbox_role_copy_expiries x on x.event_id = e.id join word_questions w on w.event_id = e.id where e.seq = 900001`, "SEEDB SEEDB SEEDB")
}

// firstOfRequestRoles begins the migrations that put requests under row policies.
const firstOfRequestRoles = "20261225163000"

// writtenAgain names what a later migration writes again, with the reason why its first form stands until then.
var writtenAgain = map[string]string{
	"function asks_row_security_propagate":                           "the first one passes a question's keys on to answer_agreements, and the later one stands in the file that renames that table to agreements",
	"function artifact_versions_search":                              "in the release that made it every save makes the words of its version, and the later one leaves them to builders, which make the same words",
	"function document_version_words_may_wait":                       "the first one also reads every version after the two-hundredth that waits, and no row keeps what it answered",
	"function artifacts_row_security_propagate":                      "the first one knows doc_room_state without its key columns, and would refuse every change of a document's keys if it wrote them",
	"function comment_side_table_watermark":                          "the release that made it answers for a table without error_author, which a later release adds",
	"function delivery_runs_changed":                                 "the later one only also passes over jobs_final_attempt_verified, which its own file adds in the same step, so no row has that column while the first one stands",
	"function append_controller_feed":                                "the first one records no recipients of the event that it writes, and the outbox looks those of such an event up",
	"function event_delivery_truncated":                              "the first one also moves the cursor of event_delivery_rollout, which its release still has, and the later one only leaves that out",
	"function events_controller_feed":                                "the first three write their feeds for the same writes to the same projects: the second only asks first whether a controller can receive one, the third names no strategic priority, and the fourth leaves out a feed that told of a deleted one",
	"function events_controller_feed_lock":                           "the later one only locks fewer projects, and no row keeps a lock",
	"function events_row_security_stamp":                             "the releases before knew no node.changed or no issue.role_failed, and left such an event to the readers of every project, and the events of replies from before a later one get their keys from a step of the key fill",
	"function issue_facts_row_security_stamp":                        "the release that made it stores a name that is no issue without a mark, and a later one marks it",
	"function issue_blocker_deliveries":                              "the later one gives the same answers with the text of the shared merge walk, and the function only reads",
	"function issue_filings_row_security_stamp":                      "the release that made it stores a name that is no issue without a mark, and a later one marks it",
	"function legion_fence_activation":                               "the first one only refuses to register a server of a build that does not check the fence, and no row keeps what it answered",
	"function check_states_owe_project":                              "both mark the same issues, and the later one only searches their links first",
	"function check_results_row_security_propagate":                  "the first one knows check_result_supersessions without its key columns, and would refuse every change of a result's keys if it wrote them",
	"function check_states_owe_merge_basis":                          "the first one owes no issue whose stored task inputs all attest, and each mark that it gives the later one gives too",
	"function user_agent_comment_thread_dismissed_clear":             "the first one does the same while no message is mirrored, the second stands before the bridge mirrors any, the third does the same while no project is private and no member is limited, and the fourth does what the third does, and keeps a time that the release before does not read",
	"function dispatch_viewer_parties":                               "the first one gives fewer names of a reader, and no row keeps what it answered",
	"function dispatch_viewer_projects":                              "the first one gives a reader no mark for the rows of every project, and a row keeps only whether the list holds the project of its writer's session, which the mark never is",
	"function messages_row_security_stamp":                           "the first one names fewer readers of a message to an agent that its writer may not see, and nobody writes one before a project is private or a person is limited",
	"function messages_row_security_propagate":                       "the first one also passes a message's keys on to user_agent_thread_dismissed, which the releases before still read, and the later one only leaves that out",
	"function dispatch_privacy_active":                               "the release that made it keeps its file, and the later form differs only for a value that no check allows yet",
	"function dispatch_session_reader_person":                        "the first one gives a session no reader, and a row that it stamped stays closed to a limited person",
	"function dispatch_session_hidden":                               "no row keeps what the first one answered, and only for a limited member does the later one hide more",
	"function dispatch_role_for_build":                               "the release that made it answers its own servers by the first form",
	"function dispatch_stamp_search_record":                          "the first one leaves a search that read an issue key directly to the readers of every project, and 20270101164657 stamps each such record again; the second one leaves a search with the shape references to them, and no release before 20270102041500 writes one",
	"function refs_grammar_owe_ask_scope":                            "the first one queues a moved question's texts for the releases before alone, and 20270101050002 copies the rows that wait there",
	"function refs_grammar_owe_version":                              "the first one queues the document of a new version for the releases before alone, and 20270101050002 copies the rows that wait there",
	"function search_coverage_artifact_versions_refresh":             "the first one goes on writing the older counts once search upkeep has switched, and nothing reads those from then on",
	"function search_document_text":                                  "the first one leaves part of an ask in the text that search indexes, and a stored item takes the later one when its text is next saved",
	"function owe_workflow_task_readiness":                           "both owe the same rows, and the later one only reads fewer to find them",
	"function session_clause_visible":                                "the first ones take a row that only a migration made for a record of a session, and read the listener's list of its projects, and no row keeps what they answered",
	"function dispatch_session_content_visible":                      "the first one passes a limited member an agent that somebody else signed in with too, and no row keeps what it answered",
	"function session_content_visible":                               "the first ones answer a full member by fewer records, and read the listener's list of a session's projects, and no row keeps what they answered",
	"function workflow_sync_step":                                    "the first one stores a step's row without the projects of its writer, which the fill of the later release adds",
	"trigger workflow_step_node_update on workflow_nodes":            "the first one passes over a change of the writer alone, and the fill of the later release writes each step's row again",
	"view event_delivery":                                            "a view holds no row, and the later one only adds a column after those of the first one",
	"view workflow_review_checks_owed":                               "a view holds no row, so nothing keeps what the first one answered",
	"view workflow_task_issue_lifecycle":                             "a view holds no row, so nothing keeps what the first one answered",
	"trigger zz_row_security_stamp_unfilled on document_blocks":      "the later one only leaves a row without keys to the fill until that begins, and both call one function, so the keys that the first one gave are right",
	"trigger zz_row_security_stamp_unfilled on document_block_texts": "the later one only leaves a row without keys to the fill until that begins, and both call one function, so the keys that the first one gave are right",
	"view graph_edges":                                               "the first one also reads the tables of comments and questions, which another file only later compares with the graph",
	"function ask_guard":                                             "the first one passes over the state, and a later file of the release compares the state of every question",
	"function user_threads_record":                                   "the later one differs only for a row that waits for the time of an answer, and no server of a release before leaves one",
	"function user_threads_item_time":                                "the first one takes the time of an answer from the row, where each server of its release writes it",
	"function asks_search":                                           "the first one reads the answer in the row, and a server that writes it there writes the answer of the facts",
	"function user_threads_ask":                                      "the first one reads the answer in the row, and a server that writes it there writes the answer of the facts",
	"trigger asks_item_blocks_owed on asks":                          "the first one reads the answer in the row, and a server that writes it there writes the answer of the facts",
	"trigger asks_refs_forms_owed_update on asks":                    "the first one reads the answer in the row, and a server that writes it there writes the answer of the facts",
	"trigger asks_search on asks":                                    "the first one reads the answer in the row, and a server that writes it there writes the answer of the facts",
	"trigger asks_search_items_queue on asks":                        "the first one reads the answer in the row, and a server that writes it there writes the answer of the facts",
	"trigger asks_search_term_queue on asks":                         "the first one reads the answer in the row, and a server that writes it there writes the answer of the facts",
	"trigger user_threads_ask on asks":                               "the first one reads the answer in the row, and a server that writes it there writes the answer of the facts",
}

// writtenAgainBy names a file that writes many of them again, with the one reason for all.
var writtenAgainBy = map[string]string{
	"20270102081212_pull_request_commits_left_switch.up.sql":             "the first forms read or write the replaced commits in pull_request_former_heads, which the triggers of this file keep equal to pull_request_item_heads, and no row keeps anything else of them",
	"20270102081213_ci_repair_needs_reads_item_commits.up.sql":           "a view holds no row, so nothing keeps what the first one answered",
	"20261229191607_event_delivery_insert_schedule.up.sql":               "both keep the same rows of an event's delivery, and the later one only skips the reads that an insert does not need",
	"20270101084000_search_records_policies.up.sql":                      "the first form hides from an agent a search that it made for its person, and no row keeps what a policy answered",
	"20261231231143_primary_key_stamp_read.up.sql":                       "each stamp gives the keys that its first form gave, and only reads a parent by its id",
	"20270101160000_going_rows_closed.up.sql":                            "the first forms leave a row of the command bar that nobody can place without second projects, and the key fill walks those tables again",
	"20270101105524_search_text_versions_both_kinds.up.sql":              "the first forms give wrong ends to an id with versions of both kinds alone, and 20270101113000 writes those ends again",
	"20270101125500_insert_pass.up.sql":                                  "the first forms also look at each insert for rows that name the new one, which costs a save time and gives no row other keys",
	"20270101180434_search_records_policies.up.sql":                      "the first forms give an agent the searches of its person without a project filter while a project is private, which the server's rule lists only at the person's own sign-in then, and no row keeps what a policy answered",
	"20270101235057_search_records_policies.up.sql":                      "the first forms hide from a restricted reader its own search without a project filter, whose opened hit the server's rule records, and no row keeps what a policy answered",
	"20270102024831_visibility_switch_linked_wakes.up.sql":               "the first forms give a row no keys of a row policy, and the later ones only add a wake at each switch of a project's visibility",
	"20270101185000_event_delivery_state_only.up.sql":                    "the release before runs with the first forms, which also read and write the old columns of events, and the later ones leave those columns out",
	"20270102065900_user_threads_muted.up.sql":                           "the first forms know no mute, and a row that the release before writes by them keeps muted false, the column's default, which is what that release means",
	"20270102075001_pull_request_claims_from_the_item.up.sql":            "both store the same claims with an item, and the first forms also repeat them in pull_request_heads, in columns that the next file drops",
	"20270101032000_search_term_queue_off.up.sql":                        "the first forms queue the words of a saved item for a count that nothing reads any more, and the later ones queue nothing",
	"20270102043000_graph_writes_share_no_lock.up.sql":                   "the releases before run with the first forms, which take the lock that those releases take, and no row keeps what they answered",
	"20270102050000_marked_writes_share_the_priority_members_key.up.sql": "the releases before run with the first forms, which compute the same rows one commit at a time",
	"20270102031000_architecture_sources_read_without_enabled.up.sql":    "the later forms only no longer read enabled, which is true on every row, so both write the same row",
	"20270102123000_key_fill_leaves_followers_and_frames.up.sql":         "each function passes the same keys on as before, and only leaves out two tables that a later release drops",
}

// writtenForDirectPosts adds what the files of the direct posts write again, by the reason that they share.
func writtenForDirectPosts() map[string]string {
	again := maps.Clone(writtenAgain)
	for reason, objects := range map[string][]string{
		"the first one gives a row the same keys unless it is a direct post or names one, and such a row gets its keys from the steps of direct posts": {
			"function broadcasts_row_security_stamp", "function comment_block_state_row_security_stamp", "function comment_block_texts_row_security_stamp",
			"function comment_blocks_row_security_stamp", "function comment_deliveries_row_security_stamp",
			"function comment_fallback_copies_row_security_stamp", "function comment_mentions_row_security_stamp",
			"function comment_thread_follows_row_security_stamp", "function comments_row_security_stamp", "function delivery_intents_row_security_stamp",
			"function embedding_window_states_row_security_stamp", "function embeddings_row_security_stamp", "function going_events_row_security_stamp",
			"function going_request_posts_row_security_stamp", "function going_request_sources_row_security_stamp",
			"function item_person_mentions_row_security_stamp", "function kept_delivery_expiries_row_security_stamp",
			"function post_body_history_row_security_stamp", "function request_keys_row_security_stamp", "function search_items_row_security_stamp",
			"function search_text_versions_row_security_propagate", "function search_text_versions_row_security_stamp",
			"function search_text_versions_spec_row_security_stamp", "function user_threads_row_security_stamp",
			"function write_suggestions_row_security_stamp", "trigger zz_row_security_stamp on comment_block_state",
			"trigger zz_row_security_stamp on comment_block_texts", "trigger zz_row_security_stamp on comment_blocks",
			"trigger zz_row_security_stamp on comment_deliveries", "trigger zz_row_security_stamp on comment_fallback_copies",
			"trigger zz_row_security_stamp on comment_mentions", "trigger zz_row_security_stamp on comment_thread_follows",
			"trigger zz_row_security_stamp on comments", "trigger zz_row_security_stamp on search_text_versions",
			"trigger zz_row_security_stamp_unfilled on comment_block_state", "trigger zz_row_security_stamp_unfilled on comment_block_texts",
			"trigger zz_row_security_stamp_unfilled on comment_blocks", "trigger zz_row_security_stamp_unfilled on comment_deliveries",
			"trigger zz_row_security_stamp_unfilled on comment_fallback_copies", "trigger zz_row_security_stamp_unfilled on comment_mentions",
			"trigger zz_row_security_stamp_unfilled on comment_thread_follows", "trigger zz_row_security_stamp_unfilled on comments",
			"trigger zz_row_security_stamp_unfilled on search_text_versions",
		},
		"no row keeps what the first one answered": {
			"function dispatch_comment_anchor_keys", "function dispatch_comment_block_anchor_keys", "function dispatch_comment_receipt_event_keys",
			"function dispatch_comment_search_keys", "function dispatch_direct_message_keys", "function dispatch_session_failed_delivery_event_keys",
			"function dispatch_status_comments", "function dispatch_text_version_search_keys",
		},
		"the first one judges the columns that stand then, and the later one also the owner and the further projects that these files add": {
			"policy dispatch_row_security on comment_block_state", "policy dispatch_row_security on comment_block_texts",
			"policy dispatch_row_security on comment_blocks", "policy dispatch_row_security on comment_deliveries",
			"policy dispatch_row_security on comment_fallback_copies", "policy dispatch_row_security on comment_mentions",
			"policy dispatch_row_security on comment_thread_follows", "policy dispatch_row_security on comments",
			"policy dispatch_row_security on search_text_versions",
		},
		"the first one marks a comment as changed when nothing but its later key columns changes": {
			"function comments_watermark",
		},
		"the first ones pass on the project of a comment alone, and no comment before the direct posts has an owner or gives its broadcast a project": {
			"function comments_row_security_propagate",
		},
	} {
		for _, object := range objects {
			again[object] = reason
		}
	}
	return again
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

func writtenIn(text string) []string {
	text = sqlComment.ReplaceAllString(text, "")
	var objects []string
	for kind, pattern := range writtenNames {
		for _, found := range pattern.FindAllStringSubmatch(text, -1) {
			objects = append(objects, kind+" "+strings.Join(found[1:], " on "))
		}
	}
	slices.Sort(objects)
	return slices.Compact(objects)
}

// writtenByMore is each object that more than one of the files writes, with the files.
func writtenByMore(files map[string][]string) map[string][]string {
	written := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		for _, object := range files[name] {
			written[object] = append(written[object], name)
		}
	}
	maps.DeleteFunc(written, func(_ string, names []string) bool { return len(names) < 2 })
	return written
}

// writesOverOlderForms names each file that writes again what the newest baseline holds in a form from before
// firstOfRequestRoles. No server with request roles wrote a row by that form. What such a file writes first has no such excuse.
var writesOverOlderForms = []string{
	"20261227160230_events_issue_last_event_schema.up.sql",
	"20261229080513_content_session_access.up.sql",
	"20261229080701_delivery_relationships.up.sql",
	"20261230050800_ci_status_gap_proof.up.sql",
	"20261230123000_ci_repair_gap_reads.up.sql",
	"20261230200014_comments_search_owned.up.sql",
	"20261230200021_owed_records_mirroring_guard.up.sql",
	"20261230200022_thread_records_mirroring_guard.up.sql",
	"20261230200104_message_bridge.up.sql",
	"20261230225000_embedding_window_restore.up.sql",
	"20261230232000_search_upkeep_switch_functions.up.sql",
	"20261230233511_merge_window_current_lists_owed_moves.up.sql",
	"20261231101500_issues_search_spec_trigger_off.up.sql",
	"20261231124500_moved_ask_thread_owed.up.sql",
	"20261231191500_check_states_owed_ci.up.sql",
	"20261231202300_graph_edges_block_membership.up.sql",
	"20270101010000_pull_request_heads_owe_no_read.up.sql",
	"20270101053000_meaning_vectors_item_vector.up.sql",
	"20270101054037_user_threads_record_no_part.up.sql",
	"20270101070000_ci_repair_looks.up.sql",
	"20270101080200_listed_projects_unused.up.sql",
	"20270101120000_document_version_words.up.sql",
}

// TestNoMigrationWritesAgainWhatAnotherWrote: a server of the release before writes rows between two files of a release,
// and the key fill passes over a row that got its keys by the first form of a stamp.
func TestNoMigrationWritesAgainWhatAnotherWrote(t *testing.T) {
	t.Parallel()
	paths, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	migrations := shippedMigrations(t)
	// A database runs a baseline or the files that it covers, never both. So a baseline is one writer once those files are gone.
	besideItsFiles := func(name string) bool {
		return slices.ContainsFunc(migrations, func(migration pgmigrate.Migration) bool {
			return migration.Name == name && migration.Baseline != nil && slices.ContainsFunc(migration.Baseline.Covers, func(covered pgmigrate.Covered) bool {
				return slices.ContainsFunc(migrations, func(standing pgmigrate.Migration) bool { return standing.Name == covered.Identity.Name })
			})
		})
	}
	files := map[string][]string{}
	for _, at := range paths {
		if name := path.Base(at); name >= firstOfRequestRoles && !besideItsFiles(name) {
			files[name] = writtenIn(heldMigration(t, at))
		}
	}
	again, reasons := writtenByMore(files), writtenForDirectPosts()
	unexplained := func(object string, names []string) bool {
		inBaseline := slices.ContainsFunc(names, func(file string) bool { return strings.HasSuffix(file, "_baseline.up.sql") })
		return reasons[object] == "" && len(slices.DeleteFunc(slices.Clone(names), func(file string) bool {
			return writtenAgainBy[file] != "" || inBaseline && slices.Contains(writesOverOlderForms, file)
		})) > 1
	}
	for _, object := range slices.Sorted(maps.Keys(again)) {
		if unexplained(object, again[object]) {
			t.Errorf("%v write %s: write it once, in its last form, where what it reads exists, or say in writtenAgain why not", again[object], object)
		}
	}
	for object := range reasons {
		if again[object] == nil {
			t.Errorf("only one file writes %s by now, and writtenAgain still names it", object)
		}
	}
	for _, file := range slices.AppendSeq(slices.Clone(writesOverOlderForms), maps.Keys(writtenAgainBy)) {
		if _, there := files[file]; !there {
			t.Errorf("no file %s is there by now, and writtenAgainBy or writesOverOlderForms still names it", file)
		}
	}

	control := writtenByMore(map[string][]string{
		"1.up.sql": writtenIn(`create function public.f() returns int; -- create view public.commented as select 1;
			create policy p on public.a using (true); create policy q on public.b using (false); create trigger g before insert on "public"."a" for each row execute function public.f(); create view public.commented as select 1;`),
		"2.up.sql": writtenIn(`create or replace function f() returns int; create policy "p" on "public"."a" using (false); create policy p on public.b using (true); alter policy q on public.b using (true);
			create or replace trigger g before update on public.a for each row execute function public.f(); -- create view public.commented as select 1;`),
	})
	if got, want := slices.Sorted(maps.Keys(control)), []string{"function f", "policy p on a", "policy q on b", "trigger g on a"}; !slices.Equal(got, want) {
		t.Errorf("control: the reader finds %v written twice, want %v", got, want)
	}
	// The newest baseline writes the one first, and a file of writesOverOlderForms the other.
	for _, object := range []string{"function artifacts_row_security_stamp", "function ci_status_proved_at"} {
		files["99991231235959_again.up.sql"] = writtenIn("create or replace " + object + "() returns trigger language plpgsql as $$ begin return new; end $$;")
		if names := writtenByMore(files)[object]; !unexplained(object, names) {
			t.Errorf("control: one more file that writes the %s passes beside %v", object, names)
		}
	}
}
