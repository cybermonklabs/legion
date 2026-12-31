package main

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const copyDocumentRows = `
insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
values ('@01', 'KEY-1', 'KEY', 'checks', 'Checks', 'file', '{"kind":"user","id":"fixture@example.invalid"}');
insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
select id::uuid, 'KEY-1', 'KEY-1', '@01', 'check-a', 1, '', 'tester', repeat('a', 40), 'pass', '{"kind":"session","id":"fixture-session"}' from unnest(array['@02', '@03']) id;
insert into check_result_supersessions (later_result_id, earlier_result_id, reason, earlier_context, later_context, recorded_by)
values ('@02', '@03', 'Measured again', '{"branch":"{w}/KEY-9","environment":"the small {b} host of {W}, KEY-9"}',
	'{"branch":"{w}/KEY-9","environment":"the large {b} host of {W}"}', '{"kind":"session","id":"fixture-session"}');
insert into check_state_sets (issue_key, repo, head_sha, event_seq, pull_checks) values ('KEY-1', '{w}-labs/{b}', repeat('a', 40), 1,
	'{"event_seq":1,"verification_version":1,"pulls":[{"repository":"{w}-labs/{b}","number":7,"branch":"{w}/KEY-9","checks":["KEY-1#check-a"]}]}');
insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, reason, revision, children)
values ('KEY-1', '@04', 1, '{"kind":"user","id":"fixture@example.invalid"}', 'refused', 'Open', 1,
	'[{"key":"KEY-9","project":"KEY","delivery":{"base":"the {b} work of {W} waits for KEY-9","joins":[{"input":"{w}-labs/{b}#7","pull":"{w}-labs/{b}#8","project":"KEY"}],"unknown_default_branches":["{w}-labs/{b}"]}}]');
insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, plan_cancellation_answers)
values ('plan', '@10', 'plan', 'project', 'live', now(), '{"kind":"session","id":"fixture-session"}', 0,
	'{"2":{"event_id":9001,"event_ids":[9002,9001],"body":{"actor":null,"generation":1,"source":"default","architect_session":"fixture-session","archives":[{"task":"build","repository":"{w}-labs/{b}","commit":"aaaa","tag":"the {b} tag of {W}"}],"cancellations":[{"task":"{w}-task","reason":"the {b} work of {W} is in KEY-9"}],"tasks":[]},"record":{"id":"@10","issue":"KEY-1","version":2,"tasks":[],"attempts":[{"task":"{w}-task","task_key":"default/{w}-task","attempt":"@20","state":"cancelled"}]}}}');
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
values ('plan', '@10', 'part_of', 'issue', 'KEY-1', now(), '{"kind":"session","id":"fixture-session"}', 0);
insert into workflow_plan_cancellation_answers (plan_id, plan_version, request_body, answer, event_id, event_ids)
select id, 2, plan_cancellation_answers->'2'->'body', plan_cancellation_answers->'2'->'record', 9001, '{9002,9001}' from workflow_nodes where id = '@10';
insert into workflow_task_slots (issue_key, task_key, task_id, attempt, archive)
values ('KEY-1', 'default/{w}-task', '{w}-task', '@20', '{"task":"{w}-task","repository":"{w}-labs/{b}","commit":"aaaa","tag":"the {b} tag of {W}, KEY-9"}');
insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
values ('KEY-1', '@20', 'default/{w}-task', '{w}-task', '@20', 'KEY', '@10', 1,
	'{"id":"{w}-task","type":"review","role":"tester","text":"the {b} work of {W}, KEY-9","repository":"{w}-labs/{b}","team_issue":"KEY-9","team_seq":9001,"guidance":{"docs":"the {b} pages of {W}"},"dependency_inputs":[{"issue":"KEY-9","task_key":"default/build","attempt":"@20","repository":"{w}-labs/{b}","evidence":9001}]}');
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement, scope_end, review_comparison) values
	('KEY-1', '@20', 1, '@20', 'task', 0, 1, 'fixture-session', '@21',
	'{"workspace":"worktree","place_key":"@20","repository":"{w}-labs/{b}","pull_request":9001,"revision":"aaaa"}',
	'{"kind":"session","session":"fixture-session","generation":9001,"at":"2026-01-02T03:04:05Z"}',
	'{"repository":"{w}-labs/{b}","repository_id":5,"pull_request":7,"base":"aaaa","head":"bbbb","previous_receipt":"@30","state":"ancestor"}'),
	('KEY-1', '@20', 2, '@20', 'task', 0, 1, 'fixture-session', '@22', null, '{"kind":"attested","at":"2026-01-02T03:04:05Z"}', null);
insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, protected_test_evidence)
values ('@30', 'KEY-1', '@20', 1, 'Report', 'pass', 'aaaa', '{}', '{"repository":"{w}-labs/{b}","number":7,"repository_id":5,"pull_id":6,"merge_commit":"cccc"}',
	'{"Agent":"{w}-agent","Session":"fixture-session","Serial":9001,"Finalization":9001,"CheckRepository":"{w}-labs/{b}","Delivery":{"Repository":"{w}-labs/{b}","Number":7,"Head":"bbbb","Base":"{w}/KEY-9","Merge":"cccc"},"Inputs":[{"Attempt":"@20","Receipt":"@30","Attests":true}]}');
insert into workflow_run_report_acceptances (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
values ('fixture', 'KEY-report', 'digest', 'fixture-session', '@30', convert_to(
	'{"id":"@30","issue":"KEY-1","run":"@20","launch":1,"session":"fixture-session","status":"accepted","summary":"the {b} work of {W}, KEY-9","verdict":"pass","commit":"aaaa","failed_tasks":["{w}-task"],"pull_request":{"repository":"{w}-labs/{b}","number":7}}', 'UTF8'));
insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha, joined_approvals)
values ('KEY-1', '@30', '{w}-labs/{b}', 8, '{w}/KEY-9', 'aaaa', 'bbbb',
	'[{"tree":"dddd","approved_at":"2026-01-02T03:04:05Z","receipts":["@30"],"verification":["@30"],"verification_basis":{"artifact":"@01","branch":"{w}/KEY-9","sequence":9001,"checks":{"{w}-check":"passed"}}}]');
insert into workflow_task_imports (issue_key, import_id, plan_id, contents) values ('KEY-1', '@40', '@10',
	'{"import_id":"@40","team_run":"@20","plan":{"id":"@10","issue":"KEY-1","version":1,"tasks":[{"id":"{w}-task","role":"tester","text":"the {b} work of {W}"}]},"attempts":[{"id":"@20","task":"{w}-task","started_at":"2026-01-02T03:04:05Z","launches":[{"number":1,"session":"fixture-session","agent_key":"{w}-agent"}],"report":{"id":"@30","issue":"KEY-1","session":"fixture-session","status":"accepted","summary":"the {b} work of {W}"}}],"waits":[{"id":"wait-1","attempt":"@20","session":"fixture-session","waiting_on":"the {b} build of {W}","wake_at":"2026-01-02T03:04:05Z","source_event_id":"9001"}],"notices":[{"id":"notice-1","kind":"owner","state":"pending","recipient":"session:fixture-session","session":"fixture-session","source_event_id":"9002","sequence":9001}]}');
insert into workflow_task_import_continuations (issue_key, run_id, contents) values ('KEY-1', '@20',
	'{"import_id":"@40","plan_id":"@10","generation":1,"start":2,"attempt":{"id":"@20","task":"{w}-task","launches":[{"number":2,"session":"fixture-session","agent_key":"{w}-agent"}]}}');`

