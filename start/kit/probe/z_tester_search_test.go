package api

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// zConcepts: the two words of a concept mean the same to the embedder and share no letters' stem for
// the keyword search.
var zConcepts = [][2]string{
	{"harbour", "marina"}, {"lantern", "beacon"}, {"ferry", "barge"}, {"anchor", "mooring"}, {"compass", "sextant"}, {"gale", "tempest"},
	{"cargo", "freight"}, {"captain", "skipper"}, {"reef", "shoal"}, {"rope", "hawser"}, {"timber", "plank"}, {"cannon", "howitzer"},
	{"garden", "orchard"}, {"kettle", "cauldron"}, {"violin", "fiddle"}, {"rabbit", "hare"}, {"mirror", "glass"}, {"ledger", "register"},
	{"tunnel", "culvert"}, {"falcon", "kestrel"}, {"meadow", "pasture"}, {"doctor", "physician"}, {"riddle", "puzzle"}, {"velvet", "satin"},
}

type zEmbedder struct{ concept map[string]int }

func newZEmbedder() *zEmbedder {
	e := &zEmbedder{concept: map[string]int{}}
	for index, words := range zConcepts {
		e.concept[words[0]], e.concept[words[1]] = index, index
	}
	return e
}

var zWord = regexp.MustCompile(`[a-z]+`)

func (e *zEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		vector := make([]float32, embed.Dimension)
		vector[0] = 0.4
		for _, word := range zWord.FindAllString(strings.ToLower(text), -1) {
			at, weight := 0, float32(0.15)
			if concept, held := e.concept[word]; held {
				at, weight = 1+concept, 1
			} else {
				hash := fnv.New32a()
				_, _ = hash.Write([]byte(word))
				at = 100 + int(hash.Sum32()%300)
			}
			vector[at] += weight
		}
		var sum float64
		for _, value := range vector {
			sum += float64(value) * float64(value)
		}
		for at := range vector {
			vector[at] /= float32(math.Sqrt(sum))
		}
		out[index] = vector
	}
	return out, nil
}
func (e *zEmbedder) Identity() string     { return embed.BedrockModel }
func (e *zEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

type zRead struct {
	Step         int       `json:"step"`
	What         string    `json:"what"`
	At           time.Time `json:"at"`
	As           string    `json:"as"`
	Target       string    `json:"target"`
	Kind         string    `json:"kind"`
	Then         string    `json:"then"`
	Answer       string    `json:"answer"`
	Absent       string    `json:"absent"`
	Status       int       `json:"status"`
	ServerMS     float64   `json:"ms"`
	Degraded     string    `json:"degraded"`
	Hits         []string  `json:"hits"`
	DeletedSince bool      `json:"-"`
}

func zWindowAll(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
		owed, err := refs.ItemsOwedWindows(ctx, database.Pool, kind, "", 500)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range owed {
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := refs.WriteItemWindows(ctx, tx, kind, id)
				return err
			}); err != nil {
				t.Fatalf("window %s %s: %v", kind, id, err)
			}
		}
	}
}

func zHits(t *testing.T, body []byte) ([]string, string) {
	t.Helper()
	var answer displaymodel.SearchResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode a search: %v: %.300s", err, body)
	}
	hits := []string{}
	for _, one := range answer.Results {
		hits = append(hits, one.Kind+" "+one.ID)
	}
	return hits, answer.Degraded
}

