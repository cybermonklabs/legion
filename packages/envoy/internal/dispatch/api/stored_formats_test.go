// stored_formats_test.go holds the stored-format test: each format a stored document version
// holds, one fixture for each, captured from the release that wrote it
// (testdata/stored-formats/README.md), is admitted and reads back as at the base commit, and a
// version that declares a newer schema version is admitted by that declaration before any parse.
//
// The test reaches each read only through a seam the base commit has - a route and a database
// write - and runs the version pass through its test hook route, which the base answers 404, so
// there every row fails on that status. Under -update-stored-formats it runs no pass, so the same
// file runs at the base and records the answers each fixture is held to. It calls no function of
// the package beside the routes. It makes the table of the versions' forms itself
// (addVersionFormTable), which changes nothing at the head and at the base gives the declaration a
// table to stand in.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// updateStoredFormats rewrites each fixture's answers.json from this build's answers. The answers
// a fixture is held to are the base commit's: run this file there with the flag, as the README of
// testdata/stored-formats says, and copy the files it writes back.
var updateStoredFormats = flag.Bool("update-stored-formats", false,
	"rewrite testdata/stored-formats/<fixture>/answers.json from this build's answers to each fixture's rows")

// storedFormatsDir is where the fixtures are, from this package's directory.
var storedFormatsDir = filepath.Join("testdata", "stored-formats")

// storedFormatFixtures are the fixtures, one for each stored format, oldest first;
// testdata/stored-formats/README.md names the release each one was captured from.
var storedFormatFixtures = []string{
	"f01", "f02", "f03", "f04", "f05", "f06", "f07", "f08",
	"f09", "f10", "f11", "f12", "f13", "f14", "f15", "f16",
	"f17", "f18", "f19", "f20", "f21", "f22", "f23", "f25",
	"f26", "f27", "f28", "f24", "f29",
}

const (
	// storedFormatProject is the project each fixture's issue is filed under.
	storedFormatProject = "FMT"
	// storedFormatSpec is the spec of each fixture's issue, which no read of the test reads.
	storedFormatSpec = "The issue that holds a stored format.\n"
	// storedFormatDocumentName is the name each fixture's document is uploaded under.
	storedFormatDocumentName = "notes.md"
)

// storedFormatRow is one captured row of artifact_versions, each column as the capture's to_jsonb
// wrote it.
type storedFormatRow map[string]json.RawMessage

// text is the row's column as a string, "" where the row holds null or lacks the column.
func (r storedFormatRow) text(t *testing.T, column string) string {
	t.Helper()
	raw, held := r[column]
	if !held {
		return ""
	}
	var value *string
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("read the captured column %s (%s): %v", column, raw, err)
	}
	if value == nil {
		return ""
	}
	return *value
}

// number is the row's version number.
func (r storedFormatRow) number(t *testing.T) int {
	t.Helper()
	var number int
	if err := json.Unmarshal(r["number"], &number); err != nil {
		t.Fatalf("read the captured version number (%s): %v", r["number"], err)
	}
	return number
}

// readStoredFormatRows is the captured document of fixture: the three rows of the one artifact_id
// that holds three, versions 1 to 3 in order. The fixture's other row, its issue's spec, which the
// README says is the one row of the other artifact_id, is not read.
func readStoredFormatRows(t *testing.T, fixture string) [3]storedFormatRow {
	t.Helper()
	path := filepath.Join(storedFormatsDir, fixture, "rows.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	byArtifact := map[string][]storedFormatRow{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row storedFormatRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("read a row of %s: %v", path, err)
		}
		artifact := row.text(t, "artifact_id")
		byArtifact[artifact] = append(byArtifact[artifact], row)
	}
	var document []storedFormatRow
	for _, rows := range byArtifact {
		if len(rows) == 3 {
			document = rows
		}
	}
	if len(byArtifact) != 2 || document == nil {
		t.Fatalf("%s holds rows of %d artifacts, want the document's three and the spec's one", path, len(byArtifact))
	}
	slices.SortFunc(document, func(a, b storedFormatRow) int { return a.number(t) - b.number(t) })
	for index, row := range document {
		if row.number(t) != index+1 {
			t.Fatalf("%s holds the document's versions %d, want 1 to 3", path, row.number(t))
		}
	}
	return [3]storedFormatRow(document)
}

