package api

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTesterBuildShort builds one project with more than 32,000 texts of messages, each near enough to
// the queries to count, and gives 30 of the messages to an author of their own.
func TestTesterBuildShort(t *testing.T) {
	zzNow = true
	counts := zzCountsNow.scaled(0.02)
	counts.projects, counts.messages, counts.messageAnswers, counts.messageWindows = 1, 35_000, 100, 36_000
	database := storetest.Open(t)
	w := &zzWorld{t: t, database: database, started: time.Now(), timing: true}
	database.TextVersionsReachMargin = asOfReachMargin
	w.exec(`do $$ begin execute format($q$alter role current_user in database %I set statement_timeout = '20min'$q$, current_database()); end $$`)
	for _, conn := range database.Pool.AcquireAllIdle(t.Context()) {
		_ = conn.Conn().Close(t.Context())
		conn.Release()
	}
	for _, step := range zzBuildSearchCorpus(t, database, counts, "4GB", 0) {
		fmt.Println("ZZSTEP " + step)
	}
	seedPeople(t, database, "alice")
	var newest time.Time
	var project string
	if err := database.Pool.QueryRow(t.Context(), `select (select max(created_at) from public.events), (select project_key from public.issues group by 1 order by count(*) desc limit 1)`).Scan(&newest, &project); err != nil {
		t.Fatal(err)
	}
	cut := newest.Add(-time.Hour)
	w.exec(`update public.messages set author = '{"kind":"user","id":"rare@example.invalid"}' where id in (
		select m.id from public.messages m where m.deleted_at is null and m.created_at < $1::timestamptz - interval '1 day' order by md5(m.id::text) limit 30)`, cut)
	w.exec(`analyze public.messages`)
	fmt.Printf("ZZSHORT project %s, texts of messages before %s: %s; messages of the rare author %s\n", project, cut.UTC().Format(time.RFC3339),
		w.texts(`select count(*)::text from public.embeddings where kind = 'message_block' and project_key = $1 and embedded_at <= $2`, project, cut)[0],
		w.texts(`select count(*)::text from public.messages where author->>'id' = 'rare@example.invalid'`)[0])
	var rows []zReplayed
	random := rand.New(rand.NewPCG(7377, 9))
	for index := range 3 {
		side, vector := make([]float64, embed.Dimension), make([]float32, embed.Dimension)
		asOfSyntheticUnit(random, side)
		for component := range vector {
			vector[component] = float32(0.98*zCommon[component] + math.Sqrt(1-0.98*0.98)*side[component])
		}
		query := fmt.Sprintf("quillmotor%d gearbox%d", index, index)
		for _, filter := range []struct{ name, more string }{
			{"rare author", "&author=" + url.QueryEscape("rare@example.invalid") + "&project=" + project},
			{"rare author, messages alone", "&kind=message&author=" + url.QueryEscape("rare@example.invalid") + "&project=" + project},
			{"no filter", "&project=" + project},
			{"no filter, messages alone", "&kind=message&project=" + project},
			{"rare author, every project", "&author=" + url.QueryEscape("rare@example.invalid")},
			{"no filter, every project", ""},
			{"no filter, every project, messages alone", "&kind=message"},
			{"changed in the last hour", "&updated_since=" + url.QueryEscape(cut.Add(-time.Hour).UTC().Format(time.RFC3339)) + "&project=" + project},
			{"changed in the last hour, every project", "&updated_since=" + url.QueryEscape(cut.Add(-time.Hour).UTC().Format(time.RFC3339))},
			{"one status", "&status=in_progress&project=" + project},
		} {
			rows = append(rows, zReplayed{N: fmt.Sprintf("%s %d", filter.name, index+1), Mode: "meaning", Query: query, Vector: vector, AsOf: cut,
				Target: "/api/v1/search/results?limit=50&q=" + url.QueryEscape(query) + filter.more})
		}
	}
	text, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("Z_REPLAY"), text, 0o644); err != nil {
		t.Fatal(err)
	}
	zRenameTo(t, database, os.Getenv("Z_DB"))
}
