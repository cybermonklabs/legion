//go:build testhooks

package search_test

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func zzPairs(first, second string) (words []string) {
	for _, a := range first {
		for _, b := range second {
			words = append(words, string(a)+string(b))
		}
	}
	return words
}

const zzLetters, zzDigits = "abcdfghijklmnopqrstuvwxyz", "0123456789"

var (
	zzHeld    = append(zzPairs(zzLetters, zzDigits), zzPairs(zzDigits, zzLetters)...)
	zzNowhere = zzPairs("bcdfghjklmnpqrstvwxz", "bcdfghjklmnpqrtvwxz")
)

func zzCompounds(n int) []string {
	all := make([]string, n)
	for i := range all {
		all[i] = zzHeld[2*i] + "-" + zzHeld[2*i+1]
	}
	return all
}

type zzWorld struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	logged   *apitest.LogBuffer
	indexes  []string
	issues   map[string]string
	seen     int
}

func (w *zzWorld) say(format string, args ...any) {
	fmt.Printf("ZZ %s\n", fmt.Sprintf(format, args...))
}

func (w *zzWorld) comments(each int, extra string) {
	w.t.Helper()
	body := strings.Join(zzHeld, " ") + " " + strings.Join(zzCompounds(166), " ") + " " + extra
	for _, project := range []string{"HOME", "SIDE", "OPEN"} {
		for range each {
			apitest.SearchComment(w.t, w.handler, w.issues[project], "alice", body)
		}
	}
	apitest.DrainSearchItems(w.t, w.t.Context(), w.database)
}