// TestTesterSearchHistory writes a random history of posts, documents, asks in documents, copies,
// deletes, restores, statuses and privacy, and keeps the database with the reads to send to it.
func TestTesterSearchHistory(t *testing.T) {
	seed, _ := strconv.ParseUint(os.Getenv("Z_SEED"), 10, 64)
	steps, _ := strconv.Atoi(os.Getenv("Z_STEPS"))
	perMoment, _ := strconv.Atoi(os.Getenv("Z_SEARCHES"))
	random := rand.New(rand.NewPCG(seed, 15601))
	embedder := newZEmbedder()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{clock: clock.Real(), embedder: embedder, settle: 5 * time.Millisecond, documentSocket: true})
	database.TextVersionsReachMargin = asOfReachMargin
	tally := map[string]int{}
	try := func(what string, response *httptest.ResponseRecorder) (*httptest.ResponseRecorder, bool) {
		t.Helper()
		if response.Code >= 500 {
			t.Fatalf("%s: %d %s", what, response.Code, response.Body.String())
		}
		if response.Code >= 300 {
			tally[what+" refused"]++
			if tally[what+" refused"] <= 2 {
				t.Logf("REFUSED %s: %d %.260s", what, response.Code, response.Body.String())
			}
			return response, false
		}
		tally[what]++
		return response, true
	}
	person := func(what, login, method, target string, body any) (*httptest.ResponseRecorder, bool) {
		return try(what, dispatchRequest(t, handler, method, target, body, login))
	}
	agent := func(what, session, method, target string, body map[string]any) (*httptest.ResponseRecorder, bool) {
		body["actor"] = map[string]any{"kind": "session", "id": session}
		return try(what, bearerRequest(t, handler, method, target, body))
	}
	pick := func(items []string) string { return items[random.IntN(len(items))] }
	word := func() string { return zConcepts[random.IntN(len(zConcepts))][random.IntN(2)] }
	prose := func(most int) string {
		words := []string{"The"}
		for range 1 + random.IntN(most) {
			words = append(words, word())
			if random.IntN(3) == 0 {
				words = append(words, pick([]string{"near", "under", "beside", "without"}))
			}
		}
		return strings.Join(words, " ") + "."
	}
	people, sessions := []string{"alice", "bob"}, []string{"asker-one", "asker-two"}
	projects := []string{"SEAA", "SEAB", "SEAC"}
	for _, project := range projects {
		person("create a project", "alice", http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Search"})
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'alice'`); err != nil {
		t.Fatal(err)
	}
	type zDoc struct {
		id, owner, name string
		blocks          []string
		deleted         bool
	}
	var issues []string
	var documents []*zDoc
	var comments, messages, asks []string
	askAuthor, writer := map[string]string{}, map[string]string{}
	issue := func() {
		response, ok := person("create an issue", pick(people), http.MethodPost, "/api/v1/issues", map[string]any{"project": pick(projects), "title": prose(3), "spec": "# Spec\n\n" + prose(6) + "\n", "force": true})
		if !ok {
			return
		}
		made := decodeBody[model.Issue](t, response)
		issues = append(issues, made.Key)
		documents = append(documents, &zDoc{id: made.PrimaryArtifactID, owner: "/api/v1/issues/" + made.Key, name: "spec.md"})
	}
	for range 7 {
		issue()
	}
	blockNumber := 0
	block := func() (string, string) {
		blockNumber++
		id := fmt.Sprintf("decide-%d", blockNumber)
		return id, fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s?\n\n- Left: %s\n- Right: %s\n:::\n", id, strings.TrimSuffix(prose(3), "."), word(), word())
	}
	upload := func(what, owner, name, content string) *model.Artifact {
		body := map[string]any{"name": name, "content": content}
		if base := uploadBaseNamed(t, handler, owner+"/artifacts", name); base != nil {
			body["precondition"] = base
		}
		response, ok := person(what, "alice", http.MethodPost, owner+"/artifacts", body)
		if !ok {
			return nil
		}
		return new(decodeBody[uploadedArtifact](t, response).Artifact)
	}
	owner := func() string {
		if random.IntN(3) == 0 {
			return "/api/v1/projects/" + pick(projects)
		}
		return "/api/v1/issues/" + pick(issues)
	}
	settle := func() {
		settlePendingDocuments(t, database, served)
		settleServed(t, served)
	}
	blockAsks := func() {
		rows, err := database.Pool.Query(t.Context(), `select id::text, coalesce(author->>'id', '') from asks`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, author string
			if err := rows.Scan(&id, &author); err != nil {
				t.Fatal(err)
			}
			if _, held := askAuthor[id]; !held {
				askAuthor[id], asks = author, append(asks, id)
			}
		}
	}
	live := func() []*zDoc {
		held := []*zDoc{}
		for _, one := range documents {
			if !one.deleted {
				held = append(held, one)
			}
		}
		return held
	}
	editable := func(one *zDoc) string { return documentMarkdown(t, handler, one.id) }
	operations := []struct {
		weight int
		name   string
		run    func()
	}{
		{10, "comment", func() {
			who := pick(people)
			if response, ok := person("comment", who, http.MethodPost, "/api/v1/issues/"+pick(issues)+"/comments", map[string]any{"body": prose(6)}); ok {
				comments = append(comments, decodeBody[model.Comment](t, response).ID)
				writer[comments[len(comments)-1]] = who
			}
		}},
		{5, "comment on a document", func() {
			one := live()[random.IntN(len(live()))]
			if strings.Contains(one.owner, "/issues/") {
				return
			}
			who := pick(people)
			if response, ok := person("comment on a document", who, http.MethodPost, "/api/v1/artifacts/"+one.id+"/comments", map[string]any{"body": prose(6)}); ok {
				comments = append(comments, decodeBody[model.Comment](t, response).ID)
				writer[comments[len(comments)-1]] = who
			}
		}},
		{6, "edit a comment", func() {
			if len(comments) > 0 {
				id := pick(comments)
				person("edit a comment", writer[id], http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": prose(6)})
			}
		}},
		{3, "delete a comment", func() {
			if len(comments) > 0 {
				id := pick(comments)
				person("delete a comment", writer[id], http.MethodDelete, "/api/v1/comments/"+id, nil)
			}
		}},
		{12, "message", func() {
			who := pick(people)
			if response, ok := person("message", who, http.MethodPost, "/api/v1/issues/"+pick(issues)+"/messages", map[string]any{"body": prose(6)}); ok {
				messages = append(messages, decodeBody[model.Message](t, response).ID)
				writer[messages[len(messages)-1]] = who
			}
		}},
		{10, "edit a message", func() {
			if len(messages) > 0 {
				id := pick(messages)
				person("edit a message", writer[id], http.MethodPatch, "/api/v1/messages/"+id, map[string]any{"body": prose(6)})
			}
		}},
		{5, "delete a message", func() {
			if len(messages) > 0 {
				id := pick(messages)
				person("delete a message", writer[id], http.MethodDelete, "/api/v1/messages/"+id, nil)
			}
		}},
		{12, "ask", func() {
			route, what := "/api/v1/issues/"+pick(issues)+"/asks", "ask"
			if random.IntN(3) == 0 {
				for _, one := range live() {
					if strings.Contains(one.owner, "/projects/") && random.IntN(3) == 0 {
						route, what = "/api/v1/artifacts/"+one.id+"/asks", "ask on a document"
					}
				}
			}
			body := map[string]any{"question": strings.TrimSuffix(prose(5), ".") + "?"}
			if random.IntN(2) == 0 {
				body["options"] = []map[string]string{{"label": word()}, {"label": word() + " two"}}
			}
			agent(what, pick(sessions), http.MethodPost, route, body)
		}},
		{9, "edit an ask", func() {
			if len(asks) > 0 {
				id := pick(asks)
				agent("edit an ask", askAuthor[id], http.MethodPatch, "/api/v1/asks/"+id, map[string]any{"question": strings.TrimSuffix(prose(5), ".") + "?"})
			}
		}},
		{9, "answer", func() {
			if len(asks) > 0 {
				person("answer", pick(people), http.MethodPost, "/api/v1/asks/"+pick(asks)+"/answer", map[string]any{"text": prose(4)})
			}
		}},
		{4, "resolve", func() {
			if len(asks) > 0 {
				id := pick(asks)
				agent("resolve", askAuthor[id], http.MethodPost, "/api/v1/asks/"+id+"/resolve", map[string]any{"kind": pick([]string{"resolved", "retracted"}), "reason": "Settled elsewhere."})
			}
		}},
		{2, "create an issue", issue},
		{6, "retitle", func() {
			person("retitle", "alice", http.MethodPatch, "/api/v1/issues/"+pick(issues), map[string]any{"title": prose(3)})
		}},
		{12, "status", func() {
			person("status", "alice", http.MethodPatch, "/api/v1/issues/"+pick(issues), map[string]any{"status": pick([]string{"triage", "backlog", "icebox", "todo", "done"})})
		}},
		{9, "new document", func() {
			at, name := owner(), fmt.Sprintf("paper-%d.md", len(documents))
			content, blocks := "# Paper\n\n"+prose(8)+"\n", []string{}
			if random.IntN(2) == 0 {
				id, text := block()
				content, blocks = content+"\n"+text, append(blocks, id)
			}
			if made := upload("new document", at, name, content); made != nil {
				documents = append(documents, &zDoc{id: made.ID, owner: at, name: name, blocks: blocks})
			}
		}},
		{16, "new version", func() {
			one := live()[random.IntN(len(live()))]
			text := editable(one)
			parts := strings.SplitN(text, ":::ask", 2)
			content := "# Paper\n\n" + prose(8) + "\n"
			if len(parts) == 2 {
				content += "\n:::ask" + parts[1]
			}
			what := "new version"
			switch random.IntN(5) {
			case 0:
				_, added := block()
				content, what = content+"\n"+added, "new version with an ask"
			case 1:
				content, what = "# Paper\n\n"+prose(8)+"\n", "new version without its asks"
			}
			if upload(what, one.owner, one.name, content) == nil && what != "new version" {
				tally[what+" kept out"]++
			}
		}},
		{9, "copy a document", func() {
			var sources []*zDoc
			for _, one := range live() {
				if strings.Contains(editable(one), ":::ask") {
					sources = append(sources, one)
				}
			}
			if len(sources) == 0 {
				return
			}
			source := sources[random.IntN(len(sources))]
			at, what := source.owner, "copy inside its owner"
			if random.IntN(5) == 0 {
				at, what = owner(), "copy to any owner"
			}
			name := fmt.Sprintf("copy-%d.md", len(documents))
			if made := upload(what, at, name, editable(source)); made != nil {
				documents = append(documents, &zDoc{id: made.ID, owner: at, name: name})
			}
		}},
		{3, "delete a document", func() {
			one := live()[random.IntN(len(live()))]
			if one.name == "spec.md" {
				return
			}
			if _, ok := person("delete a document", "alice", http.MethodDelete, "/api/v1/artifacts/"+one.id, nil); ok {
				one.deleted = true
			}
		}},
		{3, "restore a document", func() {
			for _, one := range documents {
				if one.deleted {
					if _, ok := person("restore a document", "alice", http.MethodPost, "/api/v1/artifacts/"+one.id+"/restores", nil); ok {
						one.deleted = false
					}
					return
				}
			}
		}},
		{4, "privacy", func() {
			visibility := pick([]string{"private", "public"})
			if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = $2 where key = $1`, pick(projects[1:]), visibility); err != nil {
				t.Fatal(err)
			}
			tally["make a project "+visibility]++
		}},
		{3, "reserve", func() {
			kind, items := "message", messages
			switch random.IntN(3) {
			case 0:
				kind, items = "ask", asks
			case 1:
				kind, items = "comment", comments
			}
			if len(items) > 0 {
				settle()
				id := pick(items)
				var known bool
				if err := database.Pool.QueryRow(t.Context(), `select exists (select from graph_nodes where kind = $1 and id = $2)`, kind, id).Scan(&known); err != nil {
					t.Fatal(err)
				}
				if known {
					reserveForItsAuthor(t, database, kind, id)
					tally["reserve a "+kind]++
				}
			}
		}},
	}
	total := 0
	for _, operation := range operations {
		total += operation.weight
	}
	step := func() string {
		at := random.IntN(total)
		for _, operation := range operations {
			if at -= operation.weight; at < 0 {
				operation.run()
				return operation.name
			}
		}
		return ""
	}
	embedNow := func() {
		zWindowAll(t, database)
		zWindowOwed(t, deps, database)
		processAllPending(t, database, embedder)
	}
	prefill, _ := strconv.Atoi(os.Getenv("Z_PREFILL"))
	for at := range max(prefill, steps) {
		if step(); at%20 == 0 {
			settle()
			blockAsks()
		}
	}
	settle()
	blockAsks()
	embedNow()

	began := databaseClock(t, database)
	statuses := []string{"triage", "backlog", "icebox", "todo", "done"}
	search := func(at time.Time) (string, string) {
		words := []string{word()}
		for range random.IntN(3) {
			words = append(words, word())
		}
		q := strings.Join(words, " ")
		switch random.IntN(9) {
		case 0:
			q = `"` + q + `"`
		case 1:
			q += " -" + word()
		case 2:
			q = strings.Join(words, " OR ")
		case 3:
			q = "the -" + word()
		case 4:
			if random.IntN(3) == 0 {
				q = pick(issues) + " " + q
			}
		}
		query := url.Values{"q": {q}}
		kind := "meaning"
		if random.IntN(3) == 0 {
			query.Set("keywords_only", "true")
			kind = "keywords"
		}
		for range random.IntN(4) {
			switch random.IntN(10) {
			case 0, 1:
				query.Set("project", pick(projects))
			case 2:
				query.Add("kind", pick([]string{"ask", "message", "comment", "document", "issue"}))
			case 3:
				query.Set("author", pick(append(slices.Clone(sessions), people...)))
			case 4, 5:
				query.Set("status", pick(statuses))
			default:
				window := at.Sub(began) + 2*time.Second
				query.Set("updated_since", began.Add(time.Duration(random.Int64N(int64(window)))-time.Second).UTC().Format(time.RFC3339Nano))
			}
		}
		switch random.IntN(6) {
		case 0:
			query.Set("limit", "3")
		case 1:
			query.Set("limit", "5")
			query.Set("offset", "5")
		default:
			query.Set("limit", "50")
		}
		return "/api/v1/search/results?" + query.Encode(), kind
	}
	read := func(target, as string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, target, nil, as)
	}
	var reads []zRead
	for at := range steps {
		what := step()
		for range random.IntN(4) {
			what += ", " + step()
		}
		settle()
		blockAsks()
		if random.IntN(4) > 0 && (os.Getenv("Z_STALE") == "" || at < steps/2) {
			embedNow()
		}
		cut := databaseCut(t, database)
		for range perMoment {
			target, kind := search(cut.Time())
			one := zRead{Step: at, What: what, At: cut.Time(), As: pick([]string{"alice", "alice", "bob"}), Target: target, Kind: kind}
			if kind == "keywords" {
				response := read(target, one.As)
				if response.Code != http.StatusOK {
					t.Fatalf("the present search %s: %d %s", target, response.Code, response.Body.String())
				}
				one.Hits, _ = zHits(t, response.Body.Bytes())
			}
			reads = append(reads, one)
		}
		held := live()
		random.Shuffle(len(held), func(i, j int) { held[i], held[j] = held[j], held[i] })
		for _, document := range held[:min(len(held), 8)] {
			for _, suffix := range []string{"/text?blocks=true", "/text"} {
				target := "/api/v1/artifacts/" + document.id + suffix
				response := read(target, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("the present text %s: %d %s", target, response.Code, response.Body.String())
				}
				reads = append(reads, zRead{Step: at, What: what, At: cut.Time(), As: "alice", Target: target, Kind: "text", Then: response.Body.String()})
			}
		}
		awaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	}
	settle()
	if os.Getenv("Z_STALE") == "" {
		embedNow()
	}
	var stale string
	if err := database.Pool.QueryRow(t.Context(), `select format('%s of %s vectors are older than the newest change of their post',
		count(*) filter (where exists (select from events v where v.created_at > e.embedded_at and v.payload->>'id' = split_part(split_part(e.id, '/', 2), '#', 1))), count(*))
		from embeddings e where e.embedding is not null and e.kind in ('ask_part', 'message_block')`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	t.Logf("STALE %s", stale)
	fillTextVersionsPast(t, database, asof.CutAt(databaseClock(t, database)))
	names := []string{}
	for name, times := range tally {
		names = append(names, fmt.Sprintf("%s %d", name, times))
	}
	sort.Strings(names)
	t.Logf("WROTE %s", strings.Join(names, ", "))
	var held string
	if err := database.Pool.QueryRow(t.Context(), `select format('%s events, %s asks (%s of a block, %s on no issue), %s messages (%s deleted), %s comments, %s documents of %s versions, %s windows',
		(select count(*) from events), (select count(*) from asks), (select count(*) from asks where block_id is not null), (select count(*) from asks where issue_key is null),
		(select count(*) from messages), (select count(*) from messages where deleted_at is not null), (select count(*) from comments),
		(select count(*) from artifacts where kind = 'doc'), (select count(*) from artifact_versions), (select count(*) from embeddings where embedding is not null))`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	t.Logf("HELD %s; %d reads at %d moments", held, len(reads), steps)
	if os.Getenv("Z_ANALYZE") != "" {
		if _, err := database.Pool.Exec(t.Context(), `analyze`); err != nil {
			t.Fatal(err)
		}
	}
	text, err := json.Marshal(reads)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("Z_READS"), text, 0o644); err != nil {
		t.Fatal(err)
	}
	zSaveAs(t, database, os.Getenv("Z_DB"))
}

