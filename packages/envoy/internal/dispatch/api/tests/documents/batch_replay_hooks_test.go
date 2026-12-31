//go:build !race && testhooks

package documents_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type replayInput struct {
	Issue  string           `json:"issue"`
	Before string           `json:"before"`
	After  string           `json:"after"`
	Ops    []map[string]any `json:"ops"`
	Row    struct {
		Text  string `json:"text"`
		Index int    `json:"index"`
		At    int    `json:"at"`
	} `json:"row"`
}

type replayCase struct {
	name                       string
	grown, warm, repeats, rows bool
	follows                    bool
	replaces                   int
}

var replayCases = []replayCase{
	{name: "cold", rows: true, replaces: -1},
	{name: "warm", warm: true, rows: true, replaces: -1},
	{name: "cold-repeats", repeats: true, rows: true, replaces: -1},
	{name: "warm-repeats", warm: true, repeats: true, rows: true, replaces: -1},
	{name: "history-cold", grown: true, rows: true, replaces: -1},
	{name: "history-warm", grown: true, warm: true, rows: true, replaces: -1},
	{name: "one-cold", replaces: 1},
	{name: "one-warm", warm: true, replaces: 1},
	{name: "one-next", warm: true, follows: true, replaces: 1},
	{name: "next", warm: true, follows: true, rows: true, replaces: -1},
	{name: "history-one-cold", grown: true, replaces: 1},
	{name: "fifty-cold", replaces: 50},
	{name: "norow-cold", replaces: -1},
	{name: "row-cold", rows: true},
}

func newReplayServer(t *testing.T, database *store.Store, tracer pgx.QueryTracer, logged *apitest.LogBuffer) *editServer {
	t.Helper()
	quiet := slog.New(slog.DiscardHandler)
	handler, deps, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{
		Store: database, Tracer: tracer, Settle: time.Hour, Logger: slog.New(logging.NewCloudHandler(logged)),
		DocsTestOptions: apitest.DocsTestOptions{
			DocumentSocket: true, LeavesOwedSettlements: true, DocumentLogger: quiet,
		},
		GraphTestOptions: testserver.GraphTestOptions{GraphExcerptLogs: quiet},
	})
	testcleanup.Add(t, stop)
	return &editServer{handler: handler, database: database, documents: deps.Docs.(*docs.Service), stop: stop}
}

func (s *editServer) createReplayed(t *testing.T, input replayInput) {
	t.Helper()
	project, number, _ := strings.Cut(input.Issue, "-")
	next, err := strconv.Atoi(number)
	if err != nil {
		t.Fatalf("read the issue's number: %v", err)
	}
	apitest.SeedExec(t, s.database, "the project of the replayed document",
		`insert into projects (key, name, default_assignee, next_number) values ($1, 'Edits', 'alice', $2)`, project, next)
	create := func(spec string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The issue of a replayed document", "spec": spec, "force": true,
		}, "alice")
	}
	response := create(input.Before)
	if response.Code == http.StatusCreated {
		return
	}
	fmt.Printf("REFUSED spec status=%d body=%.600s\n", response.Code, response.Body.String())
	if response = create("The issue of an edited document."); response.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%.600s", response.Code, response.Body.String())
	}
	testserver.UploadIssueDocument(t, s.handler, input.Issue, measuredDocument, input.Before)
}

func (s *editServer) replayed(t *testing.T, input replayInput) editedDocument {
	t.Helper()
	var document editedDocument
	if err := s.database.Pool.QueryRow(context.Background(), `
		select issue_key, id from artifacts where issue_key = $1
		order by (select coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = artifacts.id) desc limit 1
	`, input.Issue).Scan(&document.issue, &document.id); err != nil {
		t.Fatalf("find the replayed document: %v", err)
	}
	return document
}

