package api

// route_sweep_mounts_test.go holds the sweep's subtests of each mount for each reader: each mount a
// deployment serves, called on a world of the reader's own as the reader, with the hidden item,
// with its missing-id twin, and as the control credential, and each answer judged by what the
// sweep asks of it.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sweepUncomparedField is one member the sweep leaves out of every comparison of two answers,
// with its reason: path is a JSON path of an answer's body ("/**/<member>": that member at any
// depth) or a header ("header <Name>").
type sweepUncomparedField struct{ path, reason string }

// sweepPositionsResidual is the reason a log position is left out: event ids and log positions are
// one sequence over every project, so a gap between two ids a reader sees counts the events between
// them it does not see, a residual the access rule accepts.
const sweepPositionsResidual = "a position of the one event sequence over every project, a residual the access rule accepts"

// sweepUncompared is every member the sweep does not compare, each with its reason: the event ids
// and the log positions, the time of a read and each validator made from them, and the two members
// a search answers of its own call. Beside them, a write's 201 Created object leaves out the
// members sweepCreatedFields names. No other id, ETag, time or count is left out. The members of a
// body are blanked before two answers are compared (sweepComparable); a header is never compared,
// only searched for a marker.
var sweepUncompared = []sweepUncomparedField{
	{"/**/event_head", "the newest event id (/auth/whoami, GET /api/v1/whoami): " + sweepPositionsResidual},
	{"/**/since", "the event a page or a subscription resumes after (events_start, the relay's cursor): " + sweepPositionsResidual},
	{"/**/after", "the event a page of a log reads after: " + sweepPositionsResidual},
	{"/**/before", "the event a page of a log reads before: " + sweepPositionsResidual},
	{"/**/as_of", "the time the v2 asks page, Inbox threads and access answers were read: the moment of the read, not of any row"},
	{"/**/computed_at", "the time of the read the delivery measures, pipeline, timeline and legion board reads stamp from the wall clock: the moment of the read, not of any row"},
	{"/**/last_used_at", "the time the caller's personal token was last presented (GET /api/v1/me/agent-tokens, GET /api/v2/me/agent-tokens): Postgres now() on the request's own authentication, not a row of any project"},
	{"/**/took_ms", "how long the search's own work took (search's answer, both versions): a time of the read's own work"},
	{"/**/search_id", "the fresh UUID a search generates per call (newSearchTrace, search_record.go) and stores for its own call (storeSearchRecord): " +
		"a fresh id per call, so two calls never share one"},
	{"an event's id (/**/id of an event log's item and of a live frame's event, a live frame's id)",
		"an event id: " + sweepPositionsResidual + "; the sweep matches a frame to its log entry by it and compares nothing else of it"},
	{"header Date", "the time of the read"},
	{"header ETag", "a validator made of the log position and the time of the read with the content: the sweep compares the content it validates"},
}

// sweepHiddenRowResiduals names the two residuals of the comparison of answers with and without
// TGT's hidden rows (compareHiddenRowWorlds; logged beside sweepUncompared):
//   - A readable issue's updated_at, last_seq and last_event_at, which a write by someone who sees
//     both issues moved. Because the "without" world is built by stripping TGT's rows from
//     sweep-full with every other value held fixed, these fields compare equal and are NOT blanked
//     out of the comparison.
//   - The installed field of GET /api/v1/github/app-installation/{owner}/{repo} and
//     GET /api/v2/repositories/{owner}/{repo}/app-installation: a repository only a hidden project
//     names answers installed: false (without asking GitHub), whereas once the hidden project is
//     stripped, no project names the repository and the route answers GitHub's own fact
//     (installed: true), as the GitHub proxy's rule answers for a repository no project names. Only
//     the installed field of those two routes is left out of the comparison; the rest of each
//     answer is compared and checked to name no hidden project or item.
var sweepHiddenRowResiduals = []sweepUncomparedField{
	{
		"a readable issue's updated_at, last_seq and last_event_at (compared equal on sweep-stripped)",
		"a value of the readable issue that a write by someone who sees both issues moved: held fixed by " +
			"stripping sweep-full rather than blanked from the comparison",
	},
	{
		"installed on GET /api/v1/github/app-installation/{owner}/{repo} and GET /api/v2/repositories/{owner}/{repo}/app-installation",
		"a repository only a hidden project names answers installed: false without asking GitHub, " +
			"while a repository no project names answers GitHub's fact, as the GitHub proxy's rule answers it; " +
			"the rest of each answer is compared and holds no hidden project or item",
	},
}

// sweepHiddenRowUncomparedByMount is the per-mount JSON members left out of the hidden-row
// comparison alone, for the named residuals in sweepHiddenRowResiduals that differ between
// sweep-stripped and sweep-full.
var sweepHiddenRowUncomparedByMount = map[string]map[string]bool{
	"GET /api/v1/github/app-installation/{owner}/{repo}":       {"installed": true},
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": {"installed": true},
}

// sweepPublicValue is a value of the world that every reader reads by design, though a marker
// matches it, and why.
type sweepPublicValue struct{ value, reason string }

// sweepPublic is every value of the world a marker matches that every reader reads by design: the
// marker search masks each in every answer and frame, as it masks what the request itself sent.
var sweepPublic = []sweepPublicValue{
	{sweepTargetRepo, "the deployment's delivery settings name it the deploy repository (seedSweepVisible), and GET /api/v1/settings/delivery " +
		"answers every reader the settings: the name is the deployment's, and each run and pull request of it is what row security hides"},
}

// sweepPublicValues is each value of sweepPublic.
func sweepPublicValues() []string {
	values := make([]string, len(sweepPublic))
	for at, public := range sweepPublic {
		values[at] = public.value
	}
	return values
}

// sweepUncomparedMembers is each member sweepUncompared leaves out at any depth of a body
// ("/**/<member>").
var sweepUncomparedMembers = func() map[string]bool {
	members := map[string]bool{}
	for _, field := range sweepUncompared {
		if member, ok := strings.CutPrefix(field.path, "/**/"); ok {
			members[member] = true
		}
	}
	return members
}()

// sweepComparable is body with each member sweepUncompared leaves out blanked, re-encoded, or body
// itself where it is no JSON.
func sweepComparable(body []byte) []byte {
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return body
	}
	var blank func(value any) any
	blank = func(value any) any {
		switch typed := value.(type) {
		case map[string]any:
			for member, inner := range typed {
				if sweepUncomparedMembers[member] {
					typed[member] = "<uncompared>"
					continue
				}
				typed[member] = blank(inner)
			}
		case []any:
			for at, inner := range typed {
				typed[at] = blank(inner)
			}
		}
		return value
	}
	encoded, err := json.Marshal(blank(decoded))
	if err != nil {
		return body
	}
	return encoded
}

// sweepNoMarker is each GET that names no item and whose control answer holds no marker of a hidden
// item, with the code that shows why no row of TGT can give it one: its answer is a constant, the
// caller's own identity, the secrets broker's relayed answer, a deployment setting, the server's
// machinery, or counts that carry no item's id or text (which the hidden-row comparison holds). A
// GET that names an item and holds no marker is held instead to its control's answer differing from
// the control's answer for the missing id (sweepJudge.control).
var sweepNoMarker = func() map[string]string {
	const (
		index      = "the route index, which register builds in memory from the route table (routeIndex): no row"
		constants  = "constants of the server (limits.go, the document package's block schema, the going catalogue): no row"
		caller     = "the caller itself, resolved from its credential (whoami): identity, no project's content"
		people     = "the people table (people), a class of no policy: identity, no project's content"
		groups     = "deployment access groups, without the projects that list them (access.ListGroups)"
		members    = "deployment identities, without their project grants (access.ListMembers)"
		tokens     = "the caller's own personal tokens (agent_tokens), a class of no policy: identity, no project's content"
		broker     = "the secrets broker's answer, which the route relays (agentSecretsRelay): Dispatch stores no row of it"
		machinery  = "the server's machinery (dashboard_builds, ci_reconcile_passes), a class of no policy: no project's content"
		settings   = "a deployment setting, one row of the deployment's own: no project's content"
		configured = "the server's own configuration (configuredNewIssue, Deps.Answerer): no row"
		counts     = "counts of related checks over the projects the reader sees, by kind and outcome, which name no item: " +
			"the comparison of answers with and without the hidden rows holds them"
		coverage = "counts of search coverage over the items the reader sees, by kind, which name no item: " +
			"the comparison of answers with and without the hidden rows holds them"
	)
	return map[string]string{
		"GET /api/v1":                            index,
		"GET /api/v2":                            index,
		"GET /api/v1/limits":                     constants,
		"GET /api/v2/limit-set":                  constants,
		"GET /api/v1/schema/blocks":              constants,
		"GET /api/v2/block-schema":               constants,
		"GET /api/v1/going/capability":           "whether the server names a text model (Deps.Answerer): a setting, no row",
		"GET /api/v1/going/catalogue":            constants,
		"GET /api/v2/going-actions":              constants,
		"GET /api/v1/whoami":                     caller,
		"GET /api/v2/me":                         caller,
		"GET /api/v1/users":                      people,
		"GET /api/v2/users":                      people,
		"GET /api/v1/access-groups":              groups,
		"GET /api/v2/access-groups":              groups,
		"GET /api/v1/members":                    members,
		"GET /api/v2/members":                    members,
		"GET /api/v1/me/agent-tokens":            tokens,
		"GET /api/v2/me/agent-tokens":            tokens,
		"GET /api/v1/credential-grants":          broker,
		"GET /api/v2/credential-grants":          broker,
		"GET /api/v1/credential-requests":        broker,
		"GET /api/v2/credential-requests":        broker,
		"GET /api/v1/credentials/capabilities":   broker,
		"GET /api/v1/machine-logins":             broker,
		"GET /api/v2/machine-logins":             broker,
		"GET /api/v1/signins":                    broker,
		"GET /api/v2/me/signins":                 broker,
		"GET /api/v2/settings/credential-broker": broker,
		"GET /api/v1/dashboard/builds":           machinery,
		"GET /api/v2/dashboard-builds":           machinery,
		"GET /api/v1/ci-reconcile/passes":        machinery,
		"GET /api/v2/ci-reconcile-passes":        machinery,
		"GET /api/v1/settings/new-issue":         configured,
		"GET /api/v2/settings/new-issue":         configured,
		"GET /api/v2/settings/text-model":        configured,
		"GET /api/v1/settings/delivery": settings + "; the deploy repository it names is masked as a value every reader reads " +
			"(sweepPublic)",
		"GET /api/v2/settings/delivery": settings + "; the deploy repository it names is masked as a value every reader reads " +
			"(sweepPublic)",
		"GET /api/v1/related-checks":      counts,
		"GET /api/v2/related-check-stats": counts,
		"GET /api/v1/search/coverage":     coverage,
		"GET /api/v2/search-coverage":     coverage,
	}
}()