type copyDocument struct{ table, column, key, row string }

var copyDocuments = []copyDocument{
	{"check_result_supersessions", "earlier_context", "later_result_id", "@02"},
	{"check_result_supersessions", "later_context", "later_result_id", "@02"},
	{"check_state_sets", "pull_checks", "issue_key", "KEY-1"},
	{"issue_close_requests", "children", "issue_key", "KEY-1"},
	{"workflow_nodes", "plan_cancellation_answers", "id", "@10"},
	{"workflow_plan_cancellation_answers", "request_body", "plan_id", "@10"},
	{"workflow_plan_cancellation_answers", "answer", "plan_id", "@10"},
	{"workflow_task_slots", "archive", "issue_key", "KEY-1"},
	{"workflow_task_attempts", "task", "issue_key", "KEY-1"},
	{"workflow_run_launches", "placement", "binding_id", "@21"},
	{"workflow_run_launches", "scope_end", "binding_id", "@21"},
	{"workflow_run_launches", "scope_end", "binding_id", "@22"},
	{"workflow_run_launches", "review_comparison", "binding_id", "@21"},
	{"workflow_run_reports", "result_pull_request", "id", "@30"},
	{"workflow_run_reports", "protected_test_evidence", "id", "@30"},
	{"workflow_run_report_acceptances", "original_reply", "receipt_id", "@30"},
	{"workflow_task_carried_heads", "joined_approvals", "issue_key", "KEY-1"},
	{"workflow_task_imports", "contents", "issue_key", "KEY-1"},
	{"workflow_task_import_continuations", "contents", "issue_key", "KEY-1"},
}