func zSaveAs(t *testing.T, database *store.Store, name string) {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	built := config.Database
	config.Database = "postgres"
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for try := 0; ; try++ {
		_, _ = conn.Exec(context.Background(), "select pg_terminate_backend(pid) from pg_stat_activity where datname = $1 and pid <> pg_backend_pid()", built)
		if _, err = conn.Exec(context.Background(), "create database "+pgx.Identifier{name}.Sanitize()+" template "+pgx.Identifier{built}.Sanitize()); err == nil {
			break
		}
		if try == 100 {
			t.Fatalf("keep the database: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("KEPT %s", name)
}

func zOpen(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.ConnConfig.Database = os.Getenv("Z_DB") })
	database.TextVersionsReachMargin = asOfReachMargin
	return database
}

var zOwnMarks = regexp.MustCompile(`"took_ms":[0-9]+,?|"search_id":"[^"]*",?`)

// TestTesterSearchRead sends every read of a kept history to this build at its past time, and writes
// each answer.
var zSetWhole func(*server, int)

type zForms struct {
	mu   sync.Mutex
	seen map[string]int
}

func (z *zForms) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "as distance\n                from embeddings x") && strings.Contains(data.SQL, "x.project_key = $2") {
		z.mu.Lock()
		z.seen[fmt.Sprintf("%d of %d", strings.Count(data.SQL, "<=> $9::vector) + 0 as distance"), strings.Count(data.SQL, "as distance\n                from embeddings x"))]++
		z.mu.Unlock()
	}
	return ctx
}