// storedColumns is each column of table in database, in its order, but the columns kept leaves
// out. Of artifact_versions a captured row maps onto every column but the row's identity (id,
// artifact_id, number) and its time (created_at), which stay as this build's server wrote them,
// since the reviews, the events and the cut read the version by them, and its search vector, which
// the table's trigger builds from the markdown as each release's insert built it; of
// artifact_version_forms, onto every column but the version's id, which is the version row's.
func storedColumns(t *testing.T, database *store.Store, table string, kept ...string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select column_name::text from information_schema.columns
		where table_schema = 'public' and table_name = $1 and is_generated = 'NEVER'
			and column_name::text <> all($2::text[])
		order by ordinal_position`, table, kept)
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}
	return columns
}

// storeCapturedRow writes row over version number of artifactID by SQL, as the release that
// captured it stored it: each column of this build's artifact_versions the row holds takes the
// captured value (jsonb_populate_record maps it onto the column's type), and each column the row
// lacks, one that release did not have, takes its default, the value the migration that added it
// gave every row stored before it: null for each nullable column, and doc_update_version's 0. The
// same statement writes the version's form row. A release before the table of the versions' forms
// wrote no form row, so a row that holds none of that table's columns leaves the version none, and
// the version records no schema version, as every row from before the record; a row that holds
// one, as a declared schema version, is the version's form row, each column it lacks null.
func storeCapturedRow(t *testing.T, database *store.Store, artifactID string, number int, row storedFormatRow) {
	t.Helper()
	columns := storedColumns(t, database, "artifact_versions", "id", "artifact_id", "number", "created_at", "search")
	sets := make([]string, len(columns))
	for index, column := range columns {
		name := pgx.Identifier{column}.Sanitize()
		if _, held := row[column]; held {
			sets[index] = name + " = captured." + name
		} else {
			sets[index] = name + " = default"
		}
	}
	form := `delete from artifact_version_forms f using version where f.version_id = version.id`
	formColumns := storedColumns(t, database, "artifact_version_forms", "version_id")
	if slices.ContainsFunc(formColumns, func(column string) bool { _, held := row[column]; return held }) {
		names, values, updates := make([]string, len(formColumns)), make([]string, len(formColumns)), make([]string, len(formColumns))
		for index, column := range formColumns {
			name := pgx.Identifier{column}.Sanitize()
			names[index], values[index], updates[index] = name, "captured."+name, name+" = excluded."+name
		}
		form = `insert into artifact_version_forms (version_id, ` + strings.Join(names, ", ") + `)
			select version.id, ` + strings.Join(values, ", ") + `
			  from version, jsonb_populate_record(null::artifact_version_forms, $3::jsonb) captured
			on conflict (version_id) do update set ` + strings.Join(updates, ", ")
	}
	captured, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode the captured row: %v", err)
	}
	var written int64
	err = database.Pool.QueryRow(t.Context(), `
		with version as (
			update artifact_versions set `+strings.Join(sets, ", ")+`
			from jsonb_populate_record(null::artifact_versions, $3::jsonb) captured
			where artifact_versions.artifact_id = $1::uuid and artifact_versions.number = $2
			returning artifact_versions.id
		), form as (`+form+`)
		select count(*) from version`,
		artifactID, number, string(captured)).Scan(&written)
	if err != nil || written != 1 {
		t.Fatalf("store the captured row as version %d of %s: %v (%d rows)", number, artifactID, err, written)
	}
}

// storedFormatDocument is a fixture's document as writeStoredFormat left it: the server and its
// database, the issue and the document, the cut between its versions 1 and 2, and the captured
// rows its versions 1 to 3 hold.
type storedFormatDocument struct {
	handler  http.Handler
	database *store.Store
	issue    string
	id       string
	cut      asof.Cut
	rows     [3]storedFormatRow
}

// writeStoredFormat stores rows as the versions of a document on a server and database of its own,
// in the steps the capture took on the release that wrote them, each version written by this
// build's route and then given the captured row (storeCapturedRow): the document uploaded
// (version 1), which alice approves, then, after the cut, its replacement uploaded (version 2) and
// a version named (version 3). Each write's settlement, which indexes the document's ask blocks as
// their asks, runs before the row is replaced (awaitSettled), and no write after it leaves the
// document a settlement to owe, so every version is one these steps wrote.
func writeStoredFormat(t *testing.T, rows [3]storedFormatRow) *storedFormatDocument {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	// The table a declaration stands in: at the head the statement changes nothing, and at the
	// base it makes the table, which no reader there reads.
	addVersionFormTable(t, database)
	createReferenceAPIProject(t, handler, storedFormatProject)
	d := &storedFormatDocument{
		handler: handler, database: database, rows: rows,
		issue: createSpecIssue(t, handler, storedFormatProject, storedFormatSpec).Key,
	}
	d.id = d.upload(t, 1).Artifact.ID
	awaitSettled(t, database, d.id)
	storeCapturedRow(t, database, d.id, 1, rows[0])
	if review := reviewDocument(t, handler, d.id, "alice", "approved", ""); review.Version != 1 {
		t.Fatalf("alice's review = %#v, want an approval of version 1", review)
	}
	d.cut = databaseCut(t, database)
	awaitDatabasePast(t, database, d.cut.Time())
	d.upload(t, 2)
	awaitSettled(t, database, d.id)
	named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+d.id+"/versions",
		map[string]string{"summary": rows[2].text(t, "summary")}, "alice")
	if named.Code != http.StatusCreated {
		t.Fatalf("name version 3: status=%d body=%s", named.Code, named.Body.String())
	}
	waitForArtifactVersion(t, handler, d.id, 3)
	awaitSettled(t, database, d.id)
	storeCapturedRow(t, database, d.id, 2, rows[1])
	storeCapturedRow(t, database, d.id, 3, rows[2])
	return d
}

// runVersionPass runs the version pass over d's database to its end through the test hook route
// (POST /api/v1/artifacts/_test/version-pass), and fails t unless it answers 200 and every version
// below the newest is then a delta row, so each read after it reads a delta. Under
// -update-stored-formats it runs nothing: that run records the answers of a base commit, which has
// neither the pass nor its hook.
func (d *storedFormatDocument) runVersionPass(t *testing.T) {
	t.Helper()
	if *updateStoredFormats {
		return
	}
	const hook = "/api/v1/artifacts/_test/version-pass"
	if response := dispatchRequest(t, d.handler, http.MethodPost, hook, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("POST %s answered %d %s, want 200: the version pass run to its end", hook, response.Code, response.Body.String())
	}
	var whole []int
	if err := d.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(v.number order by v.number), '{}')
		  from artifact_versions v
		  left join public.artifact_version_forms f on f.version_id = v.id
		 where v.artifact_id = $1::uuid
		   and v.number < (select max(number) from artifact_versions where artifact_id = $1::uuid)
		   and not (v.markdown is null and f.text_form is not distinct from 2)`, d.id).Scan(&whole); err != nil {
		t.Fatalf("read the stored forms once the version pass ran: %v", err)
	}
	if len(whole) > 0 {
		t.Errorf("versions %v are not delta rows once the version pass ran", whole)
	}
}