const copyRepositoryDocumentRows = `
insert into workflow_task_github_readiness_owed (issue_key, repository, number, head, pending, basis) values ('KEY-1', '{w}-labs/{b}', 7, 'bbbb', true,
	'["{w}/KEY-9","aaaa","approved","clean","open",0,1,true,"{w}/KEY-9",{"commit":"bbbb","contexts":[{"name":"{w}-check","app":1,"state":"completed","conclusion":"success"}]},{"Approvals":1},["{w}-check"],{"Read":true,"MergeQueue":false,"CheckApps":{"{w}-check":[1]}},"{w}/KEY-9","2026-01-02T03:04:05Z","cccc","2026-01-02T03:04:05Z"]');
insert into pull_request_window_facts (repo, number, head_sha, github_readiness) values ('{w}-labs/{b}', 9, '@50',
	'{"repository_id":5,"pull_id":6,"head":"bbbb","base":"aaaa","base_ref":"{w}/KEY-9","merge_commit":"cccc","review":"approved","conflict":"clean","read_at":"2026-01-02T03:04:05Z","rules":{"ref":"{w}/KEY-9","required":["{w}-check"],"checks":{"Read":true,"CheckApps":{"{w}-check":[1]}}},"head_checks":{"commit":"bbbb","contexts":[{"name":"{w}-check","app":1,"state":"completed","conclusion":"success"}]}}');`

var copyDocumentID = regexp.MustCompile(`@[0-9]{2}`)

func sourceDocumentText(text, project, word, place, first string) string {
	text = strings.NewReplacer("KEY", project, "{w}", strings.ToLower(word), "{W}", word, "{b}", place).Replace(text)
	return copyDocumentID.ReplaceAllStringFunc(text, func(id string) string {
		return first + "0000000-0000-4000-8000-0000000000" + id[1:]
	})
}

func copyPublicText(text string) string {
	return sourceDocumentText(text, "WORK", "Walrus", "harbour", "6")
}

func copyPrivateText(text string) string {
	return sourceDocumentText(text, "QUOKKA", "Quokka", "billing", "7")
}

func readCopyDocument(t *testing.T, database *store.Store, table, column, key, row string) string {
	t.Helper()
	read := "t." + quoteIdent(column)
	if column == "original_reply" {
		read = "convert_from(" + read + ", 'UTF8')::jsonb"
	}
	var document string
	if err := database.Pool.QueryRow(t.Context(), fmt.Sprintf("select %s::text from %s t where t.%s::text = $1", read, quoteIdent(table), quoteIdent(key)), row).Scan(&document); err != nil {
		t.Fatalf("read %s.%s of %s: %v", table, column, row, err)
	}
	return document
}

