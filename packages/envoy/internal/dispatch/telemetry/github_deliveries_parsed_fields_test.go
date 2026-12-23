package telemetry_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// parsedFieldsVersion is the migration that gives events.github_deliveries the fields a reader of
// GitHub's pull request and review deliveries parses from each payload, as MATERIALIZED columns.
const parsedFieldsVersion = 20261223092457

// parsedFieldsSection is REFERENCE.md's section that gives the migration's one-time step.
const parsedFieldsSection = "## GitHub's parsed pull request and review fields"

// parsedFields are the migration's columns: each column's name and type, set, the condition under
// which a row holds another value than the one the parse gives where the payload lacks the field,
// and the live parse it equals, the expression its reader used over the stored payload before the
// columns.
var parsedFields = []struct{ name, typ, set, parse string }{
	{"state", "LowCardinality(String)", "state != ''", "lower(JSONExtractString(payload, 'state'))"},
	{"merged", "Bool", "merged", "toBool(JSONExtractString(payload, 'merged') = 'true')"},
	{"head_sha", "String", "head_sha != ''", "JSONExtractString(payload, 'head_sha')"},
	{"head_ref", "String", "head_ref != ''", "JSONExtractString(payload, 'head_ref')"},
	{"base_ref", "LowCardinality(String)", "base_ref != ''", "JSONExtractString(payload, 'base_ref')"},
	{"merge_commit_sha", "String", "merge_commit_sha != ''", "JSONExtractString(payload, 'merge_commit_sha')"},
	{"review_id", "UInt64", "review_id != 0", "if(kind = 'review', toUInt64OrZero(JSONExtractString(payload, 'review_id')), toUInt64(0))"},
	{"review_state", "LowCardinality(String)", "review_state != ''", "if(kind = 'review', lower(JSONExtractString(payload, 'state')), '')"},
	{"commit_id", "String", "commit_id != ''", "JSONExtractString(payload, 'commit_id')"},
	{"author", "LowCardinality(String)", "author != ''", "JSONExtractString(payload, 'author')"},
	{"submitted_at", "Nullable(DateTime64(3, 'UTC'))", "isNotNull(submitted_at)", "parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'submitted_at'), 3, 'UTC')"},
}