func (w *zzWorld) each(compress, statement string) {
	w.t.Helper()
	for _, index := range w.indexes {
		tx, err := w.database.Pool.Begin(w.t.Context())
		if err != nil {
			w.t.Fatal(err)
		}
		if _, err := tx.Exec(w.t.Context(), "set local statement_timeout = 0; set local pg_textsearch.compress_segments = "+compress); err != nil {
			w.t.Fatal(err)
		}
		if _, err := tx.Exec(w.t.Context(), statement, index); err != nil {
			w.t.Fatalf("%s of %s: %v", statement, index, err)
		}
		if err := tx.Commit(w.t.Context()); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *zzWorld) levels() string {
	w.t.Helper()
	var all []string
	for _, index := range []string{"search_items_bm25", "search_items_bm25_comment"} {
		var levels string
		if err := w.database.Pool.QueryRow(w.t.Context(), `select bm25_level_counts($1::text::regclass)::text`, index).Scan(&levels); err != nil {
			w.t.Fatal(err)
		}
		all = append(all, index+" "+levels)
	}
	return strings.Join(all, ", ")
}

func (w *zzWorld) ask(reader, q, rest string) (cell string, refused bool) {
	w.t.Helper()
	mark := len(w.logged.String())
	began := time.Now()
	response := apitest.ServeSearch(w.handler, apitest.SearchAs("/api/v2/search-results?q="+url.QueryEscape(q)+rest, reader, ""))
	took := time.Since(began).Milliseconds()
	logged := w.logged.String()[mark:]
	locks := strings.Count(logged, "too many LWLocks taken")
	if response.Code != http.StatusOK {
		if w.seen < 3 {
			w.seen++
			w.say("  a refusal: %d %.400s", response.Code, response.Body.String())
			for line := range strings.Lines(logged) {
				if strings.Contains(line, "LWLocks") {
					w.say("  its log: %.600s", strings.TrimSpace(line))
				}
			}
		}
		return fmt.Sprintf("%d(locks %d, %dms)", response.Code, locks, took), true
	}
	body := apitest.DecodeBody[struct {
		Items    []any  `json:"items"`
		Total    int    `json:"total"`
		Degraded string `json:"degraded"`
	}](w.t, response)
	return fmt.Sprintf("200(%d of %d %s locks %d, %dms)", len(body.Items), body.Total, body.Degraded, locks, took), locks > 0 || body.Degraded != ""
}

func (w *zzWorld) grid(state string, full bool) {
	w.t.Helper()
	w.say("STATE %s: %s", state, w.levels())
	counts := []struct {
		name string
		q    string
	}{}
	for _, n := range []int{150, 199, 200, 201, 250, 300, 333} {
		if !full && (n == 150 || n == 199) {
			continue
		}
		counts = append(counts, struct{ name, q string }{fmt.Sprint(n), strings.Join(zzHeld[:n], " ")})
	}
	counts = append(counts, struct{ name, q string }{"498 (166 compounds)", strings.Join(zzCompounds(166), " ")},
		struct{ name, q string }{"300 in no item", strings.Join(zzNowhere[:300], " ")})
	for _, one := range []bool{false, true} {
		w.served.Deps.SearchOneKeywordList, w.served.Deps.SearchOneListRestricted = one, one
		for _, reader := range []string{settingFullReader, settingRestrictedReader} {
			for _, project := range []string{"", "&project=HOME"} {
				cells, refusals := []string{}, 0
				for _, count := range counts {
					cell, refused := w.ask(reader, count.q, project)
					if refused {
						refusals++
					}
					cells = append(cells, count.name+": "+cell)
				}
				w.say("  one=%t %.10s project=%q refused %d | %s", one, reader, project, refusals, strings.Join(cells, " | "))
			}
		}
	}
}

func TestZZManyWords(t *testing.T) {
	w := &zzWorld{t: t, issues: map[string]string{}, logged: apitest.CaptureLog(t)}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}}})
	w.handler, w.database, w.served = handler, database, served
	for _, project := range []string{"HOME", "SIDE", "OPEN"} {
		w.issues[project] = apitest.CreateInteractionIssue(t, handler, project, "Host thread", "").Key
	}
	testserver.SeedMember(t, database, deps, settingFullReader, "full", "")
	testserver.SeedMember(t, database, deps, settingRestrictedReader, "restricted", "HOME")
	testserver.SeedMember(t, database, deps, settingRestrictedReader, "restricted", "SIDE")
	indexes, err := database.SearchIndexNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	w.indexes = indexes
	var compress, version string
	if err := database.Pool.QueryRow(t.Context(), `select current_setting('pg_textsearch.compress_segments'), (select extversion from pg_extension where extname = 'pg_textsearch')`).Scan(&compress, &version); err != nil {
		t.Fatal(err)
	}
	w.say("pg_textsearch %s, compress_segments of a session %s, %d indexes", version, compress, len(indexes))
	for _, index := range indexes {
		apitest.SeedExec(t, database, "manual joins of "+index, `alter index `+index+` set (compaction = 'manual')`)
	}
	w.zzTexts()

	w.comments(50, "")
	w.grid("nothing written out", true)
	for pad := range 4 {
		w.comments(1, fmt.Sprintf("zqx%02d", pad))
		w.each("off", `select bm25_spill_index($1::text)`)
		w.each("off", `select bm25_force_merge($1::text)`)
		w.grid(fmt.Sprintf("one segment, blocks as they are, pad %d", pad), true)
	}
	for pad := range 4 {
		w.comments(1, fmt.Sprintf("zqy%02d", pad))
		w.each("on", `select bm25_spill_index($1::text)`)
		w.each("on", `select bm25_force_merge($1::text)`)
		w.grid(fmt.Sprintf("CONTROL one segment, compressed, pad %d", pad), false)
	}
	w.comments(1, "zqz00")
	w.each("off", `select bm25_spill_index($1::text)`)
	w.each("off", `select bm25_force_merge($1::text)`)
	for piece := range 4 {
		w.comments(10, fmt.Sprintf("zqw%02d", piece))
		w.each("off", `select bm25_spill_index($1::text)`)
		w.grid(fmt.Sprintf("several segments, %d added", piece+1), piece == 3)
	}
	w.forms()
	w.edge()
}