// TestEachReplicaNamesItsOwnRowsInStoredDocuments writes at multiple 2 the rows of a public issue.
// In each document of the replica the ids, issue keys, sessions and events are the replica's, and
// so are the issue keys that its prose names. Counts, times, repositories and branches stay, also a
// branch that is named for an issue and a count that equals an event's id.
func TestEachReplicaNamesItsOwnRowsInStoredDocuments(t *testing.T) {
	t.Parallel()
	tables := []string{"issues", "artifacts", "check_results", "check_result_supersessions", "check_state_sets", "issue_close_requests",
		"workflow_nodes", "workflow_tuples", "workflow_plan_cancellation_answers", "workflow_task_slots", "workflow_task_attempts",
		"workflow_run_launches", "workflow_run_reports", "workflow_run_report_acceptances", "workflow_task_carried_heads",
		"workflow_task_imports", "workflow_task_import_continuations"}
	mp := openReplicas(t, 2, copyPublicText(copyDocumentRows), tables...)
	writeReplicas(t, mp, tables...)
	event := func(old int64) string {
		var id int64
		if err := mp.db.Pool.QueryRow(t.Context(), `select new_id from loadtest_copy.event_map where old_id = $1 and r = 1`, old).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(id, 10)
	}
	kept := func(text string) []string { return []string{text, text} }
	pairs := append(kept("walrus/WORK-9"), kept(`"Serial": 9001`)...)
	for _, count := range []string{`"pull_request": 9001`, `"generation": 9001`, `"sequence": 9001`, `"team_seq": 9001`} {
		pairs = append(pairs, kept(count)...)
	}
	image := strings.NewReplacer(append(pairs, "fixture-session", "fixture-session-r1", "9001", event(9001), "9002", event(9002), "WORK-1", "WORK-10", "WORK-9", "WORK-18")...)
	ids := regexp.MustCompile(`60000000-0000-4000-8000-[0-9]{12}`)
	replica := func(text string) string {
		return ids.ReplaceAllStringFunc(image.Replace(text), func(id string) string {
			sum := md5.Sum([]byte(id + ":1"))
			h := hex.EncodeToString(sum[:])
			return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
		})
	}
	for _, d := range copyDocuments {
		t.Run(d.table+"."+d.column+" "+d.row, func(t *testing.T) {
			row := copyPublicText(d.row)
			want := replica(readCopyDocument(t, mp.db, d.table, d.column, d.key, row))
			if got := readCopyDocument(t, mp.db, d.table, d.column, d.key, replica(row)); got != want {
				t.Errorf("the replica holds\n%s\nwant\n%s", got, want)
			}
		})
	}
}

func copyDocumentTokens(t *testing.T, document string) []json.Token {
	t.Helper()
	in := json.NewDecoder(strings.NewReader(document))
	in.UseNumber()
	var tokens []json.Token
	for {
		token, err := in.Token()
		if errors.Is(err, io.EOF) {
			return tokens
		}
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
	}
}

// TestAPrivateStoredDocumentHoldsNoWordOfItsProject scrubs the rows of a private issue beside those
// of a public one. No value of a private document names the project, no prose holds even its word
// that the server's own words include, and equal values have equal images across the documents. The
// words the server reads, the times and the counts stay, and so does the whole public document.
func TestAPrivateStoredDocumentHoldsNoWordOfItsProject(t *testing.T) {
	t.Parallel()
	const rows = copyDocumentRows + copyRepositoryDocumentRows
	documents := append(slices.Clone(copyDocuments),
		copyDocument{"workflow_task_github_readiness_owed", "basis", "issue_key", "KEY-1"},
		copyDocument{"pull_request_window_facts", "github_readiness", "head_sha", "@50"})
	target := openCopyDocuments(t, copyPublicText(rows)+copyPrivateText(rows))
	public, private := make([]string, len(documents)), make([]string, len(documents))
	for i, d := range documents {
		public[i] = readCopyDocument(t, target, d.table, d.column, d.key, copyPublicText(d.row))
		private[i] = readCopyDocument(t, target, d.table, d.column, d.key, copyPrivateText(d.row))
	}
	if _, _, err := scrubPrivateData(t.Context(), target, nil, 7, nil); err != nil {
		t.Fatalf("scrub the private issue: %v", err)
	}
	var key string
	if err := target.Pool.QueryRow(t.Context(), `select issue_key from workflow_run_reports where id = $1`, copyPrivateText("@30")).Scan(&key); err != nil {
		t.Fatal(err)
	}
	images := map[string]string{"QUOKKA-1": key}
	for i, d := range documents {
		t.Run(d.table+"."+d.column+" "+d.row, func(t *testing.T) {
			if got := readCopyDocument(t, target, d.table, d.column, d.key, copyPublicText(d.row)); got != public[i] {
				t.Errorf("the public document became\n%s\nfrom\n%s", got, public[i])
			}
			row := copyPrivateText(d.row)
			if row == "QUOKKA-1" {
				row = key
			}
			got := readCopyDocument(t, target, d.table, d.column, d.key, row)
			before, after := copyDocumentTokens(t, private[i]), copyDocumentTokens(t, got)
			if len(before) != len(after) {
				t.Fatalf("the private document became\n%s\nfrom\n%s", got, private[i])
			}
			for n, token := range before {
				source, ok := token.(string)
				image, _ := after[n].(string)
				switch prose := strings.Contains(source, " "); {
				case !ok || !strings.Contains(strings.ToLower(source), "quokka"):
					if after[n] != token {
						t.Errorf("%v became %v", token, after[n])
					}
				case strings.Contains(strings.ToLower(image), "quokka") || prose && strings.Contains(image, "billing"):
					t.Errorf("%q became %q", source, image)
				default:
					if held, ok := images[source]; ok && held != image {
						t.Errorf("%q became %q, and %q elsewhere", source, image, held)
					}
					images[source] = image
				}
			}
		})
	}
}