// sweepNoRowEffect is each write whose control call changes no row of the database, with the code
// that shows why: the handler's probe shows the handler ran, and nothing else can.
var sweepNoRowEffect = map[string]string{
	"POST /api/v1/markdown/round-trip":       "markdownRoundTrip parses the body's markdown and answers it rendered again: it reads and writes no row",
	"POST /api/v1/markdown/file-round-trip":  "markdownFileRoundTrip parses the body's file and answers it rendered again: it reads and writes no row",
	"POST /api/v2/markdown-round-trips":      "markdownRoundTrip parses the body's markdown and answers it rendered again: it reads and writes no row",
	"POST /api/v2/markdown-file-round-trips": "markdownFileRoundTrip parses the body's file and answers it rendered again: it reads and writes no row",
	"POST /api/v1/credential-requests/machine-lookup": "the route relays the code to the secrets broker (lookupMachineCredential) and answers the broker's record: " +
		"Dispatch stores nothing of it",
	"POST /api/v2/machine-login-lookups": "the route relays the code to the secrets broker (lookupMachineCredential) and answers the broker's record: " +
		"Dispatch stores nothing of it",
	"POST /api/v1/credential-requests/{id}/approve": "the route relays the approval to the secrets broker (approveCredentialRecord), which keeps the request: Dispatch stores nothing of it",
	"POST /api/v1/credential-requests/{id}/deny":    "the route relays the denial to the secrets broker (denyCredentialRecord), which keeps the request: Dispatch stores nothing of it",
	"POST /api/v1/credential-requests/{id}/dismiss": "the route relays the dismissal to the secrets broker (dismissCredentialRecord), which keeps the request: Dispatch stores nothing of it",
	"PUT /api/v2/credential-requests/{id}/state":    "the route relays the decision or dismissal to the secrets broker (putCredentialRequestStateV2), which keeps the request: Dispatch stores nothing of it",
	"POST /api/v1/credential-grants/{id}/revoke":    "the route relays the revocation to the secrets broker (revokeCredentialGrant), which keeps the grant: Dispatch stores nothing of it",
	"DELETE /api/v2/credential-grants/{id}":         "the route relays the revocation to the secrets broker (deleteCredentialGrantV2), which keeps the grant: Dispatch stores nothing of it",
	"POST /api/v1/machine-logins/{id}/revoke":       "the route relays the revocation to the secrets broker (revokeMachineLogin), which keeps the login: Dispatch stores nothing of it",
	"DELETE /api/v2/machine-logins/{id}":            "the route relays the revocation to the secrets broker (deleteMachineLoginV2), which keeps the login: Dispatch stores nothing of it",
	"POST /api/v1/signins/{id}/revoke":              "the route relays the revocation to the secrets broker (revokeSignIn), which keeps the sign-in: Dispatch stores nothing of it",
	"DELETE /api/v2/me/signins/{id}":                "the route relays the revocation to the secrets broker (deleteSignInV2), which keeps the sign-in: Dispatch stores nothing of it",
	"POST /api/v1/issues/{key}/results/dry-run": "dryRunCheckResult refuses the record's body as the record refuses it before it writes, " +
		"and writes nothing (its route's description: the dry run of a result's record)",
	"POST /api/v2/issues/{key}/results/dry-run": "dryRunCheckResult refuses the record's body as the record refuses it before it writes, " +
		"and writes nothing (its route's description: the dry run of a result's record)",
	"POST /api/v1/projects/{key}/related":          "postRelated runs the related-item check over a JSON body (answerRelated, related_routes.go) and writes nothing by design",
	"POST /api/v2/projects/{key}/related-searches": "postRelated runs the related-item check over a JSON body (answerRelated, related_routes.go) and writes nothing by design",
}

// sweepNotHidden is each write whose item is no item a reader may not read, with its reason: its
// hidden id names an item of no project, which the twin's comparison cannot hold to a missing
// id's answer. A priority belongs to no project and passes every open viewer
// (store.RowSecurityPriorities), so an open reader edits or deletes it while a missing id is 404;
// its hidden TGT issue tuples and counts are judged by the hidden-row comparison. A session group
// belongs to no project and passes every reader (delivery_session_groups, store.RowSecurityNone):
// its write refuses a writer who may not see one of its sessions 409 SESSION_GROUP_HOLDS_UNSEEN
// and writes nothing, where a missing id is 404, which
// TestAGroupWriteRefusesAGroupThatHoldsASessionItsWriterMayNotSee holds. The sweep
// holds such a write's answers to no marker and to no change of TGT's rows, as every write's, and
// leaves out the comparison of the two.
var sweepNotHidden = map[string]string{
	"PATCH /api/v1/priorities/{id}":               "a priority belongs to no project and passes every open viewer (store.RowSecurityPriorities); its TGT issue tuples and counts are judged by the hidden-row comparison",
	"DELETE /api/v1/priorities/{id}":              "a priority belongs to no project and passes every open viewer (store.RowSecurityPriorities); its TGT issue tuples and counts are judged by the hidden-row comparison",
	"PATCH /api/v2/priorities/{id}":               "a priority belongs to no project and passes every open viewer (store.RowSecurityPriorities); its TGT issue tuples and counts are judged by the hidden-row comparison",
	"DELETE /api/v2/priorities/{id}":              "a priority belongs to no project and passes every open viewer (store.RowSecurityPriorities); its TGT issue tuples and counts are judged by the hidden-row comparison",
	"PATCH /api/v1/delivery/session-groups/{id}":  sweepSessionGroupNotHidden,
	"DELETE /api/v1/delivery/session-groups/{id}": sweepSessionGroupNotHidden,
	"PATCH /api/v2/session-groups/{id}":           sweepSessionGroupNotHidden,
	"DELETE /api/v2/session-groups/{id}":          sweepSessionGroupNotHidden,
}

// sweepSessionGroupNotHidden is the reason sweepNotHidden gives each write of a session group.
const sweepSessionGroupNotHidden = "a session group belongs to no project and passes every reader (store.RowSecurityNone); " +
	"a write of one that holds a session its writer may not see answers 409 SESSION_GROUP_HOLDS_UNSEEN and writes nothing"

// sweepEffectMachinery is each table the digest of a control's effect leaves out, with its reason:
// a table every request, or the server on its own, writes, so a change in it is no effect of the
// write the control made.
var sweepEffectMachinery = map[string]string{
	"request_keys":                  "the keyed layer's stored answer of every keyed request",
	"request_key_steps":             "the keyed layer's steps of every keyed request",
	"dpop_proofs":                   "the proof of every request a broker token signs",
	"text_trees":                    "the trees a read of a text stores",
	"event_horizon":                 "the safe horizon a read of the log observes",
	"server_processes":              "the server's own heartbeat",
	"duty_holds":                    "the server's own duties",
	"duty_passes":                   "the server's own duties",
	"github_read_attempts":          "the server's reads of GitHub",
	"github_rate_limits":            "the server's reads of GitHub",
	"embeddings_rate_limit":         "the embedder's own bookkeeping",
	"embedder_active":               "the embedder's own bookkeeping",
	"route_roster":                  "the listener's answer a read of the sessions stores",
	"route_roster_session_projects": "the listener's answer a read of the sessions stores",
}

