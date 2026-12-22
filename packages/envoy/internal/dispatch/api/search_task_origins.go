package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// asOfReachMargin is the margin the stores of the as-of searches' servers compute the keyword
// table's reach with (store.Store.TextVersionsReachMargin), on the server and on the fill alike:
// 50 ms where every serving process computes it with 1 s, so each search at a cut waits that much
// less on the database's clock (fillTextVersionsPast).
const asOfReachMargin = 50 * time.Millisecond

const searchTaskOriginBase = "f6e969538d9747d457ad3cf40e39593b7e7e07c6"
const searchTaskOriginDir = "testdata/search_task_origins"
const searchTaskOriginCommand = `bazel run //packages/envoy/cmd/corpus-measure -- search-origin-capture --database-url "$SCRATCH_PG_URL" --base f6e969538d9747d457ad3cf40e39593b7e7e07c6 --corpus "$CORPUS_DIR" --output "$OUTPUT"`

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

// CaptureSearchOrigins records the observed search-origin rows. The baseline declaration is
// checked against the pinned base; the caller must establish the checkout's identity.
func CaptureSearchOrigins(ctx context.Context, out io.Writer, databaseURL, directory, destination, base string) (err error) {
	if base != searchTaskOriginBase {
		return fmt.Errorf("--base must declare the pinned baseline %s; see testdata/search_task_origins/README.md", searchTaskOriginBase)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	counter := &statementCounter{}
	fixture, err := openMeasurementFixture(ctx, databaseURL, counter, time.Hour)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, fixture.close()) }()
	_, err = observeSearchTaskOrigins(ctx, out, fixture.handler, fixture.database, fixture.served, counter, directory, destination)
	return err
}