func storedFormatNumber(value *int) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprint(*value)
}

// upload uploads the captured text of version number as the issue's document
// (storedFormatDocumentName), as alice, naming no token as the capture's upload did, and fails t
// unless it wrote that version.
func (d *storedFormatDocument) upload(t *testing.T, number int) uploadedArtifact {
	t.Helper()
	response := dispatchRequest(t, d.handler, http.MethodPost, "/api/v1/issues/"+d.issue+"/artifacts",
		map[string]string{"name": storedFormatDocumentName, "content": d.rows[number-1].text(t, "markdown")}, "alice")
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("upload version %d: status=%d body=%s", number, response.Code, response.Body.String())
	}
	uploaded := decodeBody[uploadedArtifact](t, response)
	if uploaded.Version.Number != number {
		t.Fatalf("the upload of version %d wrote version %d: %s", number, uploaded.Version.Number, response.Body.String())
	}
	return uploaded
}

// get reads target as alice, with Dispatch-Trees: 1 where trees is set.
func (d *storedFormatDocument) get(t *testing.T, target string, trees bool) storedFormatAnswer {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	d.handler.ServeHTTP(response, request)
	return storedFormatAnswerOf(t, response)
}

// storedFormatAnswer is one answer as answers.json holds it: the status, every header, and the
// body, decoded where it is JSON and as text where it is not.
type storedFormatAnswer struct {
	Status int                 `json:"status"`
	Header map[string][]string `json:"header"`
	Body   any                 `json:"body,omitempty"`
	Text   *string             `json:"text,omitempty"`
}

// member is the string member name of the answer's JSON body, "" where it holds none.
func (a storedFormatAnswer) member(name string) string {
	body, _ := a.Body.(map[string]any)
	value, _ := body[name].(string)
	return value
}