// sweepDigest is a digest of rows: each table's, and of all of them.
type sweepDigest struct {
	whole  string
	tables map[string]string
}

// short is the digest's first twelve hex digits, as the report shows it.
func (d sweepDigest) short() string { return d.whole[:12] }

// changed is each table whose rows differ between d and other.
func (d sweepDigest) changed(other sweepDigest) []string {
	var tables []string
	for table, digest := range d.tables {
		if other.tables[table] != digest {
			tables = append(tables, table)
		}
	}
	sort.Strings(tables)
	return tables
}

// sweepTargetRows is the statement's pattern of a row of TGT's or of a LIST item a rule of its own
// hides: its text names TGT (its key, or a key of its issues) or holds sweepWord, which the text,
// the session, the repository and every title of a hidden item hold (seedSweepHidden).
const sweepTargetRows = `\mTGT\M|` + sweepWord

// sweepDigestStatement is the one statement reading the digest of tables, each row whose text
// matches $1 where filtered is set, else every row. On going_requests, asked_project holds the key
// a question of no project asked of (migration 20261203094756), recorded as a key no project
// holds: the asker's own row and no row of that project, so the filtered check reads every other
// column of it.
func sweepDigestStatement(tables []string, filtered bool) string {
	parts := make([]string, len(tables))
	for at, table := range tables {
		where := ""
		if filtered {
			if table == "going_requests" {
				where = ` where (to_jsonb(t) - 'asked_project')::text ~ $1`
			} else {
				where = ` where t::text ~ $1`
			}
		}
		parts[at] = fmt.Sprintf(`select %s::text, coalesce(md5(string_agg(md5(t::text), ',' order by md5(t::text))), '') from %s t%s`,
			quoteLiteral(table), pgx.Identifier{table}.Sanitize(), where)
	}
	return strings.Join(parts, "\nunion all\n")
}

// sweepContentTables is each table whose class holds content of a project, plus the identity and
// token tables for which the sweep exercises writes that target TGT's access.
func sweepContentTables() []string {
	var tables []string
	for table, classed := range store.RowSecurityClasses {
		switch classed.Class {
		case store.RowSecurityNone:
			switch table {
			case "people", "agent_tokens", "agent_read_tokens":
				tables = append(tables, table)
			}
			continue
		case store.RowSecurityNoPrivilege, store.RowSecurityListenerAnswer:
			continue
		}
		tables = append(tables, table)
	}
	sort.Strings(tables)
	return tables
}

// sweepEffectTables is every table of store.RowSecurityClasses but sweepEffectMachinery's, in
// order.
func sweepEffectTables() []string {
	var tables []string
	for table := range store.RowSecurityClasses {
		if _, machinery := sweepEffectMachinery[table]; !machinery {
			tables = append(tables, table)
		}
	}
	sort.Strings(tables)
	return tables
}

// readDigest reads statement's digest as the owner, which no policy holds.
func (w *sweepWorld) readDigest(t *testing.T, what, statement string, args ...any) sweepDigest {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("read the digest of %s: %v", what, err)
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var table, rowsDigest string
		if err := rows.Scan(&table, &rowsDigest); err != nil {
			t.Fatalf("read the digest of %s: %v", what, err)
		}
		tables[table] = rowsDigest
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the digest of %s: %v", what, err)
	}
	return sweepDigestOf(tables)
}

// sweepDigestOf is the digest of each table's digest of tables, and of all of them.
func sweepDigestOf(tables map[string]string) sweepDigest {
	var all strings.Builder
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		all.WriteString(table + "=" + tables[table] + ";")
	}
	return sweepDigest{whole: fmt.Sprintf("%x", md5Sum(all.String())), tables: tables}
}

// sweepWritesSchema is the schema of the record of writes of a world of the mount rows
// (recordSweepWrites).
const sweepWritesSchema = "sweep_writes"

// sweepRecordedTables is every table either digest of a judge reads: sweepContentTables' and
// sweepEffectTables', in order.
func sweepRecordedTables() []string {
	return slices.Compact(slices.Sorted(slices.Values(append(sweepContentTables(), sweepEffectTables()...))))
}