// grownASCIIState is grownState over the texts of ASCII alone: grownState counts a text in bytes, so it can split a character of another text.
func grownASCIIState(t *testing.T, state []byte, size int) []byte {
	t.Helper()
	const wordsOfAClient = 3600
	const clientsBetweenSizes = 8
	const word = "a-word-that-does-not-stay "
	base, all := decodedState(t, state), decodedState(t, state)
	want := markdownOf(t, treeOf(t, base))
	var gaps []wordGap
	for number, text := range textsOf(base.GetXmlFragment("prosemirror")) {
		content := text.ToString()
		if strings.IndexFunc(content, func(char rune) bool { return char > 126 }) >= 0 {
			continue
		}
		for index := range len(content) {
			if content[index] == ' ' {
				gaps = append(gaps, wordGap{text: number, index: index + 1})
			}
		}
	}
	shuffle := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: the same history in each run, and no secret.
	shuffle.Shuffle(len(gaps), func(i, j int) { gaps[i], gaps[j] = gaps[j], gaps[i] })
	grown, held, next := state, len(state), 0
	for client := crdt.ClientID(1_000_001); held < size; client++ {
		writer := base.Clone(crdt.WithClientID(client), crdt.WithFormatCleanup(false))
		texts := textsOf(writer.GetXmlFragment("prosemirror"))
		words := min(wordsOfAClient, max(100, (size-held)/16))
		writer.Transact(func(transaction *crdt.Transaction) {
			for range words {
				gap := gaps[next%len(gaps)]
				next++
				texts[gap.text].Insert(transaction, gap.index, word, nil)
				texts[gap.text].Delete(transaction, gap.index, len(word))
			}
		})
		update := crdt.EncodeStateAsUpdateV1(writer, base.StateVector())
		applyState(t, all, update)
		if held += len(update); held >= size || client%clientsBetweenSizes == 0 {
			grown = crdt.EncodeStateAsUpdateV1(all, nil)
			held = len(grown)
		}
	}
	if got := markdownOf(t, treeOf(t, decodedState(t, grown))); got != want {
		t.Fatalf("the document reads otherwise after its history grew: %d bytes of Markdown, want the same %d", len(got), len(want))
	}
	return grown
}

func replayShape(t *testing.T, input replayInput, grown bool) storetest.Filled {
	t.Helper()
	name := "batch replay: short history"
	if grown {
		name = "batch replay: long history"
	}
	return storetest.Filled{Key: name, Fill: func(_ context.Context, database *store.Store) error {
		start := time.Now()
		server := newEditServer(t, database, nil)
		server.createReplayed(t, input)
		document := server.replayed(t, input)
		server.index(t)
		if grown {
			server.replaceStored(t, document, grownASCIIState(t, server.stored(t, document), grownStateBytes))
		}
		doc := decodedState(t, server.stored(t, document))
		kinds := map[string]int{}
		pmdoc.Walk(treeOf(t, doc), func(node *pmdoc.Node) bool { kinds[node.Type]++; return true })
		text, err := server.documents.Text(context.Background(), document.id)
		if err != nil {
			return err
		}
		fmt.Printf("FILLED %s stored=%d items=%d cap=%d uploaded_equal=%t took=%.1fs kinds=%v\n", name,
			server.storedBytes(t, document), doc.StructCount(), docs.MaxUpdateItems(), text == input.Before, time.Since(start).Seconds(), kinds)
		server.stop()
		return nil
	}}
}

func (s *editServer) replayOps(t *testing.T, input replayInput, document editedDocument, c replayCase) []map[string]any {
	t.Helper()
	ops := slices.Clone(input.Ops)
	if c.replaces >= 0 && c.replaces < len(ops) {
		from := len(ops)/2 - c.replaces/2
		ops = ops[from : from+c.replaces]
	}
	if !c.rows {
		return ops
	}
	table := ""
	pmdoc.Walk(treeOf(t, decodedState(t, s.stored(t, document))), func(node *pmdoc.Node) bool {
		if node.Type == "table" && len(node.Children) > input.Row.Index && strings.HasPrefix(pmdoc.TextContent(node.Children[input.Row.Index]), input.Row.Text) {
			table = node.ID()
		}
		return true
	})
	if table == "" {
		t.Fatal("no table holds the row that the batch deletes")
	}
	return slices.Insert(ops, min(input.Row.At, len(ops)), map[string]any{"op": "delete_row", "block": table, "index": input.Row.Index})
}

func replayRequest(t *testing.T, ctx context.Context, document editedDocument, body map[string]any, key string) *http.Request {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+document.id+"/edits", body, "").WithContext(ctx)
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return request
}

func answerCode(response *httptest.ResponseRecorder) string {
	var answer struct{ Code string }
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	return answer.Code
}

func requestLine(logged *apitest.LogBuffer, status string) string {
	found := ""
	for _, line := range accesslogtest.Lines(logged.String()) {
		if strings.HasSuffix(accesslogtest.Field(line, "route"), "/edits") && accesslogtest.Field(line, "status") == status {
			fields := ""
			for _, member := range accesslogtest.Members(line) {
				if strings.HasPrefix(member[0], "edit_") || slices.Contains([]string{"elapsed_ms", "db_ms", "db_calls", "db_wait_ms", "bytes"}, member[0]) {
					fields += " " + member[0] + "=" + member[1]
				}
			}
			found = fields
		}
	}
	return found
}