func storedFormatAnswerOf(t *testing.T, response *httptest.ResponseRecorder) storedFormatAnswer {
	t.Helper()
	answer := storedFormatAnswer{Status: response.Code, Header: response.Header().Clone()}
	if strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
		body, err := decodeAsOfBody(response.Body.Bytes())
		if err != nil {
			t.Fatalf("decode the answer %s: %v", abbreviateAnswer(response.Body.Bytes()), err)
		}
		answer.Body = body
		return answer
	}
	text := response.Body.String()
	answer.Text = &text
	return answer
}

// answers reads the document through each read that serves or parses a stored version, by its
// name in answers.json, which writes the document as {id} and the issue as {key}: for each version
// the raw download, the version JSON without and with its blocks and with its tree, and the
// spec-form read; the text at the cut, where version 1 stands; the changes from each version to
// the next; the issue's decisions read; and the approval carry: the agent uploads version 1's
// stored text again, which restores the text alice approved, and the reviews after it.
func (d *storedFormatDocument) answers(t *testing.T) map[string]storedFormatAnswer {
	t.Helper()
	answers := map[string]storedFormatAnswer{}
	document := "/api/v1/artifacts/" + d.id
	for number := 1; number <= len(d.rows); number++ {
		version := fmt.Sprintf("/versions/%d", number)
		answers["GET /api/v1/artifacts/{id}"+version+"?download=true"] = d.get(t, document+version+"?download=true", false)
		answers["GET /api/v1/artifacts/{id}"+version] = d.get(t, document+version, false)
		answers["GET /api/v1/artifacts/{id}"+version+"?blocks=true"] = d.get(t, document+version+"?blocks=true", false)
		answers["GET /api/v1/artifacts/{id}"+version+" with Dispatch-Trees: 1"] = d.get(t, document+version, true)
		spec := fmt.Sprintf("/spec-form?version=%d", number)
		answers["GET /api/v1/artifacts/{id}"+spec] = d.get(t, document+spec, false)
	}
	answers["GET /api/v1/artifacts/{id}/text?as_of={the cut between versions 1 and 2}"] = d.get(t, withAsOf(t, document+"/text", d.cut), false)
	for number := 1; number < len(d.rows); number++ {
		changes := fmt.Sprintf("/changes?from=%d&to=%d", number, number+1)
		answers["GET /api/v1/artifacts/{id}"+changes] = d.get(t, document+changes, false)
	}
	answers["GET /api/v1/issues/{key}/decisions"] = d.get(t, "/api/v1/issues/"+d.issue+"/decisions", false)
	answers["POST /api/v1/issues/{key}/artifacts with version 1's stored text"] = storedFormatAnswerOf(t,
		sessionRequest(t, d.handler, http.MethodPost, "/api/v1/issues/"+d.issue+"/artifacts", map[string]any{
			"actor": sessionActor(), "name": storedFormatDocumentName, "content": d.rows[0].text(t, "markdown"),
		}))
	awaitSettled(t, d.database, d.id)
	answers["GET /api/v1/artifacts/{id}/reviews"] = d.get(t, document+"/reviews", false)
	return answers
}

// storedFormatUUID is an id the server makes, wherever a string holds one: an artifact's, a
// version's, a review's, or a block's, which a reference names inside its address.
var storedFormatUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// storedFormatPlaces writes each id and each time the server makes on each run as a placeholder:
// an id wherever a string holds one (storedFormatUUID), and a time a whole string holds
// (resultsFixtureTime), each by its first appearance across one fixture's answers in the order of
// their names and of their members, so a value two answers hold reads as one placeholder in both.
// The rows a fixture stores hold neither, so no placeholder stands for a captured value.
type storedFormatPlaces struct {
	ids, times map[string]string
}

func (p *storedFormatPlaces) place(value any) any {
	switch value := value.(type) {
	case map[string]any:
		placed := make(map[string]any, len(value))
		for _, key := range slices.Sorted(maps.Keys(value)) {
			placed[key] = p.place(value[key])
		}
		return placed
	case []any:
		placed := make([]any, len(value))
		for index, element := range value {
			placed[index] = p.place(element)
		}
		return placed
	case string:
		if _, ok := resultsFixtureTime(value); ok {
			if _, held := p.times[value]; !held {
				p.times[value] = fmt.Sprintf("<time %d>", len(p.times)+1)
			}
			return p.times[value]
		}
		return storedFormatUUID.ReplaceAllStringFunc(value, func(id string) string {
			if _, held := p.ids[id]; !held {
				p.ids[id] = fmt.Sprintf("<id %d>", len(p.ids)+1)
			}
			return p.ids[id]
		})
	default:
		return value
	}
}