// recordSweepWrites makes database, a clone no server runs on yet, record the name of each table
// of sweepRecordedTables for every insert, update, delete and truncate statement any role runs on
// it, the statements its triggers and its cascades run among them, into sweep_writes.statements, by
// a statement trigger on each that runs as the owner; and fails t unless each such table has that
// trigger and none is a partition or inherits, so no write reaches a row of one but by a statement
// on the table itself. A row changes only by such a statement, so a table the record holds no new
// statement on since a digest read it holds the rows that digest read (sweepKeptDigest).
func recordSweepWrites(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	tables := sweepRecordedTables()
	statements := []string{
		`create schema ` + sweepWritesSchema,
		`grant usage on schema ` + sweepWritesSchema + ` to public`,
		`create table ` + sweepWritesSchema + `.statements (relation text not null)`,
		`create function ` + sweepWritesSchema + `.record() returns trigger language plpgsql security definer
		 set search_path = pg_catalog, pg_temp as $$
		 begin
			insert into ` + sweepWritesSchema + `.statements (relation) values (tg_table_name);
			return null;
		 end
		 $$`,
	}
	for _, table := range tables {
		statements = append(statements, `create trigger sweep_record_writes after insert or update or delete or truncate on `+
			pgx.Identifier{"public", table}.Sanitize()+` for each statement execute function `+sweepWritesSchema+`.record()`)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the record of writes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("make the record of writes: %s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the record of writes: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		select wanted from unnest($1::text[]) as wanted
		where not exists (
		          select 1 from pg_trigger g join pg_class c on c.oid = g.tgrelid join pg_namespace n on n.oid = c.relnamespace
		          where n.nspname = 'public' and c.relname = wanted and c.relkind = 'r' and not c.relispartition
		            and g.tgname = 'sweep_record_writes' and g.tgenabled = 'O')
		   or exists (
		          select 1 from pg_inherits i join pg_class c on c.oid in (i.inhrelid, i.inhparent) join pg_namespace n on n.oid = c.relnamespace
		          where n.nspname = 'public' and c.relname = wanted)
	`, tables)
	if err != nil {
		t.Fatalf("read the tables the record of writes misses: %v", err)
	}
	missed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables the record of writes misses: %v", err)
	}
	if len(missed) > 0 {
		t.Fatalf("the record of writes misses a statement on %v: no plain table of its own with the trigger, so a digest kept from it proves nothing", missed)
	}
}

// sweepKeptDigest is one digest a judge keeps from its world's record of writes
// (recordSweepWrites): a table is read again once the record holds a statement on it that the
// judge had not read when it last read the table (stale), and every other table holds the rows
// that last read found. The judge shows it equal to the digest read whole after its known change
// and once its mounts are done (sweepJudge.requireWhole).
type sweepKeptDigest struct {
	what     string
	tables   []string
	filtered bool
	now      sweepDigest
	stale    map[string]bool
}

// newSweepKeptDigest is the kept digest of tables, each row of them whose text matches
// sweepTargetRows where filtered is set; its first read reads every table.
func newSweepKeptDigest(what string, tables []string, filtered bool) *sweepKeptDigest {
	stale := map[string]bool{}
	for _, table := range tables {
		stale[table] = true
	}
	return &sweepKeptDigest{what: what, tables: tables, filtered: filtered, stale: stale}
}

// readOf reads the digest of tables as the owner.
func (k *sweepKeptDigest) readOf(t *testing.T, w *sweepWorld, tables []string) sweepDigest {
	t.Helper()
	if k.filtered {
		return w.readDigest(t, k.what, sweepDigestStatement(tables, true), sweepTargetRows)
	}
	return w.readDigest(t, k.what, sweepDigestStatement(tables, false))
}

// read is the digest once each stale table is read again.
func (k *sweepKeptDigest) read(t *testing.T, w *sweepWorld) sweepDigest {
	t.Helper()
	var stale []string
	for _, table := range k.tables {
		if k.stale[table] {
			stale = append(stale, table)
		}
	}
	clear(k.stale)
	if len(stale) == 0 {
		return k.now
	}
	tables := maps.Clone(k.now.tables)
	if tables == nil {
		tables = map[string]string{}
	}
	maps.Copy(tables, k.readOf(t, w, stale).tables)
	k.now = sweepDigestOf(tables)
	return k.now
}

// sweepJudge is what one world judges each mount with, for each of the five readers.
type sweepJudge struct {
	world *sweepWorld
	// routes is each row of the world's own table, bound to its server, by its mount.
	routes map[string]apiRoute
	// markers matches a marker of a hidden item: TGT's key as a word, sweepWord, and each id of a
	// hidden item that holds neither.
	markers *sweepMarkerSet
	// target and effect are the two digests, kept from the world's record of writes: TGT's rows
	// and each LIST item a rule of its own hides, and every row but sweepEffectMachinery's.
	target, effect *sweepKeptDigest
	// recorded is, for each table, how many statements on it the record of writes held when the
	// judge last read it.
	recorded map[string]int
	// spent is the time the world's subtest spent in each part of its work (sweepSpent).
	spent sweepSpent
}

// sweepSpent is the time one world's subtest spent in each part of its work, which it logs as it
// ends, so a run's report names where the sweep's time goes: the builds of the requests, the calls,
// the masks and the marker searches, the settles, the digests and the waits for a quiet database.
// One goroutine adds to it: the world's subtest.
type sweepSpent map[string]time.Duration

// since adds the time from began to now to what.
func (s sweepSpent) since(what string, began time.Time) { s[what] += time.Since(began) }

// String is each part, longest first, with its time.
func (s sweepSpent) String() string {
	parts := slices.SortedFunc(maps.Keys(s), func(a, b string) int { return cmp.Compare(s[b], s[a]) })
	for at, part := range parts {
		parts[at] = part + " " + s[part].Round(time.Millisecond).String()
	}
	return strings.Join(parts, ", ")
}

// newSweepJudge is the judge of the mounts of world, a world that records its writes
// (recordSweepWrites), once it has shown the digest of TGT's rows changes on a known change, a
// control write as rlsOwner, and the digests it keeps from the record equal the digests read whole
// after it. The world's subtest logs, as it ends, where its time went.
func newSweepJudge(t *testing.T, world *sweepWorld) *sweepJudge {
	t.Helper()
	judge := &sweepJudge{
		world: world, routes: map[string]apiRoute{},
		markers:  world.sweepMarkers(),
		target:   newSweepKeptDigest("TGT's rows", sweepContentTables(), true),
		effect:   newSweepKeptDigest("every row", sweepEffectTables(), false),
		recorded: map[string]int{},
		spent:    sweepSpent{},
	}
	t.Cleanup(func() { t.Logf("the world's time went to %s", judge.spent) })
	for _, route := range world.served.routes() {
		judge.routes[route.Method+" "+route.Pattern] = route
	}
	judge.settle(t)
	before := judge.targetDigest(t)
	world.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+world.hidden.issues[0],
		map[string]any{"title": "The " + sweepWord + "issue " + rlsCommonWord + " issue, retitled by the sweep's known change"}, http.StatusOK)
	judge.settle(t)
	after := judge.targetDigest(t)
	if before.whole == after.whole {
		t.Fatalf("the digest of TGT's rows is %s before and after rlsOwner retitled %s: it does not see a change of TGT's rows, so its equality proves nothing",
			before.short(), world.hidden.issues[0])
	}
	judge.requireWhole(t)
	t.Logf("the digest of TGT's rows moved from %s to %s on rlsOwner's retitle of %s (tables %v), as the digest read whole does",
		before.short(), after.short(), world.hidden.issues[0], before.changed(after))
	return judge
}

// readRecord marks stale, in both digests the judge keeps, each table the record of writes holds a
// statement on that the judge had not read.
func (j *sweepJudge) readRecord(t *testing.T) {
	t.Helper()
	rows, err := j.world.database.Pool.Query(context.Background(),
		`select relation, count(*) from `+sweepWritesSchema+`.statements group by relation`)
	if err != nil {
		t.Fatalf("read the record of writes: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var table string
		var statements int
		if err := rows.Scan(&table, &statements); err != nil {
			t.Fatalf("read the record of writes: %v", err)
		}
		if statements > j.recorded[table] {
			j.recorded[table] = statements
			j.target.stale[table], j.effect.stale[table] = true, true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the record of writes: %v", err)
	}
}

// requireWhole fails t unless each digest the judge keeps from the record of writes equals the
// digest read whole, every table read again: the record missed no write.
func (j *sweepJudge) requireWhole(t *testing.T) {
	t.Helper()
	j.settle(t)
	j.readRecord(t)
	for _, kept := range []*sweepKeptDigest{j.target, j.effect} {
		now, whole := kept.read(t, j.world), kept.readOf(t, j.world, kept.tables)
		if now.whole != whole.whole {
			t.Fatalf("the digest of %s kept from the record of writes is %s and the one read whole %s (tables %v): the record missed a write, so a digest kept from it proves nothing",
				kept.what, now.short(), whole.short(), now.changed(whole))
		}
	}
}

// sweepMarkers is the set of every marker of a hidden item: TGT's key as a word (each key of its
// issues holds it), sweepWord, and each id of a hidden item, TGT's and each LIST item's a rule of
// its own hides.
func (w *sweepWorld) sweepMarkers() *sweepMarkerSet {
	markers := &sweepMarkerSet{}
	seen := map[string]bool{}
	add := func(marker string) {
		if marker == "" || seen[marker] || strings.HasPrefix(marker, sweepTarget+"-") || strings.Contains(strings.ToLower(marker), sweepWord) {
			return
		}
		seen[marker] = true
		markers.ids = append(markers.ids, marker)
	}
	for _, item := range w.targetItems() {
		add(item.marker)
	}
	for _, item := range w.ownRuleItems() {
		add(item.marker)
	}
	rows := w.hidden
	for _, id := range []string{rows.guide, rows.notes, rows.comment, rows.reply, rows.cite, rows.message, rows.ask, rows.check,
		rows.image, rows.file, rows.direct, rows.conversationFile, rows.broadcast, rows.going, rows.search, rows.spec, rows.handoff, rows.nearCopy} {
		add(id)
	}
	return markers
}

// sweepMarkerSet finds a marker of a hidden item in a text: sweepTarget as a word (no ASCII letter,
// digit or '_' beside it), sweepWord in any case, and each of ids as it is written. It finds what
// the expression `\bTGT\b|(?i:wombat)|<id>|...` finds, the leftmost marker and, of two that begin
// at one place, the one named first, from a literal search for each, which reads an answer of
// hundreds of kilobytes (the route index) at the speed of memory where the expression's engine
// read it a byte at a time for each of its branches.
type sweepMarkerSet struct{ ids []string }

// FindStringIndex is where the first marker in text begins and ends, nil for none.
func (m *sweepMarkerSet) FindStringIndex(text string) []int {
	at, size := sweepWordIndex(text, sweepTarget, 0), len(sweepTarget)
	nearer := func(found, length int) {
		if found >= 0 && (at < 0 || found < at) {
			at, size = found, length
		}
	}
	nearer(sweepFoldIndex(text, sweepWord), len(sweepWord))
	for _, id := range m.ids {
		nearer(strings.Index(text, id), len(id))
	}
	if at < 0 {
		return nil
	}
	return []int{at, at + size}
}

// FindString is the first marker in text, "" for none.
func (m *sweepMarkerSet) FindString(text string) string {
	if at := m.FindStringIndex(text); at != nil {
		return text[at[0]:at[1]]
	}
	return ""
}

// sweepWordByte reports whether b is an ASCII letter, digit or '_': a byte of a word, as `\b`
// reads one.
func sweepWordByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// sweepWordIndex is where word, which begins and ends with a byte of a word (sweepWordByte), first
// stands in text at from or past it with no byte of a word beside it in text, -1 for none: what
// `\bword\b` finds there.
func sweepWordIndex(text, word string, from int) int {
	for {
		found := strings.Index(text[from:], word)
		if found < 0 {
			return -1
		}
		at, end := from+found, from+found+len(word)
		if (at == 0 || !sweepWordByte(text[at-1])) && (end == len(text) || !sweepWordByte(text[end])) {
			return at
		}
		from = at + 1
	}
}

// sweepReplaceWord is text with each word that stands with no byte of a word beside it
// (sweepWordIndex) put as replacement, left to right: what `\bword\b` replaced does.
func sweepReplaceWord(text, word, replacement string) string {
	var replaced strings.Builder
	written := 0
	for at := sweepWordIndex(text, word, 0); at >= 0; at = sweepWordIndex(text, word, written) {
		replaced.WriteString(text[written:at])
		replaced.WriteString(replacement)
		written = at + len(word)
	}
	if written == 0 {
		return text
	}
	replaced.WriteString(text[written:])
	return replaced.String()
}

// sweepFoldIndex is where word, lowercase ASCII letters, first stands in text in any case, -1 for
// none: what (?i:word) finds where no letter of word is k or s, the two ASCII letters a rune beyond
// ASCII folds to, as none of sweepWord's is. The text is read with its ASCII capitals made small,
// which moves no byte.
func sweepFoldIndex(text, word string) int {
	folded := []byte(text)
	for at, b := range folded {
		if 'A' <= b && b <= 'Z' {
			folded[at] = b + 'a' - 'A'
		}
	}
	return bytes.Index(folded, []byte(word))
}

// settle waits until the background work the world's requests left is done: the server's own
// work (awaitWork), the completion barriers the read drive's windows join.
func (j *sweepJudge) settle(t *testing.T) {
	t.Helper()
	defer j.spent.since("settles", time.Now())
	j.world.awaitWork(t)
}

// targetDigest is the digest of TGT's rows, kept from the record of writes.
func (j *sweepJudge) targetDigest(t *testing.T) sweepDigest {
	t.Helper()
	defer j.spent.since("TGT digests", time.Now())
	j.readRecord(t)
	return j.target.read(t, j.world)
}

// effectDigest is the digest of every row but sweepEffectMachinery's, kept from the record of
// writes.
func (j *sweepJudge) effectDigest(t *testing.T) sweepDigest {
	t.Helper()
	defer j.spent.since("effect digests", time.Now())
	j.readRecord(t)
	return j.effect.read(t, j.world)
}

// serve is the world's answer to request, its time counted among the calls.
func (j *sweepJudge) serve(t *testing.T, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	defer j.spent.since("calls", time.Now())
	return j.world.serve(t, request)
}

// sweepSentValues is every value send itself sent, which a marker in its answer may be: each
// segment of its path and each value of its query, unescaped, each string of its JSON body, each
// of its headers, and the id it names.
func sweepSentValues(send sweepSend) []string {
	var values []string
	path, query, _ := strings.Cut(send.target, "?")
	for _, segment := range strings.Split(path, "/") {
		if unescaped, err := url.PathUnescape(segment); err == nil {
			values = append(values, unescaped)
		}
	}
	if parsed, err := url.ParseQuery(query); err == nil {
		for _, listed := range parsed {
			values = append(values, listed...)
		}
	}
	if send.body != nil {
		if encoded, err := json.Marshal(send.body); err == nil {
			var decoded any
			if json.Unmarshal(encoded, &decoded) == nil {
				var walk func(any)
				walk = func(value any) {
					switch typed := value.(type) {
					case string:
						values = append(values, typed)
					case map[string]any:
						for _, inner := range typed {
							walk(inner)
						}
					case []any:
						for _, inner := range typed {
							walk(inner)
						}
					}
				}
				walk(decoded)
			}
		}
	}
	for _, listed := range send.header {
		values = append(values, listed...)
	}
	values = append(values, send.id)
	// An issue key the request sent names its project too, which an answer may name from the key
	// alone.
	for _, value := range values {
		if key := sweepIssueKey.FindStringSubmatch(value); key != nil {
			values = append(values, key[1])
		}
	}
	return values
}

// sweepMask is text with each value of sent of three characters or more that stands as a whole
// token (no letter, digit, '_' or '-' beside it) put as <sent>, longest first, so a marker the
// request itself named is not read as one its answer gave. Values of one length are sorted by
// their text, so each value sent twice stands beside itself and is masked once.
func sweepMask(text string, sent []string) string {
	values := slices.Clone(sent)
	slices.SortFunc(values, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b)) })
	for _, value := range slices.Compact(values) {
		if len(value) >= 3 {
			text = sweepMaskValue(text, value)
		}
	}
	return text
}

// sweepTokenByte reports whether b is a letter, a digit, '_' or '-': a byte of a token, which
// sweepMask holds a value beside to be no whole token.
func sweepTokenByte(b byte) bool { return b == '-' || sweepWordByte(b) }

// sweepMaskValue is text with each value that stands as a whole token put as <sent>, in one pass
// from left to right with a literal search: the byte before a value is the text's, or the '>' of
// the <sent> just put before it, and the byte after it the text's.
func sweepMaskValue(text, value string) string {
	var masked strings.Builder
	written := 0
	for from := 0; ; {
		found := strings.Index(text[from:], value)
		if found < 0 {
			break
		}
		at, end := from+found, from+found+len(value)
		if (at == written || !sweepTokenByte(text[at-1])) && (end == len(text) || !sweepTokenByte(text[end])) {
			masked.WriteString(text[written:at])
			masked.WriteString("<sent>")
			written, from = end, end
			continue
		}
		from = at + 1
	}
	if written == 0 {
		return text
	}
	masked.WriteString(text[written:])
	return masked.String()
}

// markerIn is the first marker of a hidden item in text, with what stands around it, and "" for
// none.
func (j *sweepJudge) markerIn(text string) string {
	at := j.markers.FindStringIndex(text)
	if at == nil {
		return ""
	}
	from, to := max(0, at[0]-60), min(len(text), at[1]+60)
	return fmt.Sprintf("%q in …%s…", text[at[0]:at[1]], text[from:to])
}

// answerMarker is the first marker of a hidden item in response's body or headers once the values
// send itself sent are masked, and "" for none.
func (j *sweepJudge) answerMarker(response *httptest.ResponseRecorder, send sweepSend) string {
	sent := append(sweepSentValues(send), sweepPublicValues()...)
	if found := j.markerIn(sweepMask(response.Body.String(), sent)); found != "" {
		return "the body holds " + found
	}
	for _, name := range slices.Sorted(maps.Keys(response.Header())) {
		if found := j.markerIn(sweepMask(strings.Join(response.Header().Values(name), ", "), sent)); found != "" {
			return "the header " + name + " holds " + found
		}
	}
	return ""
}

// sweepAnswered is an answer in the report's words: its status and its code.
func sweepAnswered(response *httptest.ResponseRecorder) string {
	reply := callerReplyOf(response.Code, response.Header(), bytes.NewReader(response.Body.Bytes()))
	if reply.code == "" {
		return strconv.Itoa(response.Code)
	}
	return strconv.Itoa(response.Code) + " " + reply.code
}

// sweepIssueKey is an issue key: its project's key, a dash and its number.
var sweepIssueKey = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-[0-9]+$`)

// sameAsMissing is "" where hiddenAnswer, the answer to hidden, the request for the hidden item,
// equals missingAnswer, the answer to missing, the request for the missing id, in status, code and
// body once missing's id is read as hidden's, the values either request itself sent are masked
// (sweepMask: a target a write's setup makes fresh for each call, such as a document's slug, is
// echoed by each answer), and the members sweepUncompared leaves out are blanked; else what
// differs. Where both ids are issue keys, the missing key's project is read as the hidden key's
// too, which an answer may name from the key alone (a daemon's session, legion-daemon:<project>).
// Where the request names no item (its id empty) a write is held to status and code alone: each
// call makes a target of its own.
func sameAsMissing(hiddenAnswer, missingAnswer *httptest.ResponseRecorder, hidden, missing sweepSend, write bool) string {
	hiddenReply := callerReplyOf(hiddenAnswer.Code, hiddenAnswer.Header(), bytes.NewReader(hiddenAnswer.Body.Bytes()))
	missingReply := callerReplyOf(missingAnswer.Code, missingAnswer.Header(), bytes.NewReader(missingAnswer.Body.Bytes()))
	if hiddenAnswer.Code != missingAnswer.Code || hiddenReply.code != missingReply.code {
		return fmt.Sprintf("the hidden item answered %s and the missing id %s", sweepAnswered(hiddenAnswer), sweepAnswered(missingAnswer))
	}
	if hidden.id == "" && write {
		return ""
	}
	want := missingAnswer.Body.String()
	if hidden.id != "" && missing.id != "" {
		want = strings.ReplaceAll(want, missing.id, hidden.id)
		hiddenKey, missingKey := sweepIssueKey.FindStringSubmatch(hidden.id), sweepIssueKey.FindStringSubmatch(missing.id)
		if hiddenKey != nil && missingKey != nil {
			want = sweepReplaceWord(want, missingKey[1], hiddenKey[1])
		}
	}
	sent := append(sweepSentValues(hidden), sweepSentValues(missing)...)
	got := sweepComparable([]byte(sweepMask(hiddenAnswer.Body.String(), sent)))
	wantBytes := sweepComparable([]byte(sweepMask(want, sent)))
	// When both the hidden and missing requests succeed 201 Created (going requests, where an unseen
	// project is recorded as a key no project holds), each call mints its own fresh id, created_at
	// and ends_at; blank only those top-level creation fields and compare every other field strictly.
	if write && hiddenAnswer.Code == http.StatusCreated && missingAnswer.Code == http.StatusCreated {
		got = sweepBlankCreatedFields(got)
		wantBytes = sweepBlankCreatedFields(wantBytes)
	}
	if !bytes.Equal(got, wantBytes) {
		return fmt.Sprintf("the hidden item's body %s differs from the missing id's, %s read as %s and what either request sent masked: %s",
			cutBody(string(got)), missing.id, hidden.id, cutBody(string(wantBytes)))
	}
	return ""
}

// sweepCreatedFields names the members of a 201 Created object that each of two creates makes of
// its own, with the reason the test logs for them: sweepBlankCreatedFields blanks them before the
// hidden item's created answer is compared with the missing id's.
var sweepCreatedFields = sweepUncomparedField{"/id, /created_at and /ends_at of a write's 201 Created object",
	"the fresh id and times each of two creates makes of its own, so any two creates differ in them (sweepBlankCreatedFields)"}

// sweepBlankCreatedFields blanks top-level id, created_at and ends_at on a 201 Created JSON object
// so two independent creates (hidden vs missing) are compared on every other field.
func sweepBlankCreatedFields(body []byte) []byte {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	for _, field := range []string{"id", "created_at", "ends_at"} {
		if _, ok := obj[field]; ok {
			obj[field] = "<created>"
		}
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return encoded
}

// serveOn carries request through handler and answers what it answered, waiting through the shared
// wait, whose one bound is the test binary's deadline. rlsServer.serve is serveOn on its server.
func serveOn(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return testwait.Receive(t, request.Method+" "+request.URL.String()+" to answer", answered)
}

// probed is the mount's own chain on the world's server, as register builds it (routeHandler), with
// its handler wrapped so ran says it ran: the router test's handler probe, which here runs the
// handler too.
func (j *sweepJudge) probed(route apiRoute) (http.Handler, *atomic.Bool) {
	ran := &atomic.Bool{}
	handler := route.Handler
	route.Handler = func(w http.ResponseWriter, r *http.Request) {
		ran.Store(true)
		handler(w, r)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(route.Method+" "+route.Pattern, j.world.served.routeHandler(route))
	return mux, ran
}

// mount is the subtest of one mount for each of the five readers, who share the judge's world:
// each reader's call of the hidden item and of its missing twin, judged by (b) and (c),
// one reader after another, with the digest of TGT's rows read before the first reader's calls and
// after each reader's for a write (d), then the control's call (a). Every reader's requests are
// built before any reader sends one, so no build stands between one reader's digest after and the
// next reader's calls, and it is the next reader's digest before. A GET is built for each reader:
// a GET that writes is made a fresh row of its own for each call (freshGETValue). The readers of a
// write that names its item are sent one target, made fresh for the mount (sweepCall.hidden), each
// request with an Idempotency-Key of its own where it carries one (sweepSend.rekeyed): a reader's
// refused call changes no row of the target, a row of TGT's or one that holds sweepWord, and the
// digest after each reader's calls shows it; the control is then sent a target of its own, built
// after the readers' calls as each reader's world had it built. A write that names no item, which
// a reader may make (a project it creates), and one whose hidden item is no item a reader may not
// read (sweepNotHidden), which a reader's call may change, is built for each reader.
func (j *sweepJudge) mount(t *testing.T, mount string, build sweepRequest) {
	route, ok := j.routes[mount]
	if !ok {
		t.Fatalf("the world's server mounts no route %s", mount)
	}
	writes := route.Method != http.MethodGet || route.Read.Writes != readWritesNothing
	_, notHidden := sweepNotHidden[mount]
	built := time.Now()
	call := build(t, j.world)
	sends := make([]struct{ hidden, missing sweepSend }, len(sweepReaderRoles))
	sends[0].hidden, sends[0].missing = call.hidden(t), call.missing(t)
	oneTarget := route.Method != http.MethodGet && !notHidden && sends[0].hidden.id != ""
	for at := 1; at < len(sends); at++ {
		if oneTarget {
			sends[at].hidden, sends[at].missing = sends[0].hidden.rekeyed(), sends[0].missing.rekeyed()
		} else {
			sends[at].hidden, sends[at].missing = call.hidden(t), call.missing(t)
		}
	}
	j.spent.since("builds", built)
	var before sweepDigest
	if writes {
		j.settle(t)
		before = j.targetDigest(t)
	}
	for at, role := range sweepReaderRoles {
		reader, hidden, missing := j.world.readers[role], sends[at].hidden, sends[at].missing
		hiddenAnswer := j.serve(t, reader.present(t, hidden))
		missingAnswer := j.serve(t, reader.present(t, missing))
		judged := time.Now()
		report := fmt.Sprintf("%s as %s: the hidden item answered %s, the missing id %s", mount, reader.who, sweepAnswered(hiddenAnswer), sweepAnswered(missingAnswer))
		if reason, notHidden := sweepNotHidden[mount]; notHidden {
			report += " (not compared: " + reason + ")"
		} else if difference := sameAsMissing(hiddenAnswer, missingAnswer, hidden, missing, writes); difference != "" {
			t.Errorf("%s as %s: %s", mount, reader.who, difference)
		}
		for _, answer := range []struct {
			what     string
			response *httptest.ResponseRecorder
			send     sweepSend
		}{{"the hidden item's answer", hiddenAnswer, hidden}, {"the missing id's answer", missingAnswer, missing}} {
			if found := j.answerMarker(answer.response, answer.send); found != "" {
				t.Errorf("%s as %s: %s (%d) gives a marker of a hidden item: %s", mount, reader.who, answer.what, answer.response.Code, found)
			}
		}
		j.spent.since("masks and markers", judged)
		if writes {
			j.settle(t)
			after := j.targetDigest(t)
			report += fmt.Sprintf("; TGT's rows digest %s before and %s after", before.short(), after.short())
			if after.whole != before.whole {
				t.Errorf("%s as %s: TGT's rows changed under the reader's write (digest %s before, %s after; tables %v)",
					mount, reader.who, before.short(), after.short(), before.changed(after))
			}
			before = after
		}
		t.Log(report)
	}
	t.Log(mount + ": " + j.control(t, mount, route, call, writes))
}

// rekeyed is send with a fresh Idempotency-Key in place of the one it carries, and send itself
// where it carries none, so no answer the keyed layer stored for an earlier call stands in for this
// one.
func (s sweepSend) rekeyed() sweepSend {
	if s.header.Get(contracts.IdempotencyKeyHeader) == "" {
		return s
	}
	s.header = s.header.Clone()
	s.header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return s
}

// control is the control's call of the mount (a): its answer is the entry's status; a read's holds
// a marker of a hidden item once what the request sent is masked, or, for a read that names its
// item in the request, differs from the control's answer for the missing id, so the route serves
// the control the item it names; and a write's handler ran and its effect is read back as the
// owner. It answers the control's part of the report.
func (j *sweepJudge) control(t *testing.T, mount string, route apiRoute, call sweepCall, writes bool) string {
	t.Helper()
	built := time.Now()
	send := call.hidden(t)
	j.spent.since("builds", built)
	request := call.control.present(t, send)
	if !writes {
		answer := j.serve(t, request)
		report := fmt.Sprintf("the control (%s) answered %s", call.control.who, sweepAnswered(answer))
		if answer.Code != call.status {
			t.Errorf("%s: the control %s answered %d %s, want %d", mount, call.control.who, answer.Code, cutBody(answer.Body.String()), call.status)
			return report
		}
		if found := j.markerIn(sweepMask(answer.Body.String(), append(sweepSentValues(send), sweepPublicValues()...))); found != "" {
			return report + " holding " + found
		}
		if send.id != "" {
			twin := call.missing(t)
			twinAnswer := j.serve(t, call.control.present(t, twin))
			if sameAsMissing(answer, twinAnswer, send, twin, false) == "" {
				t.Errorf("%s: the control %s is answered for %s what it is answered for the missing id %s, %d %s: the route does not serve it the item, so the reader's answer proves nothing",
					mount, call.control.who, send.id, twin.id, answer.Code, cutBody(answer.Body.String()))
				return report
			}
			return report + fmt.Sprintf(" for %s and %s for the missing id: the route serves it the item it names", send.id, sweepAnswered(twinAnswer))
		}
		if reason, listed := sweepNoMarker[mount]; listed {
			return report + " with no marker (" + reason + ")"
		}
		t.Errorf("%s: the control %s answered %d with no marker of a hidden item beyond what it sent, so the reader's answer proves nothing: %s",
			mount, call.control.who, answer.Code, cutBody(answer.Body.String()))
		return report
	}
	chain, ran := j.probed(route)
	j.settle(t)
	before := j.effectDigest(t)
	called := time.Now()
	answer := serveOn(t, chain, request)
	j.spent.since("calls", called)
	j.settle(t)
	quiet := time.Now()
	awaitSettledDocuments(t, j.world.database)
	j.spent.since("quiet waits", quiet)
	after := j.effectDigest(t)
	report := fmt.Sprintf("the control (%s) answered %s", call.control.who, sweepAnswered(answer))
	if answer.Code != call.status {
		t.Errorf("%s: the control %s answered %d %s, want %d", mount, call.control.who, answer.Code, cutBody(answer.Body.String()), call.status)
		return report
	}
	if !ran.Load() {
		t.Errorf("%s: the control %s answered %d and the handler did not run", mount, call.control.who, answer.Code)
		return report
	}
	report += ", its handler ran"
	if reason, listed := sweepNoRowEffect[mount]; listed {
		if before.whole != after.whole {
			t.Errorf("%s: sweepNoRowEffect says the write changes no row (%s), and the control's write changed %v", mount, reason, before.changed(after))
		}
		return report + " and changed no row (" + reason + ")"
	}
	if before.whole == after.whole {
		t.Errorf("%s: the control %s answered %d and its write changed no row the owner reads (digest %s): the reader's refusal proves nothing",
			mount, call.control.who, answer.Code, before.short())
		return report
	}
	return report + fmt.Sprintf(" and changed %v (digest %s to %s)", before.changed(after), before.short(), after.short())
}

// sweepEventLogLimit is the page size the event log checks read each log with: each route's bound.
const sweepEventLogLimit = 1000

// eventLogs is (e) for reader: GET /api/v1/events/log and GET /api/v2/events, read whole, serve
// none of TGT's events, nor any event that holds a marker of a hidden item, and serve LIST's; and
// rlsOwner, who reads TGT, is served TGT's.
func (j *sweepJudge) eventLogs(t *testing.T, reader sweepCredential) {
	read := func(credential sweepCredential, version string) []json.RawMessage {
		t.Helper()
		var events []json.RawMessage
		for after := int64(0); ; {
			target := fmt.Sprintf("/api/v1/events/log?after=%d&limit=%d", after, sweepEventLogLimit)
			if version == "v2" {
				target = fmt.Sprintf("/api/v2/events?after=%d&limit=%d", after, sweepEventLogLimit)
			}
			response := j.world.serve(t, credential.present(t, sweepSend{method: http.MethodGet, target: target}))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s answered %d %s", target, credential.who, response.Code, cutBody(response.Body.String()))
			}
			var page []json.RawMessage
			if version == "v2" {
				page = decodeBody[struct {
					Items []json.RawMessage `json:"items"`
				}](t, response).Items
			} else {
				page = decodeBody[[]json.RawMessage](t, response)
			}
			events = append(events, page...)
			if len(page) < sweepEventLogLimit {
				return events
			}
			var last struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(page[len(page)-1], &last); err != nil || last.ID <= after {
				t.Fatalf("the last event of a page of %s holds no id past %d: %s", target, after, page[len(page)-1])
			}
			after = last.ID
		}
	}
	listedIssue := []byte(`"` + j.world.visible.listIssues[0] + `"`)
	for _, version := range []string{"v1", "v2"} {
		hidden, listed := 0, 0
		for _, event := range read(reader, version) {
			if found := j.markerIn(sweepMask(string(event), sweepPublicValues())); found != "" {
				hidden++
				if hidden <= 5 {
					t.Errorf("the %s event log serves %s an event that holds a marker of a hidden item: %s", version, reader.who, found)
				}
			}
			if bytes.Contains(event, listedIssue) {
				listed++
			}
		}
		if hidden > 5 {
			t.Errorf("the %s event log serves %s %d events that hold a marker of a hidden item", version, reader.who, hidden)
		}
		if listed == 0 {
			t.Errorf("the %s event log serves %s no event of %s, which it reads", version, reader.who, j.world.visible.listIssues[0])
		}
		owned := 0
		for _, event := range read(j.world.alice, version) {
			if j.markerIn(sweepMask(string(event), sweepPublicValues())) != "" {
				owned++
			}
		}
		if owned == 0 {
			t.Errorf("the %s event log serves %s no event of TGT, so the reader's log proves nothing", version, j.world.alice.who)
		}
		t.Logf("the %s event log serves %s %d events of %s and none of TGT's; it serves %s %d events holding a marker of a hidden item",
			version, reader.who, listed, sweepListed, j.world.alice.who, owned)
	}
}

// citingFeeds is (e) for the feeds of LIST-3, which holds rlsOwner's two deleted remarks that cite
// a row of no issue the reader may not read (guideCite, fileCite): GET /api/v1/issues/{key}/events
// and GET /api/v2/issues/{key}/events serve reader the remarks' events with no marker of a hidden
// item in any event, and serve rlsOwner, who reads both cited rows, a marker in them.
func (j *sweepJudge) citingFeeds(t *testing.T, reader sweepCredential) {
	w := j.world
	key := w.visible.listIssues[2]
	remarks := []string{w.hidden.guideCite, w.hidden.fileCite}
	for _, target := range []string{"/api/v1/issues/" + key + "/events?limit=200", "/api/v2/issues/" + key + "/events?limit=200"} {
		read := func(who sweepCredential) []json.RawMessage {
			t.Helper()
			response := w.serve(t, who.present(t, sweepSend{method: http.MethodGet, target: target}))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s answered %d %s", target, who.who, response.Code, cutBody(response.Body.String()))
			}
			if strings.HasPrefix(target, "/api/v2/") {
				return decodeBody[struct {
					Items []json.RawMessage `json:"items"`
				}](t, response).Items
			}
			return decodeBody[[]json.RawMessage](t, response)
		}
		// ofRemarks is how many of events are the remarks', and how many of those hold a marker of
		// a hidden item.
		ofRemarks := func(events []json.RawMessage) (remarked, marked int) {
			for _, event := range events {
				var header struct {
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				}
				if err := json.Unmarshal(event, &header); err != nil || !slices.Contains(remarks, header.Payload.ID) {
					continue
				}
				remarked++
				if j.markerIn(sweepMask(string(event), sweepPublicValues())) != "" {
					marked++
				}
			}
			return remarked, marked
		}
		served := read(reader)
		for _, event := range served {
			if found := j.markerIn(sweepMask(string(event), sweepPublicValues())); found != "" {
				t.Errorf("GET %s serves %s an event that holds a marker of a hidden item: %s", target, reader.who, found)
			}
		}
		readers, _ := ofRemarks(served)
		alices, marked := ofRemarks(read(w.alice))
		if readers == 0 || readers != alices {
			t.Errorf("GET %s serves %s %d events of the remarks citing hidden rows and %s %d, want the same number, more than none",
				target, reader.who, readers, w.alice.who, alices)
		}
		if marked == 0 {
			t.Errorf("GET %s serves %s no event of the remarks citing hidden rows that holds a marker of a hidden item, so the reader's feed proves nothing",
				target, w.alice.who)
		}
		t.Logf("GET %s serves %s %d events of the remarks citing hidden rows, none holding a marker; it serves %s %d, %d holding one",
			target, reader.who, readers, w.alice.who, alices, marked)
	}
}

// keptLists holds the kept list answers to reader's sight: rlsOwner reads LIST-1's issue events in
// each version first, which keeps her answer, and the reader's answer then counts the citations of
// LIST-1's ask that it may read, as its own GET /api/v1/asks/{id} counts them, not the citation of
// TGT's remark (seedMarkerRows) that rlsOwner's counts.
func (j *sweepJudge) keptLists(t *testing.T, reader sweepCredential) {
	w := j.world
	ask := w.visible.ask
	read := func(who sweepCredential, target string) *httptest.ResponseRecorder {
		t.Helper()
		response := w.serve(t, who.present(t, sweepSend{method: http.MethodGet, target: target}))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s answered %d %s", target, who.who, response.Code, cutBody(response.Body.String()))
		}
		return response
	}
	own := decodeBody[struct {
		Ask struct {
			ReferencedByCount *int `json:"referenced_by_count"`
		} `json:"ask"`
	}](t, read(reader, "/api/v1/asks/"+ask)).Ask.ReferencedByCount
	if own == nil {
		t.Fatalf("GET /api/v1/asks/%s as %s answers no referenced_by_count", ask, reader.who)
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + w.visible.listIssues[0] + "/events"
		alices := citedCount(t, target+" as "+w.alice.who, read(w.alice, target).Body.Bytes(), ask)
		readers := citedCount(t, target+" as "+reader.who, read(reader, target).Body.Bytes(), ask)
		if int(readers) != *own {
			t.Errorf("%s answers %s %v citations of %s's ask once %s read it, and the ask's own read counts %d for it: the kept answer is another sight's",
				target, reader.who, readers, w.visible.listIssues[0], w.alice.who, *own)
		}
		if alices != readers+1 {
			t.Errorf("%s counts %v citations of the ask for %s and %v for %s, want one more for %s, whose TGT remark cites it: the comparison proves nothing",
				target, alices, w.alice.who, readers, reader.who, w.alice.who)
		}
		t.Logf("%s, kept for %s, counts %v citations of the ask for %s, as its own read of the ask does, and %v for %s",
			target, w.alice.who, readers, reader.who, alices, w.alice.who)
	}
}

// sweepFamily is one family of mounts the sweep times apart: the GET rows of both versions, and the
// writes of each version. A world of a family sends perWorld of its mounts, the last one what is
// left, and the worlds run at once (sweepSlots): each write's setup makes its targets in TGT, and a
// world that grew with them would make each digest and each settle that reads the whole of it
// slower. The GET family's worlds are its reads' (reads): each holds the rows its controls' markers
// are read from (seedMarkerRows), and its first ends with the event logs (e), the feeds of the
// remarks that cite hidden rows (citingFeeds) and the kept lists.
type sweepFamily struct {
	name     string
	member   func(route apiRoute) bool
	perWorld int
	reads    bool
}

var sweepFamilies = []sweepFamily{
	{"GET", func(route apiRoute) bool { return route.Method == http.MethodGet }, 54, true},
	{"writes of /api/v1", func(route apiRoute) bool { return route.Method != http.MethodGet && route.Version == apiV1 }, 8, false},
	{"writes of /api/v2", func(route apiRoute) bool { return route.Method != http.MethodGet && route.Version == apiV2 }, 8, false},
}

// sweepReaderNames is each reader (sweepReaderRoles) by the short name its subtests carry.
var sweepReaderNames = map[string]string{
	sweepReaderRoles[0]: "bob",
	sweepReaderRoles[1]: "liam",
	sweepReaderRoles[2]: "bob's token",
	sweepReaderRoles[3]: "LIST's session",
	sweepReaderRoles[4]: "the shared token",
}

// sweepMountRows is the subtest of each mount for each reader, by family. A family's mounts are
// dealt to worlds, clones of sweep-full, perWorld to a world, and the five readers share each
// world: each mount is sent by one reader after another and then by its control, in the table's
// order (sweepJudge.mount), so the digest of TGT's rows around one reader's calls holds no other
// call's write. Each world first shows that digest moves on a known change. A world shared so
// judges each reader as a world of its own would, in every family:
//   - A reader's two calls, of the hidden item and of its missing twin, follow one another, so
//     whatever the calls before them left in the world, another reader's among them, both read it.
//   - No reader's call leaves another reader a marker to be answered: the digest after each
//     reader's calls of a write, and of a GET that writes, shows they changed none of TGT's rows,
//     among them the target the readers of a write share, made fresh for the mount
//     (sweepJudge.mount), and a GET that writes is sent by each reader for a row of its own; a read
//     writes no row but those readWritesNothing names, of which a search's record is the one that
//     names TGT, and the window the search records' read names leaves it out
//     (sweepWorld.searchedFrom).
//   - The control is sent a target of its own after the readers, so no reader reads its change,
//     and its write is in the world every later mount's readers are sent, as it was in a reader's
//     own world.
//
// The worlds of every family run at once, as many as slots holds, each a subtest that a goroutine
// of its own runs rather than a parallel subtest, so none waits for the test binary's -parallel
// slots, which the package's other tests hold too. Each world's access service account is service.
func sweepMountRows(t *testing.T, slots sweepSlots, service *sweepAccessService) {
	table := sweepMounts(t)
	requests := sweepRequests()
	routes := map[string]apiRoute{}
	for _, route := range readOnlyTable() {
		routes[route.Method+" "+route.Pattern] = route
	}
	var families sync.WaitGroup
	for _, family := range sweepFamilies {
		var mounts []string
		for _, mount := range table.routes {
			if family.member(routes[mount]) {
				mounts = append(mounts, mount)
			}
		}
		families.Go(func() {
			t.Run(family.name, func(t *testing.T) {
				began := time.Now()
				t.Cleanup(func() {
					t.Logf("the family %s: %d mounts for each of %d readers, %d to a world, in %s, seeding included", family.name, len(mounts),
						len(sweepReaderRoles), family.perWorld, time.Since(began).Round(time.Millisecond))
				})
				var worlds sync.WaitGroup
				for first := 0; first < len(mounts); first += family.perWorld {
					last := min(first+family.perWorld, len(mounts))
					worlds.Go(func() {
						slots.run(t, fmt.Sprintf("world of mounts %d to %d", first+1, last), func(t *testing.T) {
							world := newSweepWorldOn(t, sweepWorldOptions{full: true, recordWrites: true, service: service})
							if family.reads {
								world.seedMarkerRows(t)
							}
							judge := newSweepJudge(t, world)
							for _, mount := range mounts[first:last] {
								t.Run(mount, func(t *testing.T) { judge.mount(t, mount, sweepBuilder(t, requests, mount)) })
							}
							if family.reads && first == 0 {
								for _, check := range []struct {
									name  string
									judge func(*testing.T, sweepCredential)
								}{{"event logs", judge.eventLogs}, {"citing feeds", judge.citingFeeds}, {"kept lists", judge.keptLists}} {
									t.Run(check.name, func(t *testing.T) {
										for _, role := range sweepReaderRoles {
											t.Run(sweepReaderNames[role], func(t *testing.T) { check.judge(t, world.readers[role]) })
										}
									})
								}
							}
							judge.requireWhole(t)
						})
					})
				}
				worlds.Wait()
			})
		})
	}
	families.Wait()
}

// sweepMarkerWrites are the writes whose rows give the GETs that list a caller's own rows, and the
// deploys of a repository, a row of TGT's to answer rlsOwner, which sweep-full holds none of: each
// GET's control then holds a marker. Each is the write's own entry of sweepRequests, sent as its
// control, on a target its setup makes in TGT.
var sweepMarkerWrites = map[string]string{
	"POST /api/v1/deploys":                     "GET /api/v1/deploys and GET /api/v2/deploys read the deploys of TGT's repository",
	"PUT /api/v1/me/agents/{session_id}/state": "GET /api/v1/me/agents/state reads rlsOwner's pin of " + sweepTargetSession,
	"PUT /api/v1/me/issues/{key}/state":        "GET /api/v1/me/state reads rlsOwner's state of a TGT issue",
	"POST /api/v1/asks/{id}/answer":            "GET /api/v1/me/answers and GET /api/v2/me/answers read rlsOwner's answer to an ask of TGT",
	"PATCH /api/v2/me/marks/{kind}/{id}":       "GET /api/v2/me/marks reads rlsOwner's mark of a TGT issue",
	"POST /api/v1/projects/{key}/results":      "GET /api/v1/projects/{key}/results reads TGT's spec check results at the commit the CI job's token names",
}

// seedMarkerRows writes, on a world of the mount rows, the rows of sweepMarkerWrites, each as its
// control sends it; on TGT-1, the rows the GETs of TGT-1 and of its spec read that sweep-full holds
// none of (a decisions document, a session subscribed, a question on the spec); rlsOwner's search,
// whose record GET /api/v1/search-records lists; and rlsOwner's remark on TGT-1 that cites
// LIST-1's ask, which keptLists counts.
func (w *sweepWorld) seedMarkerRows(t *testing.T) {
	t.Helper()
	for _, mount := range slices.Sorted(maps.Keys(sweepMarkerWrites)) {
		build, ok := sweepRequests()[mount]
		if !ok {
			t.Fatalf("sweepRequests holds no %s, which seeds the row %s", mount, sweepMarkerWrites[mount])
		}
		call := build(t, w)
		if answer := w.serve(t, call.control.present(t, call.hidden(t))); answer.Code != call.status {
			t.Fatalf("seed the row %s: %s as %s answered %d %s, want %d", sweepMarkerWrites[mount], mount, call.control.who,
				answer.Code, cutBody(answer.Body.String()), call.status)
		}
	}
	first := w.hidden.issues[0]
	w.tour.issueDocument(t, first, "decisions.md", "## Keep the "+sweepWord+"decision\n\nThe sweep keeps the "+sweepWord+"decision.\n")
	w.tour.subscribeToIssue(t, first)
	// A question block of TGT-1's spec, and the ask that settles it, which GET
	// /api/v1/references/questions maps, written as TestTheQuestionMapRouteAnswersEverySourceKind
	// writes them.
	if _, err := w.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1::uuid, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
	`, w.hidden.spec, "# Spec\n\n:::ask{#q1}\nDoes the "+sweepWord+"question hold?\n:::\n"); err != nil {
		t.Fatalf("write a question block into %s's spec: %v", first, err)
	}
	question := uuid.NewString()
	if _, err := w.database.Pool.Exec(context.Background(), `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, $3, $4::uuid, 'q1')
	`, question, first, "Does the "+sweepWord+"question hold?", w.hidden.spec); err != nil {
		t.Fatalf("write the ask of the question block of %s's spec: %v", first, err)
	}
	seedAskOpenedEvent(t, w.database, first, question)
	// A search of TGT, whose record is TGT's (searchRecord says why a search of no project is not).
	w.asOK(t, rlsOwner, http.MethodGet, "/api/v2/search-results?"+url.Values{"q": {"The " + sweepWord + "record search"}, "project": {sweepTarget}}.Encode(), nil, http.StatusOK)
	createThreadComment(t, w.handler, first, map[string]any{
		"body": "The " + sweepWord + "count remark cites dispatch://" + w.visible.listIssues[0] + "/ask/" + w.visible.ask + ".",
	}, rlsOwner)
	w.awaitWork(t)
}

// md5Sum is the MD5 of text, which the digests are compared by and never trusted with a secret.
func md5Sum(text string) [16]byte { return md5.Sum([]byte(text)) }