func (z *zForms) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTesterSearchRead(t *testing.T) {
	database := zOpen(t)
	embedder := newZEmbedder()
	forms := &zForms{seen: map[string]int{}}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, embedder: embedder, cutStatementBound: pastTheRun, tracer: forms})
	if whole, _ := strconv.Atoi(os.Getenv("Z_WHOLE")); whole > 0 {
		if zSetWhole == nil {
			t.Fatal("this build has no limit to set")
		}
		zSetWhole(served, whole)
	}
	text, err := os.ReadFile(os.Getenv("Z_READS"))
	if err != nil {
		t.Fatal(err)
	}
	var reads []zRead
	if err := json.Unmarshal(text, &reads); err != nil {
		t.Fatal(err)
	}
	if statement := os.Getenv("Z_FIRST"); statement != "" {
		tag, err := database.Pool.Exec(t.Context(), statement)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("FIRST %s: %d rows", statement, tag.RowsAffected())
	}
	degraded := 0
	for index := range reads {
		one := &reads[index]
		for try := 0; ; try++ {
			began := time.Now()
			response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, one.Target, asof.CutAt(one.At)), nil, one.As)
			one.ServerMS, one.Status = float64(time.Since(began).Microseconds())/1000, response.Code
			one.Absent, one.Answer = response.Header().Get("Dispatch-As-Of-Absent"), zOwnMarks.ReplaceAllString(response.Body.String(), "")
			one.Then, one.Degraded = "", ""
			if response.Code == http.StatusOK && one.Kind != "text" {
				one.Hits, one.Degraded = zHits(t, response.Body.Bytes())
			} else {
				one.Hits = nil
			}
			if one.Degraded == "" || try == 3 {
				break
			}
			degraded++
		}
	}
	out, err := json.Marshal(reads)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("Z_OUT"), out, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("READ %d reads, %d sent again for a degraded answer", len(reads), degraded)
	t.Logf("FORMS of the searches by meaning in one project, kinds sorted of kinds read: %v", forms.seen)
}

func TestTesterVisibleNow(t *testing.T) {
	database := zOpen(t)
	var out string
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'deleted', (select coalesce(jsonb_agg(k), '[]') from (select 'comment ' || id as k from comments where deleted_at is not null union all select 'message ' || id from messages where deleted_at is not null
			union all select 'document ' || artifact_id from artifact_deletions where deleted_at is not null) x),
		'private', (select coalesce(jsonb_agg(key), '[]') from projects where visibility = 'private'),
		'project', (select jsonb_object_agg(k, p) from (select 'issue ' || key as k, project_key as p from issues
			union all select 'document ' || id, project_key from artifacts
			union all select 'comment ' || c.id, coalesce(i.project_key, a.project_key) from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
			union all select 'ask ' || c.id, coalesce(i.project_key, a.project_key) from asks c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
			union all select 'message ' || m.id, i.project_key from messages m join issues i on i.key = m.issue_key) x),
		'reserved', (select coalesce(jsonb_agg(jsonb_build_array(kind || ' ' || id, coalesce(made_by->>'id', ''))), '[]') from graph_nodes where kind in ('comment', 'ask', 'message') and visibility = 'author'))::text`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("Z_OUT"), []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}