func replayOnce(t *testing.T, input replayInput, c replayCase, run int) time.Duration {
	t.Helper()
	database := storetest.OpenFilled(t, replayShape(t, input, c.grown))
	logged := &apitest.LogBuffer{}
	defer accesslog.SetOutput(logged)()
	reader := newReplayServer(t, database, nil, logged)
	document := reader.replayed(t, input)
	token := apitest.UploadBase(t, reader.handler, document.id)["document"]
	ops := reader.replayOps(t, input, document, c)
	stored := reader.storedBytes(t, document)
	reader.stop()

	tracer := &editTracer{}
	counts := func(kind string, bytes int) {
		if trace := tracer.current.Load(); trace != nil {
			trace.counts(kind, bytes)
		}
	}
	defer docs.CountStoredWorkForTest(func(work docs.StoredWork) { counts(string(work.Kind), work.Bytes) })()
	defer pmdoc.CountBlockWorkForTest(func(bytes int) { counts(workBlock, bytes) })()
	defer pmdoc.CountReadBacksForTest(func(bytes int) { counts(workReadBack, bytes) })()
	server := newReplayServer(t, database, tracer, logged)
	if c.warm {
		if _, err := server.documents.SuggestionKind(context.Background(), document.id, "absent"); !errors.Is(err, docs.ErrAnchorMissing) {
			t.Fatalf("open the document: %v", err)
		}
	}
	if c.follows {
		response := httptest.NewRecorder()
		server.handler.ServeHTTP(response, replayRequest(t, context.Background(), document, map[string]any{
			"actor": apitest.SessionActor(), "summary": "An edit before it",
			"ops": []map[string]any{{"op": "insert", "before": "start", "markdown": "A paragraph that an edit before this one wrote."}},
		}, uuid.NewString()))
		if response.Code != http.StatusOK {
			t.Fatalf("the edit before was answered %d: %.600s", response.Code, response.Body.String())
		}
		token = apitest.UploadBase(t, server.handler, document.id)["document"]
	}
	body := map[string]any{
		"actor": apitest.SessionActor(), "ops": ops, "precondition": map[string]any{"document": token}, "summary": "A batch of changes in one version",
	}
	key := uuid.NewString()
	trace := &editTrace{lockKey: store.IssueOwner(document.issue).LockKey(), phase: beforeTheLock}
	request := replayRequest(t, context.WithValue(context.Background(), editRequestKey{}, trace), document, body, key)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if directory := os.Getenv("REPLAY_OUT"); directory != "" {
		file, err := os.Create(filepath.Join(directory, fmt.Sprintf("cpu-%s-%s-%d.pb.gz", os.Getenv("REPLAY_COMMIT"), c.name, run)))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := pprof.StartCPUProfile(file); err != nil {
			t.Fatal(err)
		}
	}
	tracer.current.Store(trace)
	var again sync.WaitGroup
	var saidMu sync.Mutex
	var said []string
	ended := make(chan struct{})
	start := time.Now()
	if c.repeats {
		for number, wait := range []time.Duration{2 * time.Second, 5 * time.Second, 8 * time.Second} {
			repeat := replayRequest(t, context.Background(), document, body, key)
			again.Go(func() {
				time.Sleep(wait)
				state := "running"
				select {
				case <-ended:
					state = "ended"
				default:
				}
				began, response := time.Now(), httptest.NewRecorder()
				server.handler.ServeHTTP(response, repeat)
				saidMu.Lock()
				defer saidMu.Unlock()
				said = append(said, fmt.Sprintf("repeat%d(first %s)=%d%s/%.3fs", number+1, state, response.Code, answerCode(response), time.Since(began).Seconds()))
			})
		}
	}
	response := httptest.NewRecorder()
	pprof.Do(context.Background(), pprof.Labels("who", "request"), func(context.Context) { server.handler.ServeHTTP(response, request) })
	took := time.Since(start)
	close(ended)
	tracer.current.Store(nil)
	pprof.StopCPUProfile()
	runtime.ReadMemStats(&after)
	again.Wait()
	line := requestLine(logged, "200")
	if c.repeats {
		began, fourth := time.Now(), httptest.NewRecorder()
		server.handler.ServeHTTP(fourth, replayRequest(t, context.Background(), document, body, key))
		slices.Sort(said)
		said = append(said, fmt.Sprintf("repeat4(first ended)=%d%s/%.3fs same_answer=%t", fourth.Code, answerCode(fourth), time.Since(began).Seconds(), fourth.Body.String() == response.Body.String()))
	}
	if response.Code != http.StatusOK {
		t.Fatalf("the batch was answered %d: %.600s", response.Code, response.Body.String())
	}
	var answer struct {
		Applied int `json:"applied"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	text, err := server.documents.Text(context.Background(), document.id)
	if err != nil {
		t.Fatal(err)
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	edit := timedEdit{statements: trace.statements, work: trace.work}
	database_, calls := map[editPhase]time.Duration{}, 0
	for _, statement := range trace.statements {
		if statement.own {
			database_[statement.phase] += statement.took
			calls++
		}
	}
	split := "phases=unknown"
	if trace.phase == afterTheCommit {
		split = fmt.Sprintf("before_lock=%.3f under_lock=%.3f after_commit=%.3f", trace.granted.Sub(start).Seconds(),
			trace.committed.Sub(trace.granted).Seconds(), took.Seconds()-trace.committed.Sub(start).Seconds())
	}
	fmt.Printf("REPLAY commit=%s case=%s run=%d ops=%d request=%.3f %s db_before=%.3f db_under=%.3f db_after=%.3f statements=%d stored=%d decoded_before=%d decoded_under=%d rendered=%d blocks=%d read_back=%d alloc_mb=%d gcs=%d applied=%d version=%d as_production=%t text=%x line:%s %s\n",
		os.Getenv("REPLAY_COMMIT"), c.name, run, len(ops), took.Seconds(), split,
		database_[beforeTheLock].Seconds(), database_[underTheLock].Seconds(), database_[afterTheCommit].Seconds(), calls, stored,
		edit.bytes(workDecode, beforeTheLock), edit.bytes(workDecode, underTheLock, afterTheCommit), edit.allBytes(workRender), edit.allBytes(workBlock), edit.allBytes(workReadBack),
		(after.TotalAlloc-before.TotalAlloc)>>20, after.NumGC-before.NumGC, answer.Applied, answer.Version.Number, text == input.After, sha256.Sum256([]byte(text)), line, strings.Join(said, " "))
	return took
}

var refusedOperation = regexp.MustCompile(`operation (\d+)`)

func calibrateReplay(t *testing.T, input replayInput) {
	t.Helper()
	database := storetest.OpenFilled(t, replayShape(t, input, false))
	server := newReplayServer(t, database, nil, &apitest.LogBuffer{})
	document := server.replayed(t, input)
	token := apitest.UploadBase(t, server.handler, document.id)["document"]
	ops := server.replayOps(t, input, document, replayCase{rows: true, replaces: -1})
	at := make([]int, len(ops))
	for index := range at {
		at[index] = index
	}
	for range 60 {
		start, response := time.Now(), httptest.NewRecorder()
		server.handler.ServeHTTP(response, replayRequest(t, context.Background(), document, map[string]any{
			"actor": apitest.SessionActor(), "ops": ops, "precondition": map[string]any{"document": token}, "summary": "A batch of changes in one version",
		}, uuid.NewString()))
		if response.Code == http.StatusOK {
			text, err := server.documents.Text(context.Background(), document.id)
			fmt.Printf("CALIBRATED ops=%d took=%.3f as_production=%t err=%v\n", len(ops), time.Since(start).Seconds(), text == input.After, err)
			return
		}
		named := refusedOperation.FindStringSubmatch(response.Body.String())
		if named == nil {
			t.Fatalf("the batch was answered %d: %.900s", response.Code, response.Body.String())
		}
		index, _ := strconv.Atoi(named[1])
		fmt.Printf("REFUSED op=%d took=%.3f status=%d body=%.700s\n", at[index], time.Since(start).Seconds(), response.Code, response.Body.String())
		ops, at = slices.Delete(ops, index, index+1), slices.Delete(at, index, index+1)
	}
	t.Fatal("the batch is still refused")
}

//nolint:paralleltest // it times the whole process.
func TestReplayABatchOfEdits(t *testing.T) {
	path := os.Getenv("REPLAY_INPUT")
	if path == "" {
		t.Skip("REPLAY_INPUT names no batch")
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var input replayInput
	if err := json.Unmarshal(encoded, &input); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("REPLAY_CALIBRATE") != "" {
		calibrateReplay(t, input)
	}
	runs, _ := strconv.Atoi(os.Getenv("REPLAY_RUNS"))
	first, _ := strconv.Atoi(os.Getenv("REPLAY_FIRST"))
	wanted := strings.Split(os.Getenv("REPLAY_CASES"), ",")
	for _, c := range replayCases {
		if !slices.Contains(wanted, c.name) {
			continue
		}
		var times []time.Duration
		for run := first; run < first+runs; run++ {
			t.Run(fmt.Sprintf("%s/%d", c.name, run), func(t *testing.T) { times = append(times, replayOnce(t, input, c, run)) })
		}
		if len(times) > 0 {
			fmt.Printf("CASE commit=%s case=%s runs=%d median=%.3f longest=%.3f\n", os.Getenv("REPLAY_COMMIT"), c.name, len(times), medianSeconds(times), slices.Max(times).Seconds())
		}
	}
}
