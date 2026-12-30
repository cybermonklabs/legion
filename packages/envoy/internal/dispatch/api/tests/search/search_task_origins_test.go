//go:build testhooks

package search_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

const searchTaskOriginBase = "f6e969538d9747d457ad3cf40e39593b7e7e07c6"
const searchTaskOriginDir = "../../testdata/search_task_origins"

type searchTaskOriginFixture struct {
	Name             string   `json:"name"`
	Kind             string   `json:"kind"`
	File             string   `json:"file"`
	Query            string   `json:"query"`
	After            string   `json:"after,omitempty"`
	Before           string   `json:"before,omitempty"`
	Rows             []string `json:"rows"`
	WindowStartsWith string   `json:"window_starts_with,omitempty"`
	WindowEndsWith   string   `json:"window_ends_with,omitempty"`
	WindowLacks      string   `json:"window_lacks,omitempty"`
	Partial          bool     `json:"partial,omitempty"`
	CutContains      string   `json:"cut_contains,omitempty"`
	CutLacks         string   `json:"cut_lacks,omitempty"`
}

type searchTaskOriginAsk struct {
	Question string            `json:"question"`
	Options  []model.AskOption `json:"options"`
	Answer   *struct {
		Text     *string  `json:"text,omitempty"`
		Selected []string `json:"selected"`
	} `json:"answer,omitempty"`
}

type searchTaskOriginRecord struct {
	searchTaskOriginFixture
	InputSHA256      string          `json:"input_sha256"`
	AfterSHA256      string          `json:"after_sha256,omitempty"`
	BeforeSHA256     string          `json:"before_sha256,omitempty"`
	SourceUnknown    bool            `json:"source_unknown,omitempty"`
	AbsentFields     string          `json:"absent_fields,omitempty"`
	AsOf             string          `json:"as_of,omitempty"`
	RawSource        string          `json:"raw_source"`
	AuthoredAsk      json.RawMessage `json:"authored_ask,omitempty"`
	WindowStart      int             `json:"window_start"`
	RawWindow        string          `json:"raw_window"`
	NormalizedWindow string          `json:"normalized_window"`
	Headline         string          `json:"ts_headline"`
	StartSel         string          `json:"start_sel"`
	StopSel          string          `json:"stop_sel"`
	PairFree         bool            `json:"pair_free"`
	MarkedMarkdown   string          `json:"marked_markdown"`
	Snippet          *string         `json:"snippet"`
	SnippetTree      json.RawMessage `json:"snippet_tree"`
	StatementSnippet string          `json:"statement_snippet"`
	StatementTree    json.RawMessage `json:"statement_snippet_tree"`
	TaskComments     []int           `json:"snippet_tree_task_comments,omitempty"`
	TaskCommentsHeld bool            `json:"-"`
}

// searchTaskOriginCases names the cases of cases.json that this package runs through the server: one
// for each kind of item and each place a cut can fall in its text. TestSearchTaskCommentOrigins of
// package pmdoc holds the Go cut of every case, with no database.
var searchTaskOriginCases = []string{
	"short-unchecked-heading",
	"go-partial-marker",
	"sql-start-at-box",
	"sql-start-inside-box",
	"sql-start-at-comment",
	"sql-start-inside-comment",
	"sql-end-before-trailing-text",
	"sql-false-task-fence",
	"later-paragraph",
	"ask-option-description",
	"ask-answer-text",
	"ask-selected-label",
	"ask-comment-split-pieces",
	"sql-turkish-prefix",
	"crlf-document",
	"ask-question-crlf",
	"long-underscore-normalization",
	"document-at-cut",
	"ask-unknown-at-cut",
	"body-comment",
	"body-message",
}