func (w *zzWorld) forms() {
	w.t.Helper()
	words := strings.Join(zzHeld[:300], " ")
	for _, one := range []bool{false, true} {
		w.served.Deps.SearchOneKeywordList, w.served.Deps.SearchOneListRestricted = one, one
		for _, form := range []struct{ name, q, rest string }{
			{"quoted 300", `"` + words + `"`, ""},
			{"one word, and 300 quoted", zzHeld[0] + ` "` + words + `"`, ""},
			{"300 and a negation", words + " -" + zzNowhere[0], ""},
			{"250 with or between", strings.Join(zzHeld[:200], " or ")[:997], ""},
			{"one word and 240 negations", zzHeld[300] + " -" + strings.Join(zzHeld[:240], " -"), ""},
			{"keywords only", words, "&keywords_only=true"},
			{"kind comment", words, "&kind=comment"},
			{"kind issue", words, "&kind=issue"},
			{"author", words, "&author=alice"},
			{"at a past time", words, "&as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339))},
			{"150 words of two that stand nowhere", strings.Join(zzHeld[:150], " ") + " " + strings.Join(zzNowhere[:150], " "), ""},
		} {
			cell, _ := w.ask(settingFullReader, form.q, form.rest)
			w.say("FORM one=%t %s (%d units): %s", one, form.name, len(form.q), cell)
		}
	}
	mark := len(w.logged.String())
	response := apitest.DispatchRequest(w.t, w.handler, http.MethodPost, "/api/v2/projects/HOME/related-searches", map[string]any{"title": "Host", "text": words}, "alice")
	w.say("FORM related terms of 300: %d %.200s, locks %d", response.Code, response.Body.String(), strings.Count(w.logged.String()[mark:], "LWLocks"))
}

func (w *zzWorld) edge() {
	w.t.Helper()
	for _, one := range []bool{false, true} {
		w.served.Deps.SearchOneKeywordList, w.served.Deps.SearchOneListRestricted = one, one
		low, high := 1, 333
		for low < high {
			middle := (low + high) / 2
			if _, refused := w.ask(settingFullReader, strings.Join(zzHeld[:middle], " "), ""); refused {
				high = middle
			} else {
				low = middle + 1
			}
		}
		_, refused := w.ask(settingFullReader, strings.Join(zzHeld[:low], " "), "")
		w.say("EDGE one=%t: the fewest words refused: %d (%t)", one, low, refused)
	}
}

func (w *zzWorld) zzTexts() {
	w.t.Helper()
	root, err := filepath.Abs("../../../../../../..")
	if err != nil {
		w.t.Fatal(err)
	}
	for _, kind := range []string{".md", ".go", ".sum", ".json"} {
		var files []string
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() && strings.HasSuffix(path, kind) && !strings.Contains(path, "node_modules") && !strings.Contains(path, "/.git/") {
				files = append(files, path)
			}
			return nil
		})
		step := max(1, len(files)/400)
		var windows []string
		for at := 0; at < len(files); at += step {
			raw, err := os.ReadFile(files[at])
			if err != nil {
				continue
			}
			units := utf16.Encode([]rune(strings.ToValidUTF8(strings.ReplaceAll(string(raw), "\x00", ""), "")))
			for from := 0; from+1000 <= len(units) && from < 20000; from += 1000 {
				windows = append(windows, string(utf16.Decode(units[from:from+1000])))
			}
		}
		if len(windows) == 0 {
			w.say("TEXTS %s: none", kind)
			continue
		}
		var n, over int
		var half, high, most float64
		if err := w.database.Pool.QueryRow(w.t.Context(), `select count(*), percentile_cont(0.5) within group (order by n), percentile_cont(0.99) within group (order by n), max(n), count(*) filter (where n >= 190)
			from (select cardinality(tsvector_to_array(to_tsvector('english', t))) as n from unnest($1::text[]) t) s`, windows).Scan(&n, &half, &high, &most, &over); err != nil {
			w.t.Fatal(err)
		}
		w.say("TEXTS %s: %d pieces of 1000 units of %d files: different words p50 %.0f, p99 %.0f, most %.0f; 190 or more: %d", kind, n, len(files), half, high, most, over)
	}
	slices.Sort(w.indexes)
}