// TestAThreadNoticeOfAPublicImportHoldsNoPrivateLogin scrubs a public issue's import whose notices are for three
// people, a session and a role. The server shows a thread's notice to its recipient alone, so the import proves
// no login public. One login stands in a private issue's row too, and one in the list of people alone: each gets
// one made-up login in every column. The login of the public issue's author stays, and so do the session, the
// role and the rest of the import.
func TestAThreadNoticeOfAPublicImportHoldsNoPrivateLogin(t *testing.T) {
	t.Parallel()
	target := openCopyDocuments(t, copyPublicText(`
insert into user_issue_state (login, issue_key) values ('zorblatt', 'QUOKKA-1'), ('marrowby', 'QUOKKA-1');
insert into people (email, name) values ('quillfen', 'quillfen');
update issues set created_by = '{"kind":"user","id":"marrowby"}' where key = 'KEY-1';
insert into workflow_task_imports (issue_key, import_id, contents) values ('KEY-1', '@40', '{"import_id":"@40","attempts":[],"notices":[
	{"id":"@41","kind":"thread","state":"unread","recipient":"user:zorblatt","source_id":"@41","owed_at":"2026-01-02T03:04:05Z","thread_version":1},
	{"id":"@42","kind":"thread","state":"unread","recipient":"user:marrowby","source_id":"@42","owed_at":"2026-01-02T03:04:05Z","thread_version":1},
	{"id":"@43","kind":"message","state":"pending","recipient":"session:fixture-session","source_id":"@43","owed_at":"2026-01-02T03:04:05Z"},
	{"id":"@45","kind":"thread","state":"unread","recipient":"user:quillfen","source_id":"@45","owed_at":"2026-01-02T03:04:05Z","thread_version":1},
	{"id":"@44","kind":"message","state":"pending","recipient":"role:KEY.controller","source_id":"@44","owed_at":"2026-01-02T03:04:05Z"}]}');`))
	read := func() string {
		return readCopyDocument(t, target, "workflow_task_imports", "contents", "issue_key", "WORK-1")
	}
	source := read()
	if _, _, err := scrubPrivateData(t.Context(), target, nil, 7, nil); err != nil {
		t.Fatalf("scrub the private issue: %v", err)
	}
	var shared, email, name string
	if err := target.Pool.QueryRow(t.Context(), `select s.login, p.email, p.name from user_issue_state s cross join people p where s.login <> 'marrowby'`).Scan(&shared, &email, &name); err != nil {
		t.Fatal(err)
	}
	if shared == "zorblatt" || email == "quillfen" || name != email {
		t.Errorf("the private issue's row holds the login %q, and the list of people %q named %q; want made-up logins, and one for the same person", shared, email, name)
	}
	if got, want := read(), strings.NewReplacer("user:zorblatt", "user:"+shared, "user:quillfen", "user:"+email).Replace(source); got != want || strings.Contains(got, "zorblatt") || strings.Contains(got, "quillfen") {
		t.Errorf("the public import is\n%s\nwant the logins that the other columns hold,\n%s", got, want)
	}
}

const copyRoleTasks = `[{"id":"{w}-task","type":"review","role":"tester","text":"the {b} work of {W}","block_id":"b1"},{"id":"ship","role":"{w}-role","text":"the {b} work of {W}","needs":["{w}-task"]},{"id":"{w}-join","type":"joining","role":"joiner","text":"the {b} work of {W}"},{"id":"{w}-build","type":"implementation","role":"implementer","text":"the {b} work of {W}"}]`