// parsedFieldsDeliveries are envelopes of GitHub's lane of acme/widgets, each delivery and event id
// tag-<name>. The listener's: a pull request opened, the same closed and merged, a review
// submitted (GitHub's state in upper case), a review dismissed, which names no submitted_at, a
// finished check run, and an issue opened, whose state is no pull request's. Then three whose
// payload is none of the listener's: one that is not JSON, a JSON object whose fields are of other
// types (a number state, a JSON true merged, a null head_sha, a review_id and a submitted_at that
// do not parse, an array author, an object base_ref), and a JSON array.
func parsedFieldsDeliveries(t *testing.T, tag string) []contracts.Envelope {
	t.Helper()
	repository := githubRepository{owner: "acme", name: "widgets", id: 1296269, node: "MDEwOlJlcG9zaXRvcnkxMjk2MjY5"}
	pullRequest := func(state string, merged bool) map[string]any {
		pull := map[string]any{
			"number": float64(7), "title": "Add the widget", "state": state, "merged": merged, "draft": false,
			"html_url": "https://github.com/acme/widgets/pull/7", "user": map[string]any{"login": "octocat"},
			"head":       map[string]any{"sha": "1111111111111111111111111111111111111111", "ref": "widget", "repo": map[string]any{"full_name": "acme/widgets"}},
			"base":       map[string]any{"ref": "main"},
			"updated_at": "2026-12-22T09:00:00Z",
		}
		if merged {
			pull["merge_commit_sha"] = "3333333333333333333333333333333333333333"
			pull["merged_at"] = "2026-12-22T10:00:00Z"
		}
		return pull
	}
	deliveries := []struct {
		name, event string
		body        map[string]any
	}{
		{"opened", "pull_request", map[string]any{"action": "opened", "number": float64(7), "pull_request": pullRequest("open", false)}},
		{"merged", "pull_request", map[string]any{"action": "closed", "number": float64(7), "pull_request": pullRequest("closed", true)}},
		{"approved", "pull_request_review", map[string]any{"action": "submitted", "pull_request": pullRequest("open", false), "review": map[string]any{
			"id": float64(70), "state": "APPROVED", "body": "", "submitted_at": "2026-12-22T09:30:00Z", "html_url": "https://github.com/acme/widgets/pull/7#pullrequestreview-70",
			"user": map[string]any{"login": "hubot"}, "commit_id": "1111111111111111111111111111111111111111",
		}}},
		{"dismissed", "pull_request_review", map[string]any{"action": "dismissed", "pull_request": pullRequest("open", false), "review": map[string]any{
			"id": float64(71), "state": "dismissed", "body": "", "html_url": "https://github.com/acme/widgets/pull/7#pullrequestreview-71",
			"user": map[string]any{"login": "monalisa"}, "commit_id": "2222222222222222222222222222222222222222",
		}}},
		{"check", "check_run", map[string]any{"action": "completed", "check_run": map[string]any{
			"name": "build", "status": "completed", "conclusion": "success", "head_sha": "4444444444444444444444444444444444444444",
			"app": map[string]any{"slug": "github-actions"}, "pull_requests": []any{}, "check_suite": map[string]any{"head_branch": "main"},
			"details_url": "https://github.com/acme/widgets/actions/runs/11/job/22",
		}}},
		{"issue", "issues", map[string]any{"action": "opened", "issue": map[string]any{
			"number": float64(8), "title": "A bug", "state": "open", "body": "", "html_url": "https://github.com/acme/widgets/issues/8",
			"user": map[string]any{"login": "octocat"},
		}}},
	}
	var envelopes []contracts.Envelope
	for _, delivery := range deliveries {
		delivery.body["repository"] = repository.body()
		delivery.body["sender"] = map[string]any{"login": "octocat"}
		id := tag + "-" + delivery.name
		published := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: delivery.event, Delivery: id, EventID: id, Body: delivery.body}, "@legion")
		if len(published) != 1 {
			t.Fatalf("the listener published %d envelopes of acme/widgets' %s, want 1", len(published), delivery.name)
		}
		envelopes = append(envelopes, published[0])
	}
	for name, payload := range map[string]string{
		"not-json": `not JSON {"state":"open"`,
		"typed": `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"9","state":7,"merged":true,"head_sha":null,` +
			`"review_id":"seventy","submitted_at":"not a time","author":["hubot"],"base_ref":{"ref":"main"}}`,
		"array": `["pr","open"]`,
	} {
		envelope := envelopes[0]
		envelope.EventID, envelope.SourceEventID = tag+"-"+name, tag+"-"+name
		envelope.DedupeKey = "github." + envelope.SourceEventID
		envelope.Payload = payload
		envelopes = append(envelopes, envelope)
	}
	return envelopes
}

