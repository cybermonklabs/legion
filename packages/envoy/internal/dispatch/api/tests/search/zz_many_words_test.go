//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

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
	w.write(each, strings.Join(zzHeld, " ")+" "+strings.Join(zzCompounds(166), " ")+" "+extra)
}

func (w *zzWorld) write(each int, body string) {
	w.t.Helper()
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
	locks := strings.Count(logged, "LWLocks")
	if response.Code != http.StatusOK {
		if w.seen < 2 || response.Code != http.StatusInternalServerError {
			w.seen++
			w.say("  a refusal: %d %.400s", response.Code, response.Body.String())
			w.say("  its log: %.1500s", strings.TrimSpace(logged))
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
	for _, n := range []int{150, 199, 200, 201, 250, 333} {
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


func zzNew(t *testing.T) *zzWorld {
	logged, logger := apitest.ServerLog()
	w := &zzWorld{t: t, issues: map[string]string{}, logged: logged}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger, SearchTestOptions: apitest.SearchTestOptions{Embedder: &apitest.FakeEmbedder{}}})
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
	for _, index := range indexes {
		apitest.SeedExec(t, database, "manual joins of "+index, `alter index `+index+` set (compaction = 'manual')`)
	}
	return w
}

func (w *zzWorld) lists(one bool) {
	w.served.Deps.SearchOneKeywordList, w.served.Deps.SearchOneListRestricted = one, one
}

func TestZZAligned(t *testing.T) {
	w := zzNew(t)
	w.comments(2, "")
	for pad := range 4 {
		w.comments(1, fmt.Sprintf("zqx%02d", pad))
		w.each("off", `select bm25_spill_index($1::text)`)
		w.each("off", `select bm25_force_merge($1::text)`)
		w.grid(fmt.Sprintf("one segment, few items, pad %d", pad), true)
		w.lists(false)
		_, wide := w.ask(settingFullReader, strings.Join(zzHeld[:250], " "), "")
		_, narrow := w.ask(settingFullReader, strings.Join(zzHeld[:250], " "), "&project=HOME")
		if wide {
			w.forms("wide", "")
		}
		if narrow {
			w.forms("narrow", "&project=HOME")
		}
	}
}

func TestZZSeveral(t *testing.T) {
	w := zzNew(t)
	for piece := range 4 {
		w.comments(2, "zqw0123456"[:5+piece])
		w.each("off", `select bm25_spill_index($1::text)`)
		w.grid(fmt.Sprintf("%d segments not joined", piece+1), true)
	}
}

func TestZZSplit(t *testing.T) {
	w := zzNew(t)
	halves := []string{strings.Join(zzHeld[:125], " "), strings.Join(zzHeld[125:250], " ")}
	for _, half := range halves {
		for pad := range 4 {
			w.write(1, half+" "+"zqv0123456"[:5+pad])
			w.each("off", `select bm25_spill_index($1::text)`)
		}
	}
	try := func(state string) {
		for _, one := range []bool{false, true} {
			w.lists(one)
			for _, project := range []string{"", "&project=HOME"} {
				cell, _ := w.ask(settingFullReader, strings.Join(zzHeld[:250], " "), project)
				w.say("SPLIT %s, %s, one=%t project=%q, 250 words: %s", state, w.levels(), one, project, cell)
			}
		}
	}
	try("each segment holds 125 of them")
	for pad := range 4 {
		w.write(1, strings.Join(halves, " ")+" "+"zqu0123456"[:5+pad])
		w.each("off", `select bm25_spill_index($1::text)`)
	}
	try("CONTROL four more segments hold all 250")
}

func (w *zzWorld) forms(path, rest string) {
	w.t.Helper()
	words := strings.Join(zzHeld[:250], " ")
	past := "&as_of=" + url.QueryEscape(time.Now().UTC().Add(-50*time.Millisecond).Format("2006-01-02T15:04:05.000Z"))
	for _, one := range []bool{false, true} {
		w.lists(one)
		for _, form := range []struct{ name, q, rest string }{
			{"250 words", words, ""},
			{"250 words in quotes", `"` + words + `"`, ""},
			{"one word, and 250 in quotes", zzHeld[0] + ` "` + words + `"`, ""},
			{"250 words and a negation", words + " -" + zzNowhere[0], ""},
			{"one word and 240 negations", zzHeld[300] + " -" + strings.Join(zzHeld[:240], " -"), ""},
			{"166 words with or between", strings.Join(zzHeld[:166], " or "), ""},
			{"keywords only", words, "&keywords_only=true"},
			{"kind comment", words, "&kind=comment"},
			{"kind issue", words, "&kind=issue"},
			{"author", words, "&author=alice"},
			{"at a past time", words, past},
			{"150 held and 150 that stand nowhere", strings.Join(zzHeld[:150], " ") + " " + strings.Join(zzNowhere[:150], " "), ""},
			{"198 held and 100 that stand nowhere", strings.Join(zzHeld[:198], " ") + " " + strings.Join(zzNowhere[:100], " "), ""},
			{"198 held after 100 that stand nowhere", strings.Join(zzNowhere[:100], " ") + " " + strings.Join(zzHeld[:198], " "), ""},
		} {
			cell, _ := w.ask(settingFullReader, form.q, form.rest+rest)
			w.say("FORM %s one=%t %s (%d units): %s", path, one, form.name, len(form.q), cell)
		}
		for _, hedge := range []time.Duration{0, time.Millisecond} {
			w.served.Deps.SearchHedgeAfter = hedge
			cell, _ := w.ask(settingFullReader, words, rest)
			w.say("FORM %s one=%t with a second keyword read after %s: %s", path, one, hedge, cell)
		}
		w.served.Deps.SearchHedgeAfter = 0
		low, high := 1, 333
		for low < high {
			middle := (low + high) / 2
			if _, refused := w.ask(settingFullReader, strings.Join(zzHeld[:middle], " "), rest); refused {
				high = middle
			} else {
				low = middle + 1
			}
		}
		_, refused := w.ask(settingFullReader, strings.Join(zzHeld[:low], " "), rest)
		w.say("EDGE %s one=%t: the fewest words refused: %d (%t)", path, one, low, refused)
	}
}