// stableStoredFormatAnswers is answers as answers.json holds them: each decoded as JSON, and each
// id and time the server makes written as a placeholder (storedFormatPlaces).
//
// No member is left out as one the base makes again on each read. The tokens of a version's
// blocks, which artifact_version_blocks_test.go leaves out (blocksBesideTheirTokens), are not such
// members: a block's token hashes its content and not its id or its server-owned attributes (docs'
// nodeToken), so the comparison holds them too.
func stableStoredFormatAnswers(t *testing.T, answers map[string]storedFormatAnswer) map[string]any {
	t.Helper()
	places := &storedFormatPlaces{ids: map[string]string{}, times: map[string]string{}}
	stable := make(map[string]any, len(answers))
	for _, name := range slices.Sorted(maps.Keys(answers)) {
		encoded, err := json.Marshal(answers[name])
		if err != nil {
			t.Fatalf("encode the answer of %s: %v", name, err)
		}
		decoded, err := decodeAsOfBody(encoded)
		if err != nil {
			t.Fatalf("decode the answer of %s: %v", name, err)
		}
		stable[name] = places.place(decoded)
	}
	return stable
}

// encodeStoredFormatValue is value as answers.json writes it: indented JSON, with `<`, `>` and `&`
// as they are rather than escaped, so the placeholders and the stored markdown read as written.
func encodeStoredFormatValue(t *testing.T, value any) []byte {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		t.Fatalf("encode an answer: %v", err)
	}
	return encoded.Bytes()
}