func runSearchTaskOriginCases(t *testing.T) []searchTaskOriginRecord {
	t.Helper()
	var fixtures []searchTaskOriginFixture
	searchTaskOriginReadJSON(t, filepath.Join(searchTaskOriginDir, "cases.json"), &fixtures)
	fixtures = slices.DeleteFunc(fixtures, func(fixture searchTaskOriginFixture) bool {
		return !slices.Contains(searchTaskOriginCases, fixture.Name)
	})
	if len(fixtures) != len(searchTaskOriginCases) {
		t.Fatalf("cases.json holds %d of the %d cases this package runs", len(fixtures), len(searchTaskOriginCases))
	}
	counter := &apitest.StatementCounter{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: counter, Settle: time.Hour})
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	var records []searchTaskOriginRecord
	seen := make(map[string]bool)
	for index, fixture := range fixtures {
		if fixture.Name == "" || seen[fixture.Name] || fixture.File == "" || fixture.Query == "" || len(fixture.Rows) == 0 {
			t.Fatalf("empty or repeated fixture identity, source, query or case-table rows: %+v", fixture)
		}
		seen[fixture.Name] = true
		input := searchTaskOriginRead(t, fixture.File)
		record := searchTaskOriginRecord{searchTaskOriginFixture: fixture, InputSHA256: searchTaskOriginSHA(input)}
		project := fmt.Sprintf("OR%03d", index)
		issue := apitest.CreateInteractionIssue(t, handler, project, "Search source capture", "Source capture owner.")
		var id string
		switch fixture.Kind {
		case "document":
			document := apitest.AsOfUpload(t, handler, "/api/v1/issues/"+issue.Key, fixture.Name+".md", "")
			id = document.ID
			record.RawSource = searchTaskOriginMarkdown(t, fixture.File, input)
			version := searchTaskOriginVersion(t, database, id, record.RawSource)
			if fixture.After != "" {
				testserver.AwaitBackgroundWrites(t, served)
				testserver.SafeHorizon(t, served)
				cut := apitest.DatabaseCut(t, database)
				after := searchTaskOriginRead(t, fixture.After)
				record.AfterSHA256 = searchTaskOriginSHA(after)
				searchTaskOriginVersion(t, database, id, searchTaskOriginMarkdown(t, fixture.After, after))
				apitest.FillTextVersionsPast(t, database, cut)
				record.AsOf = cut.String()
			}
			var stored string
			if err := database.Pool.QueryRow(t.Context(), `select markdown from artifact_versions where artifact_id = $1 and number = $2`, id, version).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != record.RawSource {
				t.Fatalf("%s: stored document bytes differ from the source file", fixture.Name)
			}
		case "ask":
			var source searchTaskOriginAsk
			if filepath.Ext(fixture.File) == ".md" {
				source.Question = string(input)
			} else if err := json.Unmarshal(input, &source); err != nil {
				t.Fatalf("%s: %v", fixture.File, err)
			}
			initial := source
			if fixture.Before != "" {
				before := searchTaskOriginRead(t, fixture.Before)
				record.BeforeSHA256 = searchTaskOriginSHA(before)
				if err := json.Unmarshal(before, &initial); err != nil {
					t.Fatal(err)
				}
			}
			question, truncated := text.HeadUnits16(initial.Question, asking.MaxQuestionUnits)
			opened := apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
				"question": question, "options": initial.Options,
			}, "alice")
			ask := apitest.DecodeBody[model.Ask](t, opened)
			id = ask.ID
			if truncated || fixture.Name == "ask-question-crlf" {
				apitest.SeedExec(t, database, "an earlier build's ask question",
					`update asks set question = $2 where id = $1::uuid`, id, initial.Question)
				var stored string
				if err := database.Pool.QueryRow(t.Context(), `select question from asks where id = $1::uuid`, id).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if stored != initial.Question || fixture.Name == "ask-question-crlf" && strings.Count(stored, "\r") != 5 {
					t.Fatalf("%s: seeded question differs from the captured bytes", fixture.Name)
				}
			}
			if initial.Answer != nil {
				body := map[string]any{"selected": initial.Answer.Selected}
				if initial.Answer.Text != nil {
					body["text"] = *initial.Answer.Text
				}
				ask = apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", body, "alice"))
			}
			if fixture.Before != "" {
				if ask.Answer == nil {
					t.Fatalf("%s: a wording restoration requires an answered ask", fixture.Name)
				}
				reworded := ask
				reworded.Question, reworded.Options = source.Question, source.Options
				options, err := json.Marshal(source.Options)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(t.Context(), `update asks set question = $2, options = $3, edited_at = now() where id = $1::uuid`,
					id, source.Question, options); err != nil {
					t.Fatal(err)
				}
				apitest.AppendAskEventAsAnEarlierRelease(t, database, issue.Key, "ask.edited", model.NewAskEditEventPayload(
					reworded, model.NewAskEditPrevious(ask), model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, model.ReferenceChanges{}, ""))
			}
			var authored string
			if err := database.Pool.QueryRow(t.Context(), `select f.found_text,
				jsonb_build_object('question', k.question, 'options', k.options, 'answer', `+askrows.NodeAnswerJSONOf("k")+`)::text
				from asks k join `+askrows.Judged(askrows.ID, askrows.FoundText)+` f on f.id = k.id
				where k.id = $1`, id).Scan(&record.RawSource, &authored); err != nil {
				t.Fatal(err)
			}
			record.AuthoredAsk = json.RawMessage(authored)
			if fixture.Before != "" {
				if _, err := database.Pool.Exec(t.Context(), `
					update asks k set question = e.payload->'previous'->>'question', options = e.payload->'previous'->'options'
					from events e where k.id = $1 and e.payload->>'id' = k.id::text and e.type = 'ask.edited'
				`, id); err != nil {
					t.Fatalf("restore the fixture's decided wording as an older release did, with no event: %v", err)
				}
				testserver.AwaitBackgroundWrites(t, served)
				testserver.SafeHorizon(t, served)
				cut := apitest.DatabaseCut(t, database)
				apitest.FillTextVersionsPast(t, database, cut)
				record.AsOf, record.SourceUnknown = cut.String(), true
			}
		case "comment", "message":
			path := "/api/v1/issues/" + issue.Key + "/" + fixture.Kind + "s"
			written := apitest.AsOfWrite(t, handler, http.MethodPost, path, map[string]any{"body": string(input)}, "alice")
			post := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, written)
			id = post.ID
			if err := database.Pool.QueryRow(t.Context(), `select body from `+fixture.Kind+`s where id = $1`, id).Scan(&record.RawSource); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("%s: unsupported search kind %q", fixture.Name, fixture.Kind)
		}
		target := "/api/v1/search/results?" + url.Values{
			"q": {fixture.Query}, "project": {project}, "keywords_only": {"true"}, "limit": {strconv.Itoa(api.SearchMaxLimitForTest)},
		}.Encode()
		if record.AsOf != "" {
			target += "&as_of=" + url.QueryEscape(record.AsOf)
		}
		mark := counter.Mark()
		answer := apitest.TreesRequest(t, handler, target, true)
		if got := answer.Header().Get(contracts.DispatchAsOfHeader); got != record.AsOf {
			t.Fatalf("%s: response cut %q, want %q", fixture.Name, got, record.AsOf)
		}
		hit := apitest.RawSearchHit(t, apitest.RawSearchResults(t, answer), fixture.Kind, id)
		record.AbsentFields = answer.Header().Get(contracts.DispatchAsOfAbsentHeader)
		record.SnippetTree = hit["snippet_tree"]
		if raw, held := hit["snippet_tree_task_comments"]; held {
			record.TaskCommentsHeld = true
			if err := json.Unmarshal(raw, &record.TaskComments); err != nil {
				t.Fatal(err)
			}
		}
		if record.SourceUnknown {
			absent := apitest.AbsentPointers(record.AbsentFields)
			if _, held := hit["snippet"]; held || len(record.SnippetTree) != 0 ||
				!slices.Contains(absent, "/results/*/snippet") || !slices.Contains(absent, "/results/*/snippet_tree") {
				t.Fatalf("%s: unknown wording was not omitted and named absent: %s", fixture.Name, answer.Body.String())
			}
		} else {
			snippet := apitest.RawString(t, hit["snippet"])
			record.Snippet = &snippet
			if len(record.SnippetTree) == 0 {
				t.Fatalf("%s: real search returned no snippet_tree", fixture.Name)
			}
		}
		counter.Mu.Lock()
		var statements []apitest.SentStatement
		for _, statement := range counter.Sent[mark:] {
			if strings.Contains(statement.Sql, "strpos(lower(txt.text), lower(q.term))") {
				statements = append(statements, statement)
			}
		}
		counter.Mu.Unlock()
		if len(statements) != 1 {
			t.Fatalf("%s: request sent %d search statements, want 1", fixture.Name, len(statements))
		}
		statement := statements[0]
		statement.Args = slices.DeleteFunc(slices.Clone(statement.Args), func(arg any) bool {
			_, mode := arg.(pgx.QueryExecMode)
			return mode
		})
		searchTaskOriginColumns(t, database, statement, fixture.Kind, id, &record)
		term, ok := statement.Args[3].(string)
		if !ok {
			t.Fatalf("%s: search's $4 term is %T", fixture.Name, statement.Args[3])
		}
		var normalized string
		if err := database.Pool.QueryRow(t.Context(), `with origin_start as (
			select case when $2::text <> '' and strpos(lower($1::text), lower($2)) > 0
			            then greatest(1, strpos(lower($1), lower($2)) - 1500) else 1 end as at
		), origin_window as (select at, substr($1::text, at, 4000) as text from origin_start)
		select at, text, search_text(text) from origin_window`, record.RawSource, term).
			Scan(&record.WindowStart, &record.RawWindow, &normalized); err != nil {
			t.Fatal(err)
		}
		if normalized != record.NormalizedWindow {
			t.Fatalf("%s: raw source/window does not reconstruct the real statement's src.text", fixture.Name)
		}
		mode := texttrees.ModeOfKind(fixture.Kind)
		source := record.NormalizedWindow
		if !record.PairFree {
			source = ""
		}
		record.MarkedMarkdown = pmdoc.SearchSnippet(record.Headline, source, record.StartSel, record.StopSel, mode).Markdown
		record.StatementSnippet = core.MarkSnippetForTest(record.MarkedMarkdown, record.StartSel, record.StopSel)
		if record.Snippet != nil && record.StatementSnippet != *record.Snippet {
			t.Fatalf("%s: SearchSnippet differs from the real scanner's snippet", fixture.Name)
		}
		var wire bytes.Buffer
		if err := json.Compact(&wire, pmdoc.DisplaySnippetJSON(record.MarkedMarkdown, record.StartSel, record.StopSel, mode)); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(json.RawMessage(wire.Bytes()))
		record.StatementTree = encoded
		if err != nil || record.Snippet != nil && !bytes.Equal(encoded, record.SnippetTree) {
			t.Fatalf("%s: SearchSnippet tree differs from the real scanner's tree: %v", fixture.Name, err)
		}
		plain := apitest.TreesRequest(t, handler, target, false)
		plainHit := apitest.RawSearchHit(t, apitest.RawSearchResults(t, plain), fixture.Kind, id)
		if _, held := plainHit["snippet_tree_task_comments"]; held {
			t.Fatalf("%s: non-tree request returned task-comment metadata", fixture.Name)
		}
		if _, held := plainHit["snippet_tree"]; held {
			t.Fatalf("%s: non-tree request returned a snippet tree", fixture.Name)
		}
		records = append(records, record)
	}
	for _, record := range records {
		if record.WindowStartsWith != "" && !strings.HasPrefix(record.RawWindow, record.WindowStartsWith) {
			t.Errorf("%s: PostgreSQL window starts %q, want prefix %q (start %d)", record.Name, searchTaskOriginHead(record.RawWindow), record.WindowStartsWith, record.WindowStart)
		}
		if record.WindowEndsWith != "" && !strings.HasSuffix(record.RawWindow, record.WindowEndsWith) {
			t.Errorf("%s: PostgreSQL window does not end %q", record.Name, record.WindowEndsWith)
		}
		if record.WindowLacks != "" && strings.Contains(record.RawWindow, record.WindowLacks) {
			t.Errorf("%s: PostgreSQL window still holds %q", record.Name, record.WindowLacks)
		}
		if record.CutContains != "" && !strings.Contains(record.MarkedMarkdown, record.CutContains) {
			t.Errorf("%s: snippet no longer holds %q", record.Name, record.CutContains)
		}
		if record.CutLacks != "" && strings.Contains(record.MarkedMarkdown, record.CutLacks) {
			t.Errorf("%s: snippet still holds %q", record.Name, record.CutLacks)
		}
		if record.Partial {
			plain := strings.NewReplacer(record.StartSel, "", record.StopSel, "").Replace(record.MarkedMarkdown)
			if plain == record.NormalizedWindow {
				t.Errorf("%s: intended Go partial cut returned the whole SQL window", record.Name)
			}
		}
	}
	return records
}

