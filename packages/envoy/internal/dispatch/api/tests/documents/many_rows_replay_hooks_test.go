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
	"syscall"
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

type rowsInput struct {
	Issue  string                      `json:"issue"`
	Before string                      `json:"before"`
	After  string                      `json:"after"`
	Forms  map[string][]map[string]any `json:"forms"`
}

// rowsCase is form-count-guard-state-history: short-40-none-cold-new.
type rowsCase struct {
	name, form  string
	replaces    int
	inserts     bool
	guard       string
	warm, grown bool
}

func rowsCaseOf(t *testing.T, name string) rowsCase {
	t.Helper()
	parts := strings.Split(name, "-")
	if len(parts) != 5 {
		t.Fatalf("the case %q has %d parts, want 5", name, len(parts))
	}
	c := rowsCase{name: name, form: parts[0], guard: parts[2], warm: parts[3] == "warm", grown: parts[4] == "grown"}
	switch parts[1] {
	case "all":
		c.replaces, c.inserts = -1, true
	case "replaces":
		c.replaces = -1
	case "inserts":
		c.inserts = true
	default:
		count, err := strconv.Atoi(parts[1])
		if err != nil {
			t.Fatal(err)
		}
		c.replaces = count
	}
	return c
}

func (c rowsCase) ops(input rowsInput) []map[string]any {
	var replaces, ops []map[string]any
	for _, op := range input.Forms[c.form] {
		if op["op"] == "replace" {
			replaces = append(replaces, op)
		}
	}
	wanted := map[string]bool{}
	count := c.replaces
	if count < 0 {
		count = len(replaces)
	}
	for number := range count {
		wanted[replaces[(2*number+1)*len(replaces)/(2*count)]["find"].(string)] = true
	}
	for _, op := range input.Forms[c.form] {
		if op["op"] == "replace" && wanted[op["find"].(string)] || op["op"] != "replace" && c.inserts {
			ops = append(ops, op)
		}
	}
	return ops
}