// holdStoredFormatAnswers holds answers, made stable (stableStoredFormatAnswers), to fixture's
// answers.json, answer by answer, or writes them there under -update-stored-formats.
func holdStoredFormatAnswers(t *testing.T, fixture string, answers map[string]storedFormatAnswer) {
	t.Helper()
	stable := stableStoredFormatAnswers(t, answers)
	path := filepath.Join(storedFormatsDir, fixture, "answers.json")
	if *updateStoredFormats {
		if err := os.WriteFile(path, encodeStoredFormatValue(t, stable), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		t.Logf("wrote %s", path)
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s, which -update-stored-formats writes at the base commit: %v", path, err)
	}
	held, err := decodeAsOfBody(data)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	heldAnswers, ok := held.(map[string]any)
	if !ok {
		t.Fatalf("%s holds no object of answers", path)
	}
	names := slices.Sorted(maps.Keys(heldAnswers))
	for name := range stable {
		if _, recorded := heldAnswers[name]; !recorded {
			names = append(names, name)
		}
	}
	for _, name := range names {
		recorded, wasRecorded := heldAnswers[name]
		answered, wasAnswered := stable[name]
		switch {
		case !wasAnswered:
			t.Errorf("%s: %s holds %s, which this build did not read", fixture, path, name)
		case !wasRecorded:
			t.Errorf("%s: this build reads %s, which %s does not hold", fixture, name, path)
		default:
			want, got := encodeStoredFormatValue(t, recorded), encodeStoredFormatValue(t, answered)
			if !bytes.Equal(want, got) {
				t.Errorf("%s: %s does not read back as at the base:\n%s", fixture, name, storedFormatDifference(want, got))
			}
		}
	}
}

// storedFormatDifference is where answered first differs from recorded, line by line, with the
// lines around it.
func storedFormatDifference(recorded, answered []byte) string {
	want, got := strings.Split(string(recorded), "\n"), strings.Split(string(answered), "\n")
	at := 0
	for at < len(want) && at < len(got) && want[at] == got[at] {
		at++
	}
	from := max(at-3, 0)
	return fmt.Sprintf("at the base (line %d):\n\t%s\nhere:\n\t%s", at+1,
		strings.Join(want[from:min(at+4, len(want))], "\n\t"), strings.Join(got[from:min(at+4, len(got))], "\n\t"))
}

// TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase writes each storedFormatFixtures document
// into a database of its own (writeStoredFormat), its three versions each the row a release of
// that format captured, and runs the version pass over them to its end (runVersionPass), which
// stores each older version as a delta. It reads them through the raw download, the version JSON
// without and with its blocks and its tree, the text at a cut between two versions, the changes,
// the issue's decisions read, the spec-form read and an upload that restores the approved text
// (answers). Each fixture's answers, each id and time the server makes placed and every other
// member held whole (stableStoredFormatAnswers), equal its answers.json, which this file wrote at
// that fixture's base commit under -update-stored-formats: so each format is admitted and reads
// back as at its base, once the pass rewrote it. No captured row records a schema version, as no
// row before the record does, so each is admitted by its parse, as at its base.
//
// Beside them, the last fixture, the newest stored format, with its version 1 respelled in its
// lists, as a build of another renderer version could store it,
// stamped with that renderer version, and declaring the schema version after this build's
// (pmdoc.SchemaVersion()+1) over text this build reads, which the declaration alone refuses. The
// pass runs once that row is stored, since the row's own write is an update that marks nothing
// owed: version 1 then holds the delta form (text_form 2) and keeps its declared schema version,
// its blocks and the changes from it answer 409 DOC_NEWER_CONTENT, and the raw download and the
// version JSON without blocks give its stored bytes. The base has no pass and answers its hook
// route 404, so there every row fails on that status.
func TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase(t *testing.T) {
	t.Parallel()
	for _, fixture := range storedFormatFixtures {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			d := writeStoredFormat(t, readStoredFormatRows(t, fixture))
			d.runVersionPass(t)
			holdStoredFormatAnswers(t, fixture, d.answers(t))
		})
	}
	t.Run("a version declaring a newer schema version", func(t *testing.T) {
		t.Parallel()
		d := writeStoredFormat(t, readStoredFormatRows(t, storedFormatFixtures[len(storedFormatFixtures)-1]))
		written := d.rows[0].text(t, "markdown")
		respelled := strings.Replace(written,
			"- The first item\n- The second item\n  - A nested item\n",
			"* The first item\n* The second item\n  * A nested item\n", 1)
		rendered, _, err := pmdoc.RenderingOf(written)
		again, _, againErr := pmdoc.RenderingOf(respelled)
		if err != nil || againErr != nil || respelled == written || again != rendered {
			t.Fatalf("the respelled version 1 renders %q (%v), want another spelling of %q (%v)", again, againErr, rendered, err)
		}
		declared := maps.Clone(d.rows[0])
		for column, value := range map[string]any{
			"markdown":         respelled,
			"renderer_version": pmdoc.RendererVersion - 1,
			"schema_version":   pmdoc.SchemaVersion() + 1,
		} {
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatalf("encode the declared %s: %v", column, err)
			}
			declared[column] = encoded
		}
		storeCapturedRow(t, d.database, d.id, 1, declared)
		d.rows[0] = declared
		d.runVersionPass(t)
		var form, schemaVersion *int
		if err := d.database.Pool.QueryRow(t.Context(), `
			select f.text_form, f.schema_version
			  from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
			 where v.artifact_id = $1::uuid and v.number = 1`, d.id).Scan(&form, &schemaVersion); err != nil {
			t.Fatalf("read the form row of the declared version 1: %v", err)
		}
		if form == nil || *form != 2 || schemaVersion == nil || *schemaVersion != pmdoc.SchemaVersion()+1 {
			t.Errorf("once the version pass ran, the declared version 1's form row holds text_form %s and schema_version %s, want the delta form 2 and its declared %d",
				storedFormatNumber(form), storedFormatNumber(schemaVersion), pmdoc.SchemaVersion()+1)
		}

		document := "/api/v1/artifacts/" + d.id
		for _, target := range []string{document + "/versions/1?blocks=true", document + "/changes?from=1&to=2"} {
			answer := d.get(t, target, false)
			code := answer.member("code")
			if answer.Status != http.StatusConflict || code != "DOC_NEWER_CONTENT" {
				t.Errorf("GET %s over the declared version 1 answers %d %v, want 409 DOC_NEWER_CONTENT", target, answer.Status, answer.Body)
			}
		}
		if answer := d.get(t, document+"/versions/1?download=true", false); answer.Status != http.StatusOK || answer.Text == nil || *answer.Text != respelled {
			t.Errorf("GET %s/versions/1?download=true over the declared version 1 answers %d, want 200 and its stored bytes %q", document, answer.Status, respelled)
		}
		answer := d.get(t, document+"/versions/1", false)
		markdown := answer.member("markdown")
		if answer.Status != http.StatusOK || markdown != respelled {
			t.Errorf("GET %s/versions/1 over the declared version 1 answers %d %v, want 200 and its stored markdown %q", document, answer.Status, answer.Body, respelled)
		}
	})
}
