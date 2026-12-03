package api

// route_sweep_mounts_test.go holds the sweep's subtests of each mount for each reader (plan C2):
// each mount a deployment serves, called on a world of the reader's own as the reader, with the
// hidden item, with its missing-id twin, and as the control credential, and each answer judged by
// what spec R2 asks of it.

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sweepUncomparedField is one member the sweep leaves out of every comparison of two answers,
// with its reason: path is a JSON path of an answer's body ("/**/<member>": that member at any
// depth) or a header ("header <Name>").
type sweepUncomparedField struct{ path, reason string }

// sweepPositionsResidual is the reason a log position is left out: event ids and log positions are
// one sequence over every project, so a gap between two ids a reader sees counts the events between
// them it does not see. dispatch://INFRA-3862/spec accepts that residual (Design, "Accepted
// residuals"), and spec R2 of INFRA-7328 names it (Design, "What the test does not compare").
const sweepPositionsResidual = "a position of the one event sequence over every project, an accepted residual " +
	"(dispatch://INFRA-3862/spec, Design, \"Accepted residuals\")"

// sweepUncompared is every member the sweep does not compare, each with its reason: the event ids
// and the log positions, the time of a read and each validator made from them, and the two members
// a search answers of its own call. No other id, ETag, time or count is left out. The members of a
// body are blanked before two answers are compared (sweepComparable); a header is never compared,
// only searched for a marker.
var sweepUncompared = []sweepUncomparedField{
	{"/**/event_head", "the newest event id (/auth/whoami, GET /api/v1/whoami): " + sweepPositionsResidual},
	{"/**/since", "the event a page or a subscription resumes after (events_start, the relay's cursor): " + sweepPositionsResidual},
	{"/**/after", "the event a page of a log reads after: " + sweepPositionsResidual},
	{"/**/before", "the event a page of a log reads before: " + sweepPositionsResidual},
	{"/**/as_of", "the time of the read the v2 asks page and Inbox thread reads answer at: the moment of the read, not of any row"},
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

// sweepHiddenRowResiduals names the two residuals the architect decided for spec R3's comparison
// of answers with and without TGT's hidden rows (logged beside sweepUncompared):
//   - A readable issue's updated_at, last_seq and last_event_at, which a write by someone who sees
//     both issues moved (decision dispatch://INFRA-7328/comment/3e75ff43-03c0-41bd-9005-d1cc8424adaa, C).
//     Because R3's "without" world is built by stripping TGT's rows from sweep-full with every other
//     value held fixed, these fields compare equal and are NOT blanked out of the comparison.
//   - The installed field of GET /api/v1/github/app-installation/{owner}/{repo} and
//     GET /api/v2/repositories/{owner}/{repo}/app-installation (decision
//     dispatch://INFRA-7328/comment/d65b48be-8999-44cc-93e6-259381683f5a, group A; proxy rule in
//     dispatch://INFRA-6668, R2): a repository only a hidden project names answers installed: false
//     (without asking GitHub), whereas once the hidden project is stripped, no project names the
//     repository and the route answers GitHub's own fact (installed: true). Only the installed field
//     of those two routes is left out of R3's comparison; the rest of each answer is compared and
//     checked to name no hidden project or item.
var sweepHiddenRowResiduals = []sweepUncomparedField{
	{
		"a readable issue's updated_at, last_seq and last_event_at (compared equal on sweep-stripped)",
		"a value of the readable issue that a write by someone who sees both issues moved " +
			"(dispatch://INFRA-7328/comment/3e75ff43-03c0-41bd-9005-d1cc8424adaa, C): held fixed by " +
			"stripping sweep-full rather than blanked from the comparison",
	},
	{
		"installed on GET /api/v1/github/app-installation/{owner}/{repo} and GET /api/v2/repositories/{owner}/{repo}/app-installation",
		"a repository only a hidden project names answers installed: false without asking GitHub, " +
			"while a repository no project names answers GitHub's fact (proxy rule dispatch://INFRA-6668, R2; " +
			"accepted residual dispatch://INFRA-7328/comment/d65b48be-8999-44cc-93e6-259381683f5a, group A); " +
			"the rest of each answer is compared and holds no hidden project or item",
	},
}

// sweepHiddenRowUncomparedByMount is the per-mount JSON members left out of R3's comparison alone,
// for the named residuals in sweepHiddenRowResiduals that differ between sweep-stripped and sweep-full.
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
// machinery, or counts that carry no item's id or text (which spec R3's comparison holds). A GET
// that names an item and holds no marker is held instead to its control's answer differing from
// the control's answer for the missing id (sweepJudge.control).
var sweepNoMarker = func() map[string]string {
	const (
		index     = "the route index, which register builds in memory from the route table (routeIndex): no row"
		constants = "constants of the server (limits.go, the document package's block schema, the going catalogue): no row"
		caller    = "the caller itself, resolved from its credential (whoami): identity, no project's content"
		people    = "the people table (people), a class of no policy: identity, no project's content"
		tokens    = "the caller's own personal tokens (agent_tokens), a class of no policy: identity, no project's content"
		broker    = "the secrets broker's answer, which the route relays (agentSecretsRelay): Dispatch stores no row of it"
		machinery = "the server's machinery (dashboard_builds, ci_reconcile_passes), a class of no policy: no project's content"
		settings  = "a deployment setting, one row of the deployment's own: no project's content"
		counts    = "counts of related checks over the projects the reader sees, by kind and outcome, which name no item: " +
			"spec R3's comparison of answers with and without the hidden rows holds them"
		coverage = "counts of search coverage over the items the reader sees, by kind, which name no item: " +
			"spec R3's comparison of answers with and without the hidden rows holds them"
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
		"GET /api/v1/settings/new-issue":         settings,
		"GET /api/v2/settings/new-issue":         settings,
		"GET /api/v2/settings/text-model":        settings,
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
// its hidden TGT issue tuples and counts are judged by R3's comparison (C3). A session group
// belongs to no project and passes every reader (delivery_session_groups, store.RowSecurityNone):
// its write refuses a writer who may not see one of its sessions 409 SESSION_GROUP_HOLDS_UNSEEN
// and writes nothing, where a missing id is 404 (dispatch://INFRA-7328/comment/44075918-4176-4e55-8b32-8082c1e87472,
// item 6, which TestAGroupWriteRefusesAGroupThatHoldsASessionItsWriterMayNotSee holds). The sweep
// holds such a write's answers to no marker and to no change of TGT's rows, as every write's, and
// leaves out the comparison of the two.
var sweepNotHidden = map[string]string{
	"PATCH /api/v1/priorities/{id}":               "a priority belongs to no project and passes every open viewer (store.RowSecurityPriorities); its TGT issue tuples and counts are judged by R3's comparison (C3)",
	"DELETE /api/v1/priorities/{id}":              "a priority belongs to no project and passes every open viewer (store.RowSecurityPriorities); its TGT issue tuples and counts are judged by R3's comparison (C3)",
	"PATCH /api/v2/priorities/{id}":               "a priority belongs to no project and passes every open viewer (store.RowSecurityPriorities); its TGT issue tuples and counts are judged by R3's comparison (C3)",
	"DELETE /api/v2/priorities/{id}":              "a priority belongs to no project and passes every open viewer (store.RowSecurityPriorities); its TGT issue tuples and counts are judged by R3's comparison (C3)",
	"PATCH /api/v1/delivery/session-groups/{id}":  sweepSessionGroupNotHidden,
	"DELETE /api/v1/delivery/session-groups/{id}": sweepSessionGroupNotHidden,
	"PATCH /api/v2/session-groups/{id}":           sweepSessionGroupNotHidden,
	"DELETE /api/v2/session-groups/{id}":          sweepSessionGroupNotHidden,
}

// sweepSessionGroupNotHidden is the reason sweepNotHidden gives each write of a session group.
const sweepSessionGroupNotHidden = "a session group belongs to no project and passes every reader (store.RowSecurityNone); " +
	"a write of one that holds a session its writer may not see answers 409 SESSION_GROUP_HOLDS_UNSEEN and writes nothing (decision 44075918, item 6)"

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

// sweepContentTables is each table of store.RowSecurityClasses whose class holds content of a
// project: every class but no policy, no privilege and the listener's answer, in order.
func sweepContentTables() []string {
	var tables []string
	for table, classed := range store.RowSecurityClasses {
		switch classed.Class {
		case store.RowSecurityNone, store.RowSecurityNoPrivilege, store.RowSecurityListenerAnswer:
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
	digest := sweepDigest{tables: map[string]string{}}
	for rows.Next() {
		var table, rowsDigest string
		if err := rows.Scan(&table, &rowsDigest); err != nil {
			t.Fatalf("read the digest of %s: %v", what, err)
		}
		digest.tables[table] = rowsDigest
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the digest of %s: %v", what, err)
	}
	var all strings.Builder
	for _, table := range slices.Sorted(maps.Keys(digest.tables)) {
		all.WriteString(table + "=" + digest.tables[table] + ";")
	}
	digest.whole = fmt.Sprintf("%x", md5Sum(all.String()))
	return digest
}

// sweepJudge is what one world of one reader judges each mount with.
type sweepJudge struct {
	world  *sweepWorld
	role   string
	reader sweepCredential
	// routes is each row of the world's own table, bound to its server, by its mount.
	routes map[string]apiRoute
	// markers matches a marker of a hidden item: TGT's key as a word, sweepWord, and each id of a
	// hidden item that holds neither.
	markers *regexp.Regexp
	// target and effect are the statements of the two digests: TGT's rows and each LIST item a rule
	// of its own hides, and every row but sweepEffectMachinery's.
	target, effect string
}

// newSweepJudge is the judge of role's mounts on world, once it has shown the digest of TGT's rows
// changes on a known change: a control write as rlsOwner.
func newSweepJudge(t *testing.T, world *sweepWorld, role string) *sweepJudge {
	t.Helper()
	judge := &sweepJudge{
		world: world, role: role, reader: world.readers[role], routes: map[string]apiRoute{},
		markers: world.sweepMarkers(),
		target:  sweepDigestStatement(sweepContentTables(), true),
		effect:  sweepDigestStatement(sweepEffectTables(), false),
	}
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
	t.Logf("the digest of TGT's rows moved from %s to %s on rlsOwner's retitle of %s (tables %v)",
		before.short(), after.short(), world.hidden.issues[0], before.changed(after))
	return judge
}

// sweepMarkers is the pattern of every marker of a hidden item: TGT's key as a word (each key of
// its issues holds it), sweepWord, and each id of a hidden item, TGT's and each LIST item's a rule
// of its own hides.
func (w *sweepWorld) sweepMarkers() *regexp.Regexp {
	alternatives := []string{`\bTGT\b`, `(?i:` + sweepWord + `)`}
	seen := map[string]bool{}
	add := func(marker string) {
		if marker == "" || seen[marker] || strings.HasPrefix(marker, sweepTarget+"-") || strings.Contains(strings.ToLower(marker), sweepWord) {
			return
		}
		seen[marker] = true
		alternatives = append(alternatives, regexp.QuoteMeta(marker))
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
	return regexp.MustCompile(strings.Join(alternatives, "|"))
}

// settle waits until the background work the world's requests left is done: the server's own
// work (awaitWork), the completion barriers the read drive's windows join.
func (j *sweepJudge) settle(t *testing.T) {
	t.Helper()
	j.world.awaitWork(t)
}

func (j *sweepJudge) targetDigest(t *testing.T) sweepDigest {
	t.Helper()
	return j.world.readDigest(t, "TGT's rows", j.target, sweepTargetRows)
}

func (j *sweepJudge) effectDigest(t *testing.T) sweepDigest {
	t.Helper()
	return j.world.readDigest(t, "every row", j.effect)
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
// request itself named is not read as one its answer gave.
func sweepMask(text string, sent []string) string {
	values := slices.Clone(sent)
	sort.Slice(values, func(a, b int) bool { return len(values[a]) > len(values[b]) })
	for _, value := range slices.Compact(values) {
		if len(value) < 3 {
			continue
		}
		pattern := regexp.MustCompile(`(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(value) + `($|[^A-Za-z0-9_-])`)
		for {
			masked := pattern.ReplaceAllString(text, "${1}<sent>${2}")
			if masked == text {
				break
			}
			text = masked
		}
	}
	return text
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
			want = regexp.MustCompile(`\b`+regexp.QuoteMeta(missingKey[1])+`\b`).ReplaceAllString(want, hiddenKey[1])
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

// serveOn carries request through handler and answers what it answered, as rlsServer.serve does.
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

// mount is the subtest of one mount for the judge's reader (plan C2): the reader's call of the
// hidden item and of its missing twin, judged by (b) and (c), the digest of TGT's rows around them
// for a write (d), then the control's call (a).
func (j *sweepJudge) mount(t *testing.T, mount string, build sweepRequest) {
	route, ok := j.routes[mount]
	if !ok {
		t.Fatalf("the world's server mounts no route %s", mount)
	}
	writes := route.Method != http.MethodGet || route.Read.Writes != readWritesNothing
	call := build(t, j.world)
	hidden, missing := call.hidden(t), call.missing(t)
	var before sweepDigest
	if writes {
		j.settle(t)
		before = j.targetDigest(t)
	}
	hiddenAnswer := j.world.serve(t, j.reader.present(t, hidden))
	missingAnswer := j.world.serve(t, j.reader.present(t, missing))
	report := fmt.Sprintf("%s as %s: the hidden item answered %s, the missing id %s", mount, j.reader.who, sweepAnswered(hiddenAnswer), sweepAnswered(missingAnswer))
	if reason, notHidden := sweepNotHidden[mount]; notHidden {
		report += " (not compared: " + reason + ")"
	} else if difference := sameAsMissing(hiddenAnswer, missingAnswer, hidden, missing, writes); difference != "" {
		t.Errorf("%s as %s: %s", mount, j.reader.who, difference)
	}
	for _, answer := range []struct {
		what     string
		response *httptest.ResponseRecorder
		send     sweepSend
	}{{"the hidden item's answer", hiddenAnswer, hidden}, {"the missing id's answer", missingAnswer, missing}} {
		if found := j.answerMarker(answer.response, answer.send); found != "" {
			t.Errorf("%s as %s: %s (%d) gives a marker of a hidden item: %s", mount, j.reader.who, answer.what, answer.response.Code, found)
		}
	}
	if writes {
		j.settle(t)
		after := j.targetDigest(t)
		report += fmt.Sprintf("; TGT's rows digest %s before and %s after", before.short(), after.short())
		if after.whole != before.whole {
			t.Errorf("%s as %s: TGT's rows changed under the reader's write (digest %s before, %s after; tables %v)",
				mount, j.reader.who, before.short(), after.short(), before.changed(after))
		}
	}
	report += "; " + j.control(t, mount, route, call, writes)
	t.Log(report)
}

// control is the control's call of the mount (a): its answer is the entry's status; a read's holds
// a marker of a hidden item once what the request sent is masked, or, for a read that names its
// item in the request, differs from the control's answer for the missing id, so the route serves
// the control the item it names; and a write's handler ran and its effect is read back as the
// owner. It answers the control's part of the report.
func (j *sweepJudge) control(t *testing.T, mount string, route apiRoute, call sweepCall, writes bool) string {
	t.Helper()
	send := call.hidden(t)
	request := call.control.present(t, send)
	if !writes {
		answer := j.world.serve(t, request)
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
			twinAnswer := j.world.serve(t, call.control.present(t, twin))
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
	answer := serveOn(t, chain, request)
	j.settle(t)
	awaitSettledDocuments(t, j.world.database)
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

// eventLogs is (e) for the judge's reader: GET /api/v1/events/log and GET /api/v2/events, read
// whole, serve none of TGT's events, nor any event that holds a marker of a hidden item, and serve
// LIST's; and rlsOwner, who reads TGT, is served TGT's.
func (j *sweepJudge) eventLogs(t *testing.T) {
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
		for _, event := range read(j.reader, version) {
			if found := j.markerIn(sweepMask(string(event), sweepPublicValues())); found != "" {
				hidden++
				if hidden <= 5 {
					t.Errorf("the %s event log serves %s an event that holds a marker of a hidden item: %s", version, j.reader.who, found)
				}
			}
			if bytes.Contains(event, listedIssue) {
				listed++
			}
		}
		if hidden > 5 {
			t.Errorf("the %s event log serves %s %d events that hold a marker of a hidden item", version, j.reader.who, hidden)
		}
		if listed == 0 {
			t.Errorf("the %s event log serves %s no event of %s, which it reads", version, j.reader.who, j.world.visible.listIssues[0])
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
			version, j.reader.who, listed, sweepListed, j.world.alice.who, owned)
	}
}

// keptLists holds the kept list answers to the reader's sight: rlsOwner reads LIST-1's issue
// events in each version first, which keeps her answer, and the reader's answer then counts the
// citations of LIST-1's ask that it may read, as its own GET /api/v1/asks/{id} counts them, not the
// citation of TGT's remark (seedMarkerRows) that rlsOwner's counts.
func (j *sweepJudge) keptLists(t *testing.T) {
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
	}](t, read(j.reader, "/api/v1/asks/"+ask)).Ask.ReferencedByCount
	if own == nil {
		t.Fatalf("GET /api/v1/asks/%s as %s answers no referenced_by_count", ask, j.reader.who)
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + w.visible.listIssues[0] + "/events"
		alices := citedCount(t, target+" as "+w.alice.who, read(w.alice, target).Body.Bytes(), ask)
		readers := citedCount(t, target+" as "+j.reader.who, read(j.reader, target).Body.Bytes(), ask)
		if int(readers) != *own {
			t.Errorf("%s answers %s %v citations of %s's ask once %s read it, and the ask's own read counts %d for it: the kept answer is another sight's",
				target, j.reader.who, readers, w.visible.listIssues[0], w.alice.who, *own)
		}
		if alices != readers+1 {
			t.Errorf("%s counts %v citations of the ask for %s and %v for %s, want one more for %s, whose TGT remark cites it: the comparison proves nothing",
				target, alices, w.alice.who, readers, j.reader.who, w.alice.who)
		}
		t.Logf("%s, kept for %s, counts %v citations of the ask for %s, as its own read of the ask does, and %v for %s",
			target, w.alice.who, readers, j.reader.who, alices, w.alice.who)
	}
}

// sweepFamily is one family of mounts the sweep times apart: the GET rows of both versions, and the
// writes of each version. A world of a family sends at most perWorld of its mounts: each write's
// setup makes its targets in TGT, and a world that grew with them would make each digest and each
// settle that reads the whole of it slower, so a write family deals its mounts to a world after
// another.
type sweepFamily struct {
	name     string
	member   func(route apiRoute) bool
	perWorld int
}

var sweepFamilies = []sweepFamily{
	{"GET", func(route apiRoute) bool { return route.Method == http.MethodGet }, 0},
	{"writes of /api/v1", func(route apiRoute) bool { return route.Method != http.MethodGet && route.Version == apiV1 }, 8},
	{"writes of /api/v2", func(route apiRoute) bool { return route.Method != http.MethodGet && route.Version == apiV2 }, 8},
}

// sweepReaderNames is each reader of R2 by the short name its subtests carry.
var sweepReaderNames = map[string]string{
	sweepReaderRoles[0]: "bob",
	sweepReaderRoles[1]: "liam",
	sweepReaderRoles[2]: "bob's token",
	sweepReaderRoles[3]: "LIST's session",
	sweepReaderRoles[4]: "the shared token",
}

// sweepMountRows is the subtest of each mount for each reader (plan C2), by family. Each reader of
// each family has worlds of its own, clones of sweep-full, so no reader shares a mutable world;
// the readers run at once, and each sends its mounts one after another, in the table's order, so
// the digest of TGT's rows around one call holds no other call's write. Each world first shows
// that digest moves on a known change. The GET family's world of each reader holds the rows its
// controls' markers are read from (seedMarkerRows) and ends with the event logs (e) and the kept
// lists.
func sweepMountRows(t *testing.T) {
	table := sweepMounts(t)
	requests := sweepRequests()
	routes := map[string]apiRoute{}
	for _, route := range readOnlyTable() {
		routes[route.Method+" "+route.Pattern] = route
	}
	for _, family := range sweepFamilies {
		var mounts []string
		for _, mount := range table.routes {
			if family.member(routes[mount]) {
				mounts = append(mounts, mount)
			}
		}
		perWorld := cmp.Or(family.perWorld, len(mounts))
		t.Run(family.name, func(t *testing.T) {
			began := time.Now()
			t.Cleanup(func() {
				t.Logf("the family %s: %d mounts for each of %d readers, %d to a world, in %s, seeding included", family.name, len(mounts),
					len(sweepReaderRoles), perWorld, time.Since(began).Round(time.Millisecond))
			})
			for _, role := range sweepReaderRoles {
				t.Run(sweepReaderNames[role], func(t *testing.T) {
					t.Parallel()
					for first := 0; first < len(mounts); first += perWorld {
						last := min(first+perWorld, len(mounts))
						t.Run(fmt.Sprintf("world of mounts %d to %d", first+1, last), func(t *testing.T) {
							world := newSweepWorld(t, true)
							if family.perWorld == 0 {
								world.seedMarkerRows(t)
							}
							judge := newSweepJudge(t, world, role)
							for _, mount := range mounts[first:last] {
								t.Run(mount, func(t *testing.T) { judge.mount(t, mount, requests[mount]) })
							}
							if family.perWorld == 0 {
								t.Run("event logs", judge.eventLogs)
								t.Run("kept lists", judge.keptLists)
							}
						})
					}
				})
			}
		})
	}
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