func newRowsServer(t *testing.T, database *store.Store, tracer pgx.QueryTracer, logged *apitest.LogBuffer) *editServer {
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

var rowsQuoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|“[^”]*”`)

// rowsRefusal is what an answer says without the text that it quotes.
func rowsRefusal(response *httptest.ResponseRecorder) string {
	var answer struct{ Code, Error, Field string }
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	said := rowsQuoted.ReplaceAllStringFunc(answer.Error, func(quoted string) string { return fmt.Sprintf("<%d characters>", len(quoted)) })
	return fmt.Sprintf("status=%d code=%s said=%.240s", response.Code, answer.Code, said)
}

func (s *editServer) rowsDocument(t *testing.T, input rowsInput) editedDocument {
	t.Helper()
	var document editedDocument
	if err := s.database.Pool.QueryRow(context.Background(), `
		select issue_key, id from artifacts where issue_key = $1 and name = $2
	`, input.Issue, measuredDocument).Scan(&document.issue, &document.id); err != nil {
		t.Fatalf("find the replayed document: %v", err)
	}
	return document
}

func rowsGrownState(t *testing.T, state []byte, size int) []byte {
	t.Helper()
	const wordsOfAClient = 3600
	const word = "a-word-that-does-not-stay "
	base, all := decodedState(t, state), decodedState(t, state)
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
		if held += len(update); held >= size || client%8 == 0 {
			grown = crdt.EncodeStateAsUpdateV1(all, nil)
			held = len(grown)
		}
	}
	return grown
}

func rowsShape(t *testing.T, input rowsInput, grown bool) storetest.Filled {
	t.Helper()
	name := "many rows: short history"
	if grown {
		name = "many rows: long history"
	}
	return storetest.Filled{Key: name, Fill: func(_ context.Context, database *store.Store) error {
		start := time.Now()
		server := newEditServer(t, database, nil)
		project, number, _ := strings.Cut(input.Issue, "-")
		next, err := strconv.Atoi(number)
		if err != nil {
			t.Fatalf("read the issue's number: %v", err)
		}
		apitest.SeedExec(t, database, "the project of the replayed document",
			`insert into projects (key, name, default_assignee, next_number) values ($1, 'Edits', 'alice', $2)`, project, next)
		response := apitest.DispatchRequest(t, server.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The issue of a replayed document", "spec": shortSpec, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create the issue: %s", rowsRefusal(response))
		}
		testserver.UploadIssueDocument(t, server.handler, input.Issue, measuredDocument, input.Before)
		document := server.rowsDocument(t, input)
		server.index(t)
		if grown {
			server.replaceStored(t, document, rowsGrownState(t, server.stored(t, document), grownStateBytes))
		}
		doc := decodedState(t, server.stored(t, document))
		tree := treeOf(t, doc)
		kinds, nodes, rows := map[string]int{}, 0, 0
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			kinds[node.Type]++
			nodes++
			if node.Type == "table" {
				rows = max(rows, len(node.Children))
			}
			return true
		})
		text, err := server.documents.Text(context.Background(), document.id)
		if err != nil {
			return err
		}
		fmt.Printf("FILLED %s stored=%d items=%d top_blocks=%d nodes=%d longest_table=%d uploaded_equal=%t text_bytes=%d took=%.1fs kinds=%v\n", name,
			server.storedBytes(t, document), doc.StructCount(), len(tree.Children), nodes, rows, text == input.Before, len(text), time.Since(start).Seconds(), kinds)
		server.stop()
		return nil
	}}
}

func rowsRequest(t *testing.T, ctx context.Context, document editedDocument, ops []map[string]any, guard map[string]any) *http.Request {
	t.Helper()
	body := map[string]any{"actor": apitest.SessionActor(), "ops": ops, "summary": "A batch of changes in one version"}
	if guard != nil {
		body["precondition"] = guard
	}
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+document.id+"/edits", body, "").WithContext(ctx)
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return request
}

var rowsMissing = regexp.MustCompile(`blocks must include tokens for resolved blocks: ([^"\\]+)`)

func (s *editServer) rowsGuard(t *testing.T, document editedDocument, ops []map[string]any, kind string) map[string]any {
	t.Helper()
	switch kind {
	case "none":
		return nil
	case "document":
		return map[string]any{"document": apitest.UploadBase(t, s.handler, document.id)["document"]}
	}
	type block struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	tokens := map[string]string{}
	var first block
	for _, listed := range apitest.ReadDocumentPreconditionBlocks(t, s.handler, document.id) {
		tokens[listed.ID] = listed.Token
		if first.ID == "" {
			first = block{ID: listed.ID, Token: listed.Token}
		}
	}
	guard := []block{first}
	response := httptest.NewRecorder()
	s.handler.ServeHTTP(response, rowsRequest(t, context.Background(), document, ops, map[string]any{"blocks": guard}))
	named := rowsMissing.FindStringSubmatch(response.Body.String())
	if named == nil {
		t.Fatalf("the edit without its guard names no block: %s", rowsRefusal(response))
	}
	unlisted := 0
	for id := range strings.SplitSeq(named[1], ", ") {
		if token := tokens[id]; token != "" {
			guard = append(guard, block{ID: id, Token: token})
		} else {
			unlisted++
		}
	}
	if unlisted > 0 {
		t.Fatalf("%d of the named blocks are not listed", unlisted)
	}
	return map[string]any{"blocks": guard}
}

func rowsLine(logged *apitest.LogBuffer) string {
	found := ""
	for _, line := range accesslogtest.Lines(logged.String()) {
		if strings.HasSuffix(accesslogtest.Field(line, "route"), "/edits") && accesslogtest.Field(line, "status") == "200" {
			fields := ""
			for _, member := range accesslogtest.Members(line) {
				if strings.HasPrefix(member[0], "edit_") || member[0] == "elapsed_ms" {
					fields += " " + member[0] + "=" + member[1]
				}
			}
			found = fields
		}
	}
	return found
}

func rowsProcessor(t *testing.T) time.Duration {
	t.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		t.Fatal(err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func rowsAllocations(t *testing.T, path string) {
	t.Helper()
	runtime.GC()
	runtime.GC()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := pprof.Lookup("allocs").WriteTo(file, 0); err != nil {
		t.Fatal(err)
	}
}

func rowsOnce(t *testing.T, input rowsInput, c rowsCase, run int) (took, held time.Duration) {
	t.Helper()
	database := storetest.OpenFilled(t, rowsShape(t, input, c.grown))
	logged := &apitest.LogBuffer{}
	defer accesslog.SetOutput(logged)()
	ops := c.ops(input)
	reader := newRowsServer(t, database, nil, logged)
	document := reader.rowsDocument(t, input)
	guard := reader.rowsGuard(t, document, ops, c.guard)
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
	server := newRowsServer(t, database, tracer, logged)
	if c.warm {
		if _, err := server.documents.SuggestionKind(context.Background(), document.id, "absent"); !errors.Is(err, docs.ErrAnchorMissing) {
			t.Fatalf("open the document: %v", err)
		}
	}
	trace := &editTrace{lockKey: store.IssueOwner(document.issue).LockKey(), phase: beforeTheLock}
	request := rowsRequest(t, context.WithValue(context.Background(), editRequestKey{}, trace), document, ops, guard)
	out, commit, kind := os.Getenv("REPLAY_OUT"), os.Getenv("REPLAY_COMMIT"), os.Getenv("REPLAY_PROFILE")
	path := func(what string) string {
		return filepath.Join(out, fmt.Sprintf("%s-%s-%s-%d.pb.gz", what, commit, c.name, run))
	}
	if kind == "alloc" {
		rowsAllocations(t, path("before"))
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if kind == "cpu" {
		file, err := os.Create(path("cpu"))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := pprof.StartCPUProfile(file); err != nil {
			t.Fatal(err)
		}
	}
	tracer.current.Store(trace)
	response := httptest.NewRecorder()
	processor, start := rowsProcessor(t), time.Now()
	pprof.Do(context.Background(), pprof.Labels("who", "request"), func(context.Context) { server.handler.ServeHTTP(response, request) })
	took = time.Since(start)
	processor = rowsProcessor(t) - processor
	tracer.current.Store(nil)
	pprof.StopCPUProfile()
	runtime.ReadMemStats(&after)
	if kind == "alloc" {
		rowsAllocations(t, path("after"))
	}
	if response.Code != http.StatusOK {
		t.Fatalf("the batch was answered %s", rowsRefusal(response))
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
	databaseTime, calls := map[editPhase]time.Duration{}, 0
	for _, statement := range trace.statements {
		if statement.own {
			databaseTime[statement.phase] += statement.took
			calls++
		}
	}
	if trace.phase != afterTheCommit {
		t.Fatalf("the edit ended %s", trace.phase)
	}
	held = trace.committed.Sub(trace.granted)
	own := held - databaseTime[underTheLock]
	readBacks := 0
	for _, work := range trace.work {
		if work.kind == workBlock {
			readBacks++
		}
	}
	fmt.Printf("REPLAY commit=%s case=%s profile=%s run=%d ops=%d request=%.3f before_lock=%.3f under_lock=%.3f after_commit=%.3f db_before=%.3f db_under=%.3f db_after=%.3f own_under_lock=%.3f processor=%.3f statements=%d stored=%d decoded_before=%d decoded_under=%d rendered=%d blocks=%d block_reads=%d read_back=%d alloc_mb=%d mallocs=%d gcs=%d applied=%d version=%d as_production=%t text_bytes=%d text=%.12x answer_bytes=%d line:%s\n",
		commit, c.name, kind, run, len(ops), took.Seconds(), trace.granted.Sub(start).Seconds(), held.Seconds(), took.Seconds()-trace.committed.Sub(start).Seconds(),
		databaseTime[beforeTheLock].Seconds(), databaseTime[underTheLock].Seconds(), databaseTime[afterTheCommit].Seconds(), own.Seconds(), processor.Seconds(), calls, stored,
		edit.bytes(workDecode, beforeTheLock), edit.bytes(workDecode, underTheLock, afterTheCommit), edit.allBytes(workRender), edit.allBytes(workBlock), readBacks, edit.allBytes(workReadBack),
		(after.TotalAlloc-before.TotalAlloc)>>20, after.Mallocs-before.Mallocs, after.NumGC-before.NumGC, answer.Applied, answer.Version.Number, text == input.After, len(text), sha256.Sum256([]byte(text)), response.Body.Len(), rowsLine(logged))
	return took, held
}

func rowsKept(form string) string {
	return filepath.Join(os.Getenv("REPLAY_OUT"), "kept-"+form+".json")
}

// keepAccepted leaves each form with the operations that the calibration saw accepted.
func (input rowsInput) keepAccepted(t *testing.T) {
	t.Helper()
	for form, ops := range input.Forms {
		encoded, err := os.ReadFile(rowsKept(form))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		var at []int
		if err == nil {
			err = json.Unmarshal(encoded, &at)
		}
		if err != nil {
			t.Fatal(err)
		}
		kept := make([]map[string]any, 0, len(at))
		for _, index := range at {
			kept = append(kept, ops[index])
		}
		input.Forms[form] = kept
	}
}

var rowsOperation = regexp.MustCompile(`operation (\d+)`)

func calibrateRows(t *testing.T, input rowsInput, form string) {
	t.Helper()
	database := storetest.OpenFilled(t, rowsShape(t, input, false))
	server := newRowsServer(t, database, nil, &apitest.LogBuffer{})
	document := server.rowsDocument(t, input)
	ops := slices.Clone(input.Forms[form])
	at := make([]int, len(ops))
	for index := range at {
		at[index] = index
	}
	for range 60 {
		start, response := time.Now(), httptest.NewRecorder()
		server.handler.ServeHTTP(response, rowsRequest(t, context.Background(), document, ops, nil))
		if response.Code == http.StatusOK {
			text, err := server.documents.Text(context.Background(), document.id)
			kept, err := json.Marshal(at)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(rowsKept(form), kept, 0o600); err != nil {
				t.Fatal(err)
			}
			fmt.Printf("CALIBRATED form=%s ops=%d took=%.3f as_production=%t text_bytes=%d err=%v\n", form, len(ops), time.Since(start).Seconds(), text == input.After, len(text), err)
			return
		}
		named := rowsOperation.FindStringSubmatch(response.Body.String())
		if named == nil {
			t.Fatalf("the batch was answered %s", rowsRefusal(response))
		}
		index, _ := strconv.Atoi(named[1])
		fmt.Printf("REFUSED form=%s op=%d kind=%v took=%.3f %s\n", form, at[index], ops[index]["op"], time.Since(start).Seconds(), rowsRefusal(response))
		ops, at = slices.Delete(ops, index, index+1), slices.Delete(at, index, index+1)
	}
	t.Fatal("the batch is still refused")
}

//nolint:paralleltest // it times the whole process.
func TestReplayManyRows(t *testing.T) {
	path := os.Getenv("REPLAY_INPUT")
	if path == "" {
		t.Skip("REPLAY_INPUT names no batch")
	}
	if os.Getenv("REPLAY_PROFILE") == "alloc" {
		runtime.MemProfileRate = 64 << 10
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var input rowsInput
	if err := json.Unmarshal(encoded, &input); err != nil {
		t.Fatal(err)
	}
	if forms := os.Getenv("REPLAY_CALIBRATE"); forms != "" {
		for form := range strings.SplitSeq(forms, ",") {
			t.Run("calibrate/"+form, func(t *testing.T) { calibrateRows(t, input, form) })
		}
	}
	if os.Getenv("REPLAY_CASES") == "" {
		return
	}
	input.keepAccepted(t)
	runs, _ := strconv.Atoi(os.Getenv("REPLAY_RUNS"))
	first, _ := strconv.Atoi(os.Getenv("REPLAY_FIRST"))
	for name := range strings.SplitSeq(os.Getenv("REPLAY_CASES"), ",") {
		c := rowsCaseOf(t, name)
		for run := first; run < first+runs; run++ {
			t.Run(fmt.Sprintf("%s/%d", c.name, run), func(t *testing.T) { rowsOnce(t, input, c, run) })
		}
	}
}
