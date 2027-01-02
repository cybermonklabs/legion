//go:build testhooks

package artifacts_test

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

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var updateStoredFormats = flag.Bool("update-stored-formats", false,
	"rewrite testdata/stored-formats/<fixture>/answers.json from this build's answers to each fixture's rows")

var storedFormatsDir = filepath.Join("../../testdata", "stored-formats")

var storedFormatFixtures = []string{
	"f01", "f02", "f03", "f04", "f05", "f06", "f07", "f08",
	"f09", "f10", "f11", "f12", "f13", "f14", "f15", "f16",
	"f17", "f18", "f19", "f20", "f21", "f22", "f23", "f25",
	"f26", "f27", "f28", "f24", "f29",
}

const (
	storedFormatProject      = "FMT"
	storedFormatSpec         = "The issue that holds a stored format.\n"
	storedFormatDocumentName = "notes.md"
)

type storedFormatRow map[string]json.RawMessage

func (r storedFormatRow) Text(t *testing.T, column string) string {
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

func (r storedFormatRow) number(t *testing.T) int {
	t.Helper()
	var number int
	if err := json.Unmarshal(r["number"], &number); err != nil {
		t.Fatalf("read the captured version number (%s): %v", r["number"], err)
	}
	return number
}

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
		artifact := row.Text(t, "artifact_id")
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
		names, values, updates := []string{"version_id"}, []string{"version.id"}, make([]string, len(formColumns))
		for index, column := range formColumns {
			name := pgx.Identifier{column}.Sanitize()
			updates[index] = name + " = default"
			if _, held := row[column]; held {
				names, values = append(names, name), append(values, "captured."+name)
				updates[index] = name + " = excluded." + name
			}
		}
		form = `insert into artifact_version_forms (` + strings.Join(names, ", ") + `)
			select ` + strings.Join(values, ", ") + `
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

type storedFormatDocument struct {
	handler  http.Handler
	database *store.Store
	issue    string
	id       string
	cut      asof.Cut
	rows     [3]storedFormatRow
}

func writeStoredFormat(t *testing.T, rows [3]storedFormatRow) *storedFormatDocument {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	apitest.AddVersionFormTable(t, database)
	apitest.CreateReferenceAPIProject(t, handler, storedFormatProject)
	d := &storedFormatDocument{
		handler: handler, database: database, rows: rows,
		issue: apitest.CreateSpecIssue(t, handler, storedFormatProject, storedFormatSpec).Key,
	}
	d.id = d.Upload(t, 1).Artifact.ID
	testserver.AwaitSettled(t, database, d.id)
	storeCapturedRow(t, database, d.id, 1, rows[0])
	if review := apitest.ReviewDocument(t, handler, d.id, "alice", "approved", ""); review.Version != 1 {
		t.Fatalf("alice's review = %#v, want an approval of version 1", review)
	}
	d.cut = apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, d.cut.Time())
	d.Upload(t, 2)
	testserver.AwaitSettled(t, database, d.id)
	named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+d.id+"/versions",
		map[string]string{"summary": rows[2].Text(t, "summary")}, "alice")
	if named.Code != http.StatusCreated {
		t.Fatalf("name version 3: status=%d body=%s", named.Code, named.Body.String())
	}
	apitest.WaitForArtifactVersion(t, handler, d.id, 3)
	testserver.AwaitSettled(t, database, d.id)
	storeCapturedRow(t, database, d.id, 2, rows[1])
	storeCapturedRow(t, database, d.id, 3, rows[2])
	return d
}

func (d *storedFormatDocument) runVersionPass(t *testing.T) {
	t.Helper()
	if *updateStoredFormats {
		return
	}
	const hook = "/api/v1/artifacts/_test/version-pass"
	if response := apitest.DispatchRequest(t, d.handler, http.MethodPut, hook, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("PUT %s answered %d %s, want 200: the version pass run to its end", hook, response.Code, response.Body.String())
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

func (d *storedFormatDocument) Upload(t *testing.T, number int) apitest.UploadedArtifact {
	t.Helper()
	upload := map[string]any{"name": storedFormatDocumentName, "content": d.rows[number-1].Text(t, "markdown")}
	if d.id != "" {
		upload["precondition"] = apitest.UploadBase(t, d.handler, d.id)
	}
	response := apitest.DispatchRequest(t, d.handler, http.MethodPost, "/api/v2/issues/"+d.issue+"/artifacts", upload, "alice")
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("upload version %d: status=%d body=%s", number, response.Code, response.Body.String())
	}
	uploaded := apitest.DecodeBody[apitest.UploadedArtifact](t, response)
	if uploaded.Version.Number != number {
		t.Fatalf("the upload of version %d wrote version %d: %s", number, uploaded.Version.Number, response.Body.String())
	}
	return uploaded
}

func (d *storedFormatDocument) get(t *testing.T, target string, trees bool) storedFormatAnswer {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	d.handler.ServeHTTP(response, request)
	return storedFormatAnswerOf(t, response)
}

type storedFormatAnswer struct {
	Status int                 `json:"status"`
	Header map[string][]string `json:"header"`
	Body   any                 `json:"body,omitempty"`
	Text   *string             `json:"text,omitempty"`
}

func (a storedFormatAnswer) member(name string) string {
	body, _ := a.Body.(map[string]any)
	value, _ := body[name].(string)
	return value
}

func storedFormatAnswerOf(t *testing.T, response *httptest.ResponseRecorder) storedFormatAnswer {
	t.Helper()
	answer := storedFormatAnswer{Status: response.Code, Header: response.Header().Clone()}
	if values := response.Header().Values(callerheadertest.Header); len(values) != 1 || values[0] == "" {
		t.Errorf("the signed-in fixture answer carries Dispatch-Caller %q, want one resolved caller", values)
	}
	delete(answer.Header, "Dispatch-Caller")
	if contentType := response.Header().Get("Content-Type"); strings.HasPrefix(contentType, "application/json") || strings.HasPrefix(contentType, "application/problem+json") {
		body, err := apitest.DecodeAsOfBody(response.Body.Bytes())
		if err != nil {
			t.Fatalf("decode the answer %s: %v", apitest.AbbreviateAnswer(response.Body.Bytes()), err)
		}
		answer.Body = body
		return answer
	}
	text := response.Body.String()
	answer.Text = &text
	return answer
}

func (d *storedFormatDocument) Answers(t *testing.T) map[string]storedFormatAnswer {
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
	answers["GET /api/v1/artifacts/{id}/text?as_of={the cut between versions 1 and 2}"] = d.get(t, testserver.WithAsOf(t, document+"/text", d.cut), false)
	for number := 1; number < len(d.rows); number++ {
		changes := fmt.Sprintf("/changes?from=%d&to=%d", number, number+1)
		answers["GET /api/v1/artifacts/{id}"+changes] = d.get(t, document+changes, false)
	}
	answers["GET /api/v1/issues/{key}/decisions"] = d.get(t, "/api/v1/issues/"+d.issue+"/decisions", false)
	answers["POST /api/v1/issues/{key}/artifacts with version 1's stored text"] = storedFormatAnswerOf(t,
		apitest.SessionRequest(t, d.handler, http.MethodPost, "/api/v1/issues/"+d.issue+"/artifacts", map[string]any{
			"actor": apitest.SessionActor(), "name": storedFormatDocumentName, "content": d.rows[0].Text(t, "markdown"),
			"precondition": apitest.UploadBase(t, d.handler, d.id),
		}))
	testserver.AwaitSettled(t, d.database, d.id)
	answers["GET /api/v1/artifacts/{id}/reviews"] = d.get(t, document+"/reviews", false)
	return answers
}

var storedFormatUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

type storedFormatPlaces struct {
	ids, times map[string]string
}

func (p *storedFormatPlaces) Place(value any) any {
	switch value := value.(type) {
	case map[string]any:
		placed := make(map[string]any, len(value))
		for _, key := range slices.Sorted(maps.Keys(value)) {
			placed[key] = p.Place(value[key])
		}
		return placed
	case []any:
		placed := make([]any, len(value))
		for index, element := range value {
			placed[index] = p.Place(element)
		}
		return placed
	case string:
		if _, ok := apitest.ResultsFixtureTime(value); ok {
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

func stableStoredFormatAnswers(t *testing.T, answers map[string]storedFormatAnswer) map[string]any {
	t.Helper()
	places := &storedFormatPlaces{ids: map[string]string{}, times: map[string]string{}}
	stable := make(map[string]any, len(answers))
	for _, name := range slices.Sorted(maps.Keys(answers)) {
		encoded, err := json.Marshal(answers[name])
		if err != nil {
			t.Fatalf("encode the answer of %s: %v", name, err)
		}
		decoded, err := apitest.DecodeAsOfBody(encoded)
		if err != nil {
			t.Fatalf("decode the answer of %s: %v", name, err)
		}
		stable[name] = places.Place(decoded)
	}
	return stable
}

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

func nameStoredFormatAskDocuments(t *testing.T, path string, recorded any) {
	t.Helper()
	answer, ok := recorded.(map[string]any)
	if !ok {
		t.Fatalf("%s: the recorded decisions answer is not an object", path)
	}
	body, ok := answer["body"].(map[string]any)
	if !ok {
		t.Fatalf("%s: the recorded decisions body is not an object", path)
	}
	entries, ok := body["entries"].([]any)
	if !ok {
		t.Fatalf("%s: the recorded decisions entries are not an array", path)
	}
	for index, value := range entries {
		entry, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("%s: recorded decision entry %d is not an object", path, index)
		}
		node, ok := entry["node"].(map[string]any)
		if !ok {
			t.Fatalf("%s: recorded decision entry %d has no node object", path, index)
		}
		kind, ok := node["kind"].(string)
		if !ok {
			t.Fatalf("%s: recorded decision entry %d has no node kind string", path, index)
		}
		if kind != "ask" {
			continue
		}
		document, ok := entry["document"].(map[string]any)
		if !ok {
			t.Fatalf("%s: recorded ask entry %d has no document object", path, index)
		}
		artifactID, ok := document["artifact_id"].(string)
		if !ok || strings.TrimSpace(artifactID) == "" {
			t.Fatalf("%s: recorded ask entry %d has no nonempty document artifact_id string", path, index)
		}
		entry["question_document"] = artifactID
	}
}

func nameDispatchInStoredFormatCarries(t *testing.T, path string, recorded any) {
	t.Helper()
	answer, _ := recorded.(map[string]any)
	reviews, ok := answer["body"].([]any)
	if !ok {
		t.Fatalf("%s: the recorded reviews body is not an array", path)
	}
	for index, value := range reviews {
		review, _ := value.(map[string]any)
		actor, ok := review["actor"].(map[string]any)
		if !ok {
			t.Fatalf("%s: recorded review %d has no actor object", path, index)
		}
		if review["carries_version"] != nil {
			actor["act"] = map[string]any{"agent": model.ActAgentDispatch}
		}
	}
}

func storedFormatCallerCache(t *testing.T, recorded any, current storedFormatAnswer) any {
	t.Helper()
	object, ok := recorded.(map[string]any)
	if !ok {
		t.Fatal("the recorded answer is not an object")
	}
	var header http.Header
	if err := json.Unmarshal(encodeStoredFormatValue(t, object["header"]), &header); err != nil {
		t.Fatalf("decode recorded headers: %v", err)
	}
	vary := header.Values("Vary")
	for _, name := range []string{"Authorization", "Cookie", "X-Dispatch-User", "X-Goog-IAP-JWT-Assertion"} {
		found := false
		for _, line := range vary {
			for member := range strings.SplitSeq(line, ",") {
				found = found || strings.EqualFold(strings.TrimSpace(member), name)
			}
		}
		if !found {
			vary = append(vary, name)
		}
	}
	if got := http.Header(current.Header).Values("Vary"); !slices.Equal(got, vary) {
		t.Errorf("Vary=%q, want recorded fields plus credential fields %q", got, vary)
	}
	header["Vary"] = vary
	noStore := false
	for _, line := range header.Values("Cache-Control") {
		for directive := range strings.SplitSeq(line, ",") {
			name, _, _ := strings.Cut(directive, "=")
			noStore = noStore || strings.EqualFold(strings.TrimSpace(name), "no-store")
		}
	}
	if !noStore {
		policy := "private, no-cache"
		if current.Status >= http.StatusBadRequest {
			policy = "private, no-store"
		}
		header.Set("Cache-Control", policy)
	}
	if got, want := http.Header(current.Header).Values("Cache-Control"), header.Values("Cache-Control"); !slices.Equal(got, want) {
		t.Errorf("Cache-Control=%q, want caller-aware policy %q", got, want)
	}
	normalized := maps.Clone(object)
	normalized["header"] = header
	return normalized
}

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
	held, err := apitest.DecodeAsOfBody(data)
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
			if name == "GET /api/v1/issues/{key}/decisions" {
				nameStoredFormatAskDocuments(t, path, recorded)
			}
			if name == "GET /api/v1/artifacts/{id}/reviews" {
				nameDispatchInStoredFormatCarries(t, path, recorded)
			}
			recorded = storedFormatCallerCache(t, recorded, answers[name])
			want, got := encodeStoredFormatValue(t, recorded), encodeStoredFormatValue(t, answered)
			if !bytes.Equal(want, got) {
				t.Errorf("%s: %s does not read back as at the base:\n%s", fixture, name, storedFormatDifference(want, got))
			}
		}
	}
}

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

func TestEveryStoredFormatIsAdmittedAndReadsBackAsAtTheBase(t *testing.T) {
	t.Parallel()
	for _, fixture := range storedFormatFixtures {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			d := writeStoredFormat(t, readStoredFormatRows(t, fixture))
			d.runVersionPass(t)
			holdStoredFormatAnswers(t, fixture, d.Answers(t))
		})
	}
	t.Run("a version declaring a newer schema version", func(t *testing.T) {
		t.Parallel()
		d := writeStoredFormat(t, readStoredFormatRows(t, storedFormatFixtures[len(storedFormatFixtures)-1]))
		written := d.rows[0].Text(t, "markdown")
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

		document := "/api/v2/artifacts/" + d.id
		for _, target := range []string{document + "/versions/1?include=blocks", document + "/changes?version_from=1&version_to=2"} {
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