// parsedFieldsOneTime is the one-time step REFERENCE.md's section on the parsed fields gives, its
// statements in order.
func parsedFieldsOneTime(t *testing.T) []string {
	t.Helper()
	page, err := os.ReadFile("REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(page), "\n"+parsedFieldsSection+"\n")
	if !ok {
		t.Fatalf("REFERENCE.md has no section %q", parsedFieldsSection)
	}
	_, block, ok := strings.Cut(section, "\n```sql\n")
	if !ok {
		t.Fatalf("REFERENCE.md's section %q holds no SQL block", parsedFieldsSection)
	}
	block, _, _ = strings.Cut(block, "\n```\n")
	statements, err := telemetry.Statements(block)
	if err != nil {
		t.Fatal(err)
	}
	return statements
}

// The parsed fields of events.github_deliveries, MATERIALIZED columns, equal the live parse of every
// fixture payload (parsedFieldsDeliveries: pull requests, reviews, other kinds, payloads that are
// not JSON or not the listener's), each a column of its type, inserted as the reader inserts: in
// the part written before the migration, which computes them at each read, and in the part written
// after it, which holds them. Once REFERENCE.md's one-time step has run (by_kind_time's MATERIALIZE
// PROJECTION, then MATERIALIZE COLUMN, each waiting for its mutation), every active part holds each
// column, the projection's parts hold none of them, and the columns still equal the live parse.
// SELECT * of the table and events.github_deliveries_public, as legion_reader reads it, answer the
// same columns of the same types after the migration as before it, and legion_reader reads none of
// the parsed fields there. The migration's statements run again over what they made, and change
// none of this. Controls: a column computed otherwise than its live parse (upper for lower in
// state) compares unequal; each column holds a value other than its default in some fixture row,
// so the comparison is not of defaults alone; and a DEFAULT column added to the table changes what
// SELECT * answers.
func TestTheParsedDeliveryFieldsEqualTheLiveParse(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	ctx := t.Context()
	applied, err := telemetry.MigrateBefore(ctx, store.Client(telemetrytest.Schema), parsedFieldsVersion)
	if err != nil {
		t.Fatalf("apply the migrations before %d: %v", parsedFieldsVersion, err)
	}
	t.Logf("the store before the parsed fields: migrations %v", applied)
	store.GrantReaders(t)
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/widgets"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PB: %v", err)
	}
	// insert writes envelopes into events.bus_in as login: the admin before the migration, since
	// the reader's login is made when the store's reader starts (store.Migrate), and the reader's
	// own login after it.
	insert := func(login telemetry.Login, envelopes []contracts.Envelope) {
		t.Helper()
		if err := store.Client(login).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+busRows(t, envelopes)); err != nil {
			t.Fatalf("insert the deliveries as %s: %v", login.User, err)
		}
	}
	// shape is the columns and types SELECT * answers, of the table as the admin and of the public
	// view as legion_reader.
	shape := func() string {
		t.Helper()
		var columns strings.Builder
		for _, read := range []struct {
			login telemetry.Login
			table string
		}{{telemetrytest.Admin, "github_deliveries"}, {telemetrytest.Reader, "github_deliveries_public"}} {
			answer, err := store.Client(read.login).Query(ctx, "SELECT * FROM events."+read.table+" LIMIT 0 FORMAT TSVWithNamesAndTypes")
			if err != nil {
				t.Fatalf("SELECT * of events.%s as %s: %v", read.table, read.login.User, err)
			}
			fmt.Fprintf(&columns, "%s:\n%s", read.table, answer)
		}
		return columns.String()
	}
	var stored, parsed []string
	for _, field := range parsedFields {
		stored = append(stored, field.name)
		parsed = append(parsed, field.parse)
	}
	// answer is the fields of each stored row, by fact_key, as fields gives them.
	answer := func(fields []string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, "SELECT fact_key, "+strings.Join(fields, ", ")+" FROM events.github_deliveries ORDER BY fact_key")
	}
	compare := func(stage string) {
		t.Helper()
		if got, want := answer(stored), answer(parsed); got != want {
			t.Errorf("%s, the parsed columns differ from the live parse; by fact_key (%s):\n%s\nwant:\n%s", stage, strings.Join(stored, ", "), got, want)
		}
	}

	// merges stops or starts the table's merges, so that the parts written before and after the
	// migration stay two until the test has read which columns each holds: a merge of the two
	// would write the columns.
	merges := func(action string) {
		t.Helper()
		if err := store.Client(telemetrytest.Admin).Exec(ctx, "SYSTEM "+action+" MERGES events.github_deliveries"); err != nil {
			t.Fatalf("%s events.github_deliveries' merges: %v", action, err)
		}
	}

	before := shape()
	merges("STOP")
	insert(telemetrytest.Admin, parsedFieldsDeliveries(t, "before"))
	// The run applies the anchor first, since the store held every migration before it, and any
	// later migration after it.
	if applied := store.Migrate(t); len(applied) == 0 || applied[0] != parsedFieldsVersion {
		t.Fatalf("the run after the fixture applied %v, want %d first", applied, parsedFieldsVersion)
	}
	insert(telemetrytest.Connect, parsedFieldsDeliveries(t, "after"))
	if rows := count(t, store, "SELECT count() FROM events.github_deliveries"); rows != 18 {
		t.Fatalf("events.github_deliveries holds %d rows, want the 9 deliveries before the migration and the 9 after it", rows)
	}
	t.Logf("the fixture's rows (fact_key, kind, payload is JSON):\n%s", store.Query(t, telemetrytest.Admin,
		"SELECT fact_key, kind, isValidJSON(payload) FROM events.github_deliveries ORDER BY fact_key"))
	if after := shape(); after != before {
		t.Errorf("SELECT * answers other columns after the migration:\n%s\nbefore it:\n%s", after, before)
	}
	for _, field := range parsedFields {
		if _, err := store.Client(telemetrytest.Reader).Query(ctx, "SELECT "+field.name+" FROM events.github_deliveries_public LIMIT 0"); err == nil {
			t.Errorf("legion_reader reads %s through events.github_deliveries_public", field.name)
		}
	}
	// TabSeparated escapes each quote of a type with a backslash.
	var want strings.Builder
	for _, field := range parsedFields {
		fmt.Fprintf(&want, "%s\t%s\tMATERIALIZED\n", field.name, strings.ReplaceAll(field.typ, "'", `\'`))
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT name, type, default_kind FROM system.columns WHERE database = 'events' AND table = 'github_deliveries' AND name IN ('"+
		strings.Join(stored, "', '")+"') ORDER BY position"); got != strings.TrimSuffix(want.String(), "\n") {
		t.Errorf("events.github_deliveries' parsed columns are (name, type, kind):\n%s\nwant:\n%s", got, want.String())
	}
	// held is how many of the parsed columns the part that holds the row of fact_key holds.
	held := func(factKey string) int {
		t.Helper()
		return count(t, store, "SELECT countIf(column IN ('"+strings.Join(stored, "', '")+"')) FROM system.parts_columns "+
			"WHERE database = 'events' AND table = 'github_deliveries' AND active AND name = (SELECT _part FROM events.github_deliveries WHERE fact_key = '"+factKey+"')")
	}
	if before, after := held("github.before-opened"), held("github.after-opened"); before != 0 || after != len(parsedFields) {
		t.Errorf("before the one-time step the part written before the migration holds %d parsed columns and the part written after it %d, want 0 and %d", before, after, len(parsedFields))
	}
	compare("before the one-time step")
	merges("START")

	steps := parsedFieldsOneTime(t)
	t.Logf("REFERENCE.md's one-time step: %q", steps)
	for _, statement := range steps {
		if err := store.Client(telemetrytest.Admin).Exec(ctx, statement); err != nil {
			t.Fatalf("the one-time step's %q: %v", statement, err)
		}
	}
	compare("after the one-time step")
	parts := store.Query(t, telemetrytest.Admin, "SELECT name, countIf(column IN ('"+strings.Join(stored, "', '")+"')) FROM system.parts_columns "+
		"WHERE database = 'events' AND table = 'github_deliveries' AND active GROUP BY name ORDER BY name")
	for line := range strings.Lines(parts) {
		if fields := strings.Fields(line); len(fields) != 2 || fields[1] != fmt.Sprint(len(parsedFields)) {
			t.Errorf("after the one-time step an active part does not hold the %d parsed columns (part, parsed columns): %q", len(parsedFields), line)
		}
	}
	projected := store.Query(t, telemetrytest.Admin, "SELECT parent_name, countIf(column IN ('"+strings.Join(stored, "', '")+"')), count() FROM system.projection_parts_columns "+
		"WHERE database = 'events' AND table = 'github_deliveries' AND name = 'by_kind_time' AND active GROUP BY parent_name ORDER BY parent_name")
	if projected == "" {
		t.Errorf("no active part has its projection by_kind_time after the one-time step")
	}
	for line := range strings.Lines(projected) {
		if fields := strings.Fields(line); len(fields) != 3 || fields[1] != "0" {
			t.Errorf("a part of by_kind_time holds parsed columns (part, parsed columns, columns): %q", line)
		}
	}
	t.Logf("parts (part, parsed columns): %s; by_kind_time's parts (part, parsed columns, columns): %s", parts, projected)

	text, err := telemetry.SchemaFiles.ReadFile(fmt.Sprintf("schema/%d_github_deliveries_parsed_fields.up.sql", parsedFieldsVersion))
	if err != nil {
		t.Fatal(err)
	}
	migration, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range migration {
		if err := store.Client(telemetrytest.Schema).Exec(ctx, statement); err != nil {
			t.Fatalf("the migration's statement run again over what it made: %v", err)
		}
	}
	if again := shape(); again != before {
		t.Errorf("SELECT * answers other columns after the migration ran again:\n%s\nbefore it:\n%s", again, before)
	}
	compare("after the migration ran again")

	changed := slices.Clone(parsed)
	changed[0] = strings.Replace(changed[0], "lower(", "upper(", 1)
	if answer(changed) == answer(stored) {
		t.Errorf("control: a state computed with upper compares equal to the stored column")
	}
	for _, field := range parsedFields {
		if n := count(t, store, "SELECT countIf("+field.set+") FROM events.github_deliveries"); n == 0 {
			t.Errorf("control: no fixture row holds a %s other than the parse's default, so the comparison reads defaults alone", field.name)
		}
	}
	if err := store.Client(telemetrytest.Admin).Exec(ctx, "ALTER TABLE events.github_deliveries ADD COLUMN parsed_control String DEFAULT ''"); err != nil {
		t.Fatalf("control: add a DEFAULT column: %v", err)
	}
	if shape() == before {
		t.Errorf("control: SELECT * answers the same columns with a DEFAULT column added, so the check cannot fail")
	}
}