// TestAPrivatePlanOfRoleTasksIsCopied scrubs a private plan whose tasks name a role and no steps, as
// the target server saves them. The server reads the plan's tasks from its node and from its value,
// so both hold the same ones: the roles and types that the server knows stay, and no word of the
// project does.
func TestAPrivatePlanOfRoleTasksIsCopied(t *testing.T) {
	t.Parallel()
	tasks := copyPrivateText(copyRoleTasks)
	target := openCopyDocuments(t, copyPrivateText(`
insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, attributes)
values ('plan', '@10', 'plan', 'project', 'live', now(), '{"kind":"session","id":"fixture-session"}', 0, jsonb_build_object('tasks', '`)+tasks+copyPrivateText(`'::jsonb));
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
select 'plan', '@10', kind, to_kind, to_id, now(), '{"kind":"session","id":"fixture-session"}', 0
from (values ('part_of', 'issue', 'KEY-1'), ('tasks', 'value', '`)+tasks+`')) v (kind, to_kind, to_id);`)
	if _, _, err := scrubPrivateData(t.Context(), target, nil, 7, nil); err != nil {
		t.Fatalf("scrub the private plan: %v", err)
	}
	var node, value string
	if err := target.Pool.QueryRow(t.Context(), `select (n.attributes->'tasks')::text, t.to_id::jsonb::text
		from workflow_nodes n join workflow_tuples t on t.from_id = n.id and t.kind = 'tasks' where n.id = $1`, copyPrivateText("@10")).Scan(&node, &value); err != nil {
		t.Fatal(err)
	}
	if node != value {
		t.Errorf("the plan's node holds the tasks\n%s\nand its value\n%s", node, value)
	}
	if held := strings.ToLower(node); strings.Contains(held, "quokka") || strings.Contains(held, "the billing") {
		t.Errorf("the plan holds the tasks\n%s\nwant no word of the project", node)
	}
	for _, word := range []string{`"role": "tester"`, `"role": "joiner"`, `"role": "implementer"`, `"type": "review"`, `"type": "joining"`, `"type": "implementation"`} {
		if !strings.Contains(node, word) {
			t.Errorf("the plan holds the tasks\n%s\nwant %s, which the server reads", node, word)
		}
	}
}

// TestAPrivateRatingsReasonFitsTheServersLimit scrubs a reason of 1,990 characters that takes more
// than 2,000 bytes.
func TestAPrivateRatingsReasonFitsTheServersLimit(t *testing.T) {
	t.Parallel()
	const table = "workflow_run_reports"
	target := openCopyDocuments(t, `
insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
values ('QUOKKA-1', '70000000-0000-4000-8000-000000000020', 1, 'task-1', 'retro', 0, 1, 'fixture-session', '70000000-0000-4000-8000-000000000021');
insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, rating, rating_reason)
values ('QUOKKA-1', '70000000-0000-4000-8000-000000000020', 1, 'Report', '', '', '{}', 5, 'Quokka' || repeat('—', 6) || repeat('x', 1978));`)
	types, err := loadColumnTypes(t.Context(), target.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := scrubTableTextCols(t.Context(), target.Pool, table, copyRules[table], types[table], []string{"QUOKKA"}, 7, nil); err != nil {
		t.Fatalf("scrub the private rating: %v", err)
	}
	var characters int
	var named bool
	if err := target.Pool.QueryRow(t.Context(), `select char_length(rating_reason), rating_reason like '%Quokka%' from workflow_run_reports where issue_key = 'QUOKKA-1'`).Scan(&characters, &named); err != nil {
		t.Fatal(err)
	}
	if characters != 2000 || named {
		t.Errorf("the scrubbed reason has %d characters and names the project: %v, want 2000 and false", characters, named)
	}
}

// TestADocumentOfAnUnknownFormStopsTheCopyBeforeItsFirstWrite holds a public document with a field
// that no shape names. The field's name can be a person's text as its value can, so the copy names the
// column, the row, the object that holds the field and the hash of the name.
func TestADocumentOfAnUnknownFormStopsTheCopyBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()
	target := openCopyDocuments(t, `
insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, reason, revision, children)
values ('WORK-1', gen_random_uuid(), 1, '{"kind":"user","id":"fixture@example.invalid"}', 'refused', 'Open', 1, '[{"key":"WORK-9","note":"Walrus"}]');`)
	err := checkCopyJSON(t.Context(), target.Pool)
	if err == nil {
		t.Fatal("the copy took an unknown form")
	}
	want := "issue_close_requests.children: the row at (0,1): its shape names no string at $[0].(a key of " + rowTextHash("note") + ")"
	if !strings.HasSuffix(err.Error(), want) || strings.Contains(err.Error(), "Walrus") || strings.Contains(err.Error(), "note") {
		t.Errorf("the copy read an unknown form with %v, want %q at its end and no text of the document", err, want)
	}
}