func searchTaskOriginRead(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(searchTaskOriginDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func searchTaskOriginReadJSON(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func searchTaskOriginSHA(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func searchTaskOriginMarkdown(t *testing.T, name string, data []byte) string {
	t.Helper()
	if filepath.Ext(name) != ".json" {
		return string(data)
	}
	var markdown string
	if err := json.Unmarshal(data, &markdown); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return markdown
}

func searchTaskOriginVersion(t *testing.T, database *store.Store, id, markdown string) int {
	t.Helper()
	var number int
	if err := database.Pool.QueryRow(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1::uuid, coalesce(max(number), 0) + 1, $2, '[]'::jsonb from artifact_versions where artifact_id = $1::uuid
		returning number`, id, markdown).Scan(&number); err != nil {
		t.Fatal(err)
	}
	return number
}

func searchTaskOriginColumns(t *testing.T, database *store.Store, statement apitest.SentStatement, kind, id string, record *searchTaskOriginRecord) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range core.SearchScanSettingsForTest((*core.SearchKeywordScanForTest), time.Minute) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tx.Query(ctx, statement.Sql, statement.Args...)
	if err != nil {
		t.Fatalf("run the recorded search statement: %v", err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		columns := make(map[string]any, len(values))
		for index, field := range rows.FieldDescriptions() {
			columns[field.Name] = values[index]
		}
		if columns["kind"] != kind || columns["id"] != id {
			continue
		}
		if found {
			t.Fatalf("repeated %s hit %s", kind, id)
		}
		found = true
		record.Headline = columns["headline"].(string)
		record.NormalizedWindow = columns["text"].(string)
		record.StartSel = columns["start_sel"].(string)
		record.StopSel = columns["stop_sel"].(string)
		record.PairFree = columns["is_free"].(bool)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("recorded search statement returned no %s hit %s", kind, id)
	}
}

func searchTaskOriginHead(text string) string {
	if len(text) > 48 {
		return text[:48]
	}
	return text
}