// The capture and the ordinary producer test read the same named sources with the same API.
func observeSearchTaskOrigins(ctx context.Context, out io.Writer, handler http.Handler, database *store.Store, served *server, counter *statementCounter, directory, destination string) ([]searchTaskOriginRecord, error) {
	var fixtures []searchTaskOriginFixture
	if err := readOriginJSON(filepath.Join(directory, "cases.json"), &fixtures); err != nil {
		return nil, err
	}
	if len(fixtures) == 0 {
		return nil, errors.New("no search-origin source fixtures")
	}
	database.TextVersionsReachMargin = asOfReachMargin
	capture := struct {
		Base       string                   `json:"base"`
		Command    string                   `json:"command"`
		PostgreSQL string                   `json:"postgresql"`
		Collation  string                   `json:"lc_collate"`
		CType      string                   `json:"lc_ctype"`
		Records    []searchTaskOriginRecord `json:"records"`
	}{Base: searchTaskOriginBase, Command: searchTaskOriginCommand}
	// PostgreSQL 16 removed the lc_collate and lc_ctype settings; the database's own row holds them.
	if err := database.Pool.QueryRow(ctx, `select version(), datcollate, datctype from pg_database where datname = current_database()`).
		Scan(&capture.PostgreSQL, &capture.Collation, &capture.CType); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(fixtures))
	for index, fixture := range fixtures {
		if fixture.Name == "" || seen[fixture.Name] || fixture.File == "" || fixture.Query == "" || len(fixture.Rows) == 0 {
			return nil, fmt.Errorf("empty or repeated fixture identity, source, query or case-table rows: %+v", fixture)
		}
		seen[fixture.Name] = true
		input, err := os.ReadFile(filepath.Join(directory, fixture.File))
		if err != nil {
			return nil, err
		}
		record := searchTaskOriginRecord{searchTaskOriginFixture: fixture, InputSHA256: searchTaskOriginSHA(input)}
		// Each source has its own project, so the result is selected by real kind/id and never
		// displaced by an earlier fixture with the same query word.
		project := fmt.Sprintf("OR%03d", index)
		if _, err := originPost[json.RawMessage](ctx, handler, "/api/v1/projects", http.StatusCreated, map[string]string{"key": project, "name": project + " project"}); err != nil {
			return nil, err
		}
		issue, err := originPost[model.Issue](ctx, handler, "/api/v1/issues", http.StatusCreated, map[string]string{
			"project": project, "title": "Search source capture", "spec": "Source capture owner.",
		})
		if err != nil {
			return nil, err
		}
		var id string
		switch fixture.Kind {
		case "document":
			owner := "/api/v1/issues/" + issue.Key + "/artifacts"
			name := fixture.Name + ".md"
			if err := requireFreshOriginArtifact(ctx, handler, owner, name); err != nil {
				return nil, err
			}
			document, err := originPost[struct {
				Artifact model.Artifact `json:"artifact"`
			}](ctx, handler, owner, 0, map[string]string{"name": name})
			if err != nil {
				return nil, err
			}
			id = document.Artifact.ID
			record.RawSource, err = searchTaskOriginMarkdown(fixture.File, input)
			if err != nil {
				return nil, err
			}
			version, err := searchTaskOriginVersion(ctx, database, id, record.RawSource)
			if err != nil {
				return nil, err
			}
			if fixture.After != "" {
				cut, err := originCut(ctx, served, database)
				if err != nil {
					return nil, err
				}
				after, err := os.ReadFile(filepath.Join(directory, fixture.After))
				if err != nil {
					return nil, err
				}
				record.AfterSHA256 = searchTaskOriginSHA(after)
				markdown, err := searchTaskOriginMarkdown(fixture.After, after)
				if err != nil {
					return nil, err
				}
				if _, err := searchTaskOriginVersion(ctx, database, id, markdown); err != nil {
					return nil, err
				}
				if err := fillOriginCut(ctx, database, cut); err != nil {
					return nil, err
				}
				record.AsOf = cut.String()
			}
			var stored string
			if err := database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 and number = $2`, id, version).Scan(&stored); err != nil {
				return nil, err
			}
			if stored != record.RawSource {
				return nil, fmt.Errorf("%s: stored document bytes differ from the source file", fixture.Name)
			}
		case "ask":
			var source searchTaskOriginAsk
			if filepath.Ext(fixture.File) == ".md" {
				source.Question = string(input)
			} else if err := json.Unmarshal(input, &source); err != nil {
				return nil, fmt.Errorf("%s: %w", fixture.File, err)
			}
			initial := source
			if fixture.Before != "" {
				before, err := os.ReadFile(filepath.Join(directory, fixture.Before))
				if err != nil {
					return nil, err
				}
				record.BeforeSHA256 = searchTaskOriginSHA(before)
				if err := json.Unmarshal(before, &initial); err != nil {
					return nil, err
				}
			}
			question, truncated := text.HeadUnits16(initial.Question, maxAskInputUnits)
			ask, err := originPost[model.Ask](ctx, handler, "/api/v1/issues/"+issue.Key+"/asks", 0, map[string]any{
				"question": question, "options": initial.Options,
			})
			if err != nil {
				return nil, err
			}
			id = ask.ID
			if truncated || fixture.Name == "ask-question-crlf" {
				// Reproduce question bytes an earlier release could store: long wording and
				// carriage returns. Keep the captured source intact for the search comparison.
				if _, err := database.Pool.Exec(ctx, `update asks set question = $2 where id = $1::uuid`, id, initial.Question); err != nil {
					return nil, fmt.Errorf("seed an earlier build's ask question: %w", err)
				}
				var stored string
				if err := database.Pool.QueryRow(ctx, `select question from asks where id = $1::uuid`, id).Scan(&stored); err != nil {
					return nil, err
				}
				if stored != initial.Question || fixture.Name == "ask-question-crlf" && strings.Count(stored, "\r") != 5 {
					return nil, fmt.Errorf("%s: seeded question differs from the captured bytes", fixture.Name)
				}
			}
			if initial.Answer != nil {
				body := map[string]any{"selected": initial.Answer.Selected, "expected_edited_at": nil}
				if initial.Answer.Text != nil {
					body["text"] = *initial.Answer.Text
				}
				ask, err = originPost[model.Ask](ctx, handler, "/api/v1/asks/"+id+"/answer", 0, body)
				if err != nil {
					return nil, err
				}
			}
			if fixture.Before != "" {
				if ask.Answer == nil {
					return nil, fmt.Errorf("%s: a wording restoration requires an answered ask", fixture.Name)
				}
				// Same older-release state as TestAnAsksWordingARestoreChangedIsNamedAbsentAtTheCut:
				// an edit event with the new wording, then the real undated restoration.
				reworded := ask
				reworded.Question, reworded.Options = source.Question, source.Options
				options, err := json.Marshal(source.Options)
				if err != nil {
					return nil, err
				}
				if _, err := database.Pool.Exec(ctx, `update asks set question = $2, options = $3, edited_at = now() where id = $1::uuid`,
					id, source.Question, options); err != nil {
					return nil, err
				}
				if err := recordEarlierAskEvent(ctx, database, issue.Key, "ask.edited", model.NewAskEditEventPayload(
					reworded, model.NewAskEditPrevious(ask), model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, model.ReferenceChanges{}, "")); err != nil {
					return nil, err
				}
			}
			var authored string
			if err := database.Pool.QueryRow(ctx, `select `+askSearchTextOf("k")+`,
				jsonb_build_object('question', k.question, 'options', k.options, 'answer', `+asks.NodeAnswerJSONOf("k")+`)::text
				from asks k where k.id = $1`, id).Scan(&record.RawSource, &authored); err != nil {
				return nil, err
			}
			record.AuthoredAsk = json.RawMessage(authored)
			if fixture.Before != "" {
				restorer, ok := served.deps.Docs.(interface {
					RestoreDecidedWordings(context.Context) (int, int, error)
				})
				if !ok {
					return nil, errors.New("measurement server's document service has no wording restoration")
				}
				if restored, _, err := restorer.RestoreDecidedWordings(ctx); err != nil || restored != 1 {
					return nil, fmt.Errorf("restore the fixture's decided wording: restored %d, error %v", restored, err)
				}
				cut, err := originCut(ctx, served, database)
				if err != nil {
					return nil, err
				}
				if err := fillOriginCut(ctx, database, cut); err != nil {
					return nil, err
				}
				record.AsOf, record.SourceUnknown = cut.String(), true
			}
		case "comment", "message":
			path := "/api/v1/issues/" + issue.Key + "/" + fixture.Kind + "s"
			post, err := originPost[struct {
				ID string `json:"id"`
			}](ctx, handler, path, 0, map[string]any{"body": string(input)})
			if err != nil {
				return nil, err
			}
			id = post.ID
			// The table name is one of this switch's two constants, not fixture SQL.
			if err := database.Pool.QueryRow(ctx, `select body from `+fixture.Kind+`s where id = $1`, id).Scan(&record.RawSource); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%s: unsupported search kind %q", fixture.Name, fixture.Kind)
		}
		target := "/api/v1/search/results?" + url.Values{
			"q": {fixture.Query}, "project": {project}, "keywords_only": {"true"}, "limit": {strconv.Itoa(searchMaxLimit)},
		}.Encode()
		if record.AsOf != "" {
			target += "&as_of=" + url.QueryEscape(record.AsOf)
		}
		mark := counter.mark()
		hit, headers, err := readOriginHit(ctx, handler, target, fixture.Kind, id, true)
		if err != nil {
			return nil, err
		}
		if got := headers.Get(contracts.DispatchAsOfHeader); got != record.AsOf {
			return nil, fmt.Errorf("%s: response cut %q, want %q", fixture.Name, got, record.AsOf)
		}
		record.AbsentFields = headers.Get(contracts.DispatchAsOfAbsentHeader)
		record.SnippetTree = hit["snippet_tree"]
		if raw, held := hit["snippet_tree_task_comments"]; held {
			record.TaskCommentsHeld = true
			if err := json.Unmarshal(raw, &record.TaskComments); err != nil {
				return nil, err
			}
		}
		if record.SourceUnknown {
			// The header names each member as asof.AbsentFields writes it, * for every result.
			absent := originAbsentPointers(record.AbsentFields)
			if _, held := hit["snippet"]; held || len(record.SnippetTree) != 0 ||
				!slices.Contains(absent, "/results/*/snippet") || !slices.Contains(absent, "/results/*/snippet_tree") {
				return nil, fmt.Errorf("%s: unknown wording was not omitted and named absent: %v", fixture.Name, hit)
			}
		} else {
			var snippet string
			if err := json.Unmarshal(hit["snippet"], &snippet); err != nil {
				return nil, fmt.Errorf("%s: decode snippet: %w", fixture.Name, err)
			}
			record.Snippet = &snippet
			if len(record.SnippetTree) == 0 {
				return nil, fmt.Errorf("%s: real search returned no snippet_tree", fixture.Name)
			}
		}
		counter.mu.Lock()
		var statements []sentStatement
		for _, statement := range counter.sent[mark:] {
			if strings.Contains(statement.sql, "strpos(lower(txt.text), lower(q.term))") {
				statements = append(statements, statement)
			}
		}
		counter.mu.Unlock()
		if len(statements) != 1 {
			return nil, fmt.Errorf("%s: request sent %d search statements, want 1", fixture.Name, len(statements))
		}
		statement := statements[0]
		// As in searchStatementSent, discard the store's query-execution mode. At a cut
		// the tracer recorded asof.Bind's complete SQL, including its source shadows.
		statement.args = slices.DeleteFunc(slices.Clone(statement.args), func(arg any) bool {
			_, mode := arg.(pgx.QueryExecMode)
			return mode
		})
		if err := searchTaskOriginColumns(ctx, database, statement, fixture.Kind, id, &record); err != nil {
			return nil, err
		}
		term, ok := statement.args[3].(string)
		if !ok {
			return nil, fmt.Errorf("%s: search's $4 term is %T", fixture.Name, statement.args[3])
		}
		// Only PostgreSQL computes the character start. Check the resulting normalized
		// window against the actual statement's src.text; do not emulate lower/strpos in Go.
		var normalized string
		if err := database.Pool.QueryRow(ctx, `with origin_start as (
			select case when $2::text <> '' and strpos(lower($1::text), lower($2)) > 0
			            then greatest(1, strpos(lower($1), lower($2)) - 1500) else 1 end as at
		), origin_window as (select at, substr($1::text, at, 4000) as text from origin_start)
		select at, text, search_text(text) from origin_window`, record.RawSource, term).
			Scan(&record.WindowStart, &record.RawWindow, &normalized); err != nil {
			return nil, err
		}
		if normalized != record.NormalizedWindow {
			return nil, fmt.Errorf("%s: raw source/window does not reconstruct the real statement's src.text", fixture.Name)
		}
		mode := texttrees.ModeOfKind(fixture.Kind)
		source := record.NormalizedWindow
		if !record.PairFree {
			source = ""
		}
		record.MarkedMarkdown = pmdoc.SearchSnippet(record.Headline, source, record.StartSel, record.StopSel, mode).Markdown
		record.StatementSnippet = markSnippet(record.MarkedMarkdown, record.StartSel, record.StopSel)
		if record.Snippet != nil && record.StatementSnippet != *record.Snippet {
			return nil, fmt.Errorf("%s: SearchSnippet differs from the real scanner's snippet", fixture.Name)
		}
		var wire bytes.Buffer
		if err := json.Compact(&wire, pmdoc.DisplaySnippetJSON(record.MarkedMarkdown, record.StartSel, record.StopSel, mode)); err != nil {
			return nil, err
		}
		// The HTTP encoder escapes HTML; compare both through that same encoder.
		encoded, err := json.Marshal(json.RawMessage(wire.Bytes()))
		record.StatementTree = encoded
		if err != nil || record.Snippet != nil && !bytes.Equal(encoded, record.SnippetTree) {
			return nil, fmt.Errorf("%s: SearchSnippet tree differs from the real scanner's tree: %v", fixture.Name, err)
		}
		if destination == "" {
			plainHit, _, err := readOriginHit(ctx, handler, target, fixture.Kind, id, false)
			if err != nil {
				return nil, err
			}
			if _, held := plainHit["snippet_tree_task_comments"]; held {
				return nil, fmt.Errorf("%s: non-tree request returned task-comment metadata", fixture.Name)
			}
			if _, held := plainHit["snippet_tree"]; held {
				return nil, fmt.Errorf("%s: non-tree request returned a snippet tree", fixture.Name)
			}
		}
		capture.Records = append(capture.Records, record)
	}
	if destination != "" {
		var data bytes.Buffer
		encoder := json.NewEncoder(&data)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(capture); err != nil {
			return nil, err
		}
		if err := os.WriteFile(destination, data.Bytes(), 0o644); err != nil {
			return nil, err
		}
		fmt.Fprintf(out, "wrote %s: %d real PostgreSQL baseline records\n", destination, len(capture.Records))
	}
	// Write every observed response before checking intended boundaries, so a failed
	// boundary reports actual evidence rather than losing the other fixture records.
	var failures error
	for _, record := range capture.Records {
		if record.WindowStartsWith != "" && !strings.HasPrefix(record.RawWindow, record.WindowStartsWith) {
			failures = errors.Join(failures, fmt.Errorf("%s: PostgreSQL window starts %q, want prefix %q (start %d)", record.Name, searchTaskOriginHead(record.RawWindow), record.WindowStartsWith, record.WindowStart))
		}
		if record.WindowEndsWith != "" && !strings.HasSuffix(record.RawWindow, record.WindowEndsWith) {
			failures = errors.Join(failures, fmt.Errorf("%s: PostgreSQL window does not end %q", record.Name, record.WindowEndsWith))
		}
		if record.WindowLacks != "" && strings.Contains(record.RawWindow, record.WindowLacks) {
			failures = errors.Join(failures, fmt.Errorf("%s: PostgreSQL window still holds %q", record.Name, record.WindowLacks))
		}
		if record.CutContains != "" && !strings.Contains(record.MarkedMarkdown, record.CutContains) {
			failures = errors.Join(failures, fmt.Errorf("%s: snippet no longer holds %q", record.Name, record.CutContains))
		}
		if record.CutLacks != "" && strings.Contains(record.MarkedMarkdown, record.CutLacks) {
			failures = errors.Join(failures, fmt.Errorf("%s: snippet still holds %q", record.Name, record.CutLacks))
		}
		if record.Partial {
			plain := strings.NewReplacer(record.StartSel, "", record.StopSel, "").Replace(record.MarkedMarkdown)
			if plain == record.NormalizedWindow {
				failures = errors.Join(failures, fmt.Errorf("%s: intended Go partial cut returned the whole SQL window", record.Name))
			}
		}
	}
	return capture.Records, failures
}

func readOriginJSON(path string, into any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func searchTaskOriginSHA(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func searchTaskOriginMarkdown(name string, data []byte) (string, error) {
	if filepath.Ext(name) != ".json" {
		return string(data), nil
	}
	// A JSON string keeps CRLF bytes explicit and immune to checkout newline conversion.
	var markdown string
	if err := json.Unmarshal(data, &markdown); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return markdown, nil
}

func searchTaskOriginVersion(ctx context.Context, database *store.Store, id, markdown string) (int, error) {
	var number int
	// Match the older-build insert used by document_search_trigger_test.go. No writer
	// parses/canonicalizes the source: upper boxes, CRLF and exact boundary bytes survive.
	if err := database.Pool.QueryRow(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1::uuid, coalesce(max(number), 0) + 1, $2, '[]'::jsonb from artifact_versions where artifact_id = $1::uuid
		returning number`, id, markdown).Scan(&number); err != nil {
		return 0, err
	}
	return number, nil
}

func searchTaskOriginColumns(ctx context.Context, database *store.Store, statement sentStatement, kind, id string, record *searchTaskOriginRecord) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range searchScanSettings(searchKeywordScan, time.Minute) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, statement.sql, statement.args...)
	if err != nil {
		return fmt.Errorf("run the recorded search statement: %w", err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return err
		}
		columns := make(map[string]any, len(values))
		for index, field := range rows.FieldDescriptions() {
			columns[field.Name] = values[index]
		}
		if columns["kind"] != kind || columns["id"] != id {
			continue
		}
		if found {
			return fmt.Errorf("repeated %s hit %s", kind, id)
		}
		found = true
		record.Headline = columns["headline"].(string)
		record.NormalizedWindow = columns["text"].(string)
		record.StartSel = columns["start_sel"].(string)
		record.StopSel = columns["stop_sel"].(string)
		record.PairFree = columns["is_free"].(bool)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("recorded search statement returned no %s hit %s", kind, id)
	}
	return nil
}

func searchTaskOriginHead(text string) string {
	if len(text) > 48 {
		return text[:48]
	}
	return text
}
