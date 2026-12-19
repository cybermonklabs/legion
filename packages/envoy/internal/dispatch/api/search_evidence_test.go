package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// searchEvidenceThreshold is the evidence threshold of the server store
// TestEachSearchTransactionsEvidenceNamesTheSearchThatOpenedIt opens
// (store.WithTransactionEvidenceAfter).
const searchEvidenceThreshold = 300 * time.Millisecond

// searchEvidenceFrame is method's frame as an evidence record's initiating_path names it: the
// runtime's name of it less the module's prefix, read from the method itself, so a rename breaks
// the build here rather than leaving a name that matches no frame.
func searchEvidenceFrame(method any) string {
	return strings.TrimPrefix(runtime.FuncForPC(reflect.ValueOf(method).Pointer()).Name(), "github.com/sjawhar/envoy/internal/")
}

// The frames that tell a search's transactions apart: beginMeaningRead, below runMeaningSearch,
// opens the transaction of a search by meaning, and beginMeaningScan a related-item check's;
// runKeywordSearch opens every keyword one, below runMeaningSearchWithFallback for the keyword
// fallback after a meaning statement its bound ended, and below runKeywordsOnly or
// runKeywordFallback for a search by keywords alone.
var (
	evidenceMeaningRead     = searchEvidenceFrame((*server).beginMeaningRead)
	evidenceMeaningSearch   = searchEvidenceFrame((*server).runMeaningSearch)
	evidenceWithFallback    = searchEvidenceFrame((*server).runMeaningSearchWithFallback)
	evidenceKeywordSearch   = searchEvidenceFrame((*server).runKeywordSearch)
	evidenceKeywordsOnly    = searchEvidenceFrame((*server).runKeywordsOnly)
	evidenceMeaningSearches = []string{
		evidenceMeaningRead, evidenceMeaningSearch, evidenceWithFallback,
		searchEvidenceFrame((*server).beginMeaningScan),
		searchEvidenceFrame((*server).runHedgedMeaningSearch),
		searchEvidenceFrame((*server).relatedMeaningSearch),
		searchEvidenceFrame((*server).relatedOtherProjects),
	}
)

// evidenceFrames is the frames of entry's initiating_path.
func evidenceFrames(entry longtx.Entry) []string {
	return strings.Split(entry.Attributes["initiating_path"], " < ")
}

// namesFrame is whether frames holds frame, or a closure of it (frame.funcN).
func namesFrame(frames []string, frame string) bool {
	return slices.ContainsFunc(frames, func(named string) bool { return named == frame || strings.HasPrefix(named, frame+".") })
}

// searchEvidence waits until logged, the default logger's lines, holds an evidence record
// (longtx.EvidenceMessage) whose initiating_path names every frame of named and none of unnamed,
// and answers it.
func searchEvidence(t *testing.T, logged *logBuffer, what string, named, unnamed []string) longtx.Entry {
	t.Helper()
	return testwait.Until(t, what, func() (longtx.Entry, bool) {
		var found longtx.Entry
		err := longtx.Each(strings.NewReader(logged.String()), "", func(entry longtx.Entry) {
			if entry.Message != longtx.EvidenceMessage || found.Message != "" {
				return
			}
			frames := evidenceFrames(entry)
			if !slices.ContainsFunc(named, func(frame string) bool { return !namesFrame(frames, frame) }) &&
				!slices.ContainsFunc(unnamed, func(frame string) bool { return namesFrame(frames, frame) }) {
				found = entry
			}
		})
		if err != nil {
			t.Fatalf("read the log: %v", err)
		}
		return found, found.Message != ""
	})
}

// requireEvidenceOfHeldTransaction fails the test unless entry, the evidence record of a
// transaction still open, names it as Postgres does now: its backend's pid and start and the
// virtual transaction id of its own lock, read on database's pool, and the identity those make
// (longtx.TxID); with an age of at least the threshold, and the threshold.
func requireEvidenceOfHeldTransaction(t *testing.T, database *store.Store, what string, entry longtx.Entry) {
	t.Helper()
	attributes := entry.Attributes
	pid, err := strconv.Atoi(attributes[longtx.PIDKey])
	if err != nil {
		t.Fatalf("%s: the evidence record's pid %q: %v", what, attributes[longtx.PIDKey], err)
	}
	var started int64
	var vxid string
	if err := database.Pool.QueryRow(context.Background(), `select (extract(epoch from a.backend_start) * 1000000)::bigint, l.virtualxid
		from pg_stat_activity a join pg_locks l
		  on l.pid = a.pid and l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted
		where a.pid = $1 and a.datname = current_database()`, int32(pid)).Scan(&started, &vxid); err != nil {
		t.Fatalf("%s: read backend %d's transaction: %v", what, pid, err)
	}
	backendStart := time.UnixMicro(started)
	if tx := longtx.TxID(pid, backendStart, vxid); attributes[longtx.TxKey] != tx || attributes[longtx.VXIDKey] != vxid ||
		attributes[longtx.BackendStartKey] != backendStart.UTC().Format(time.RFC3339Nano) {
		t.Errorf("%s: the evidence record names tx %s, backend_start %s and vxid %s; Postgres holds %s open on that backend: %+v",
			what, attributes[longtx.TxKey], attributes[longtx.BackendStartKey], attributes[longtx.VXIDKey], tx, attributes)
	}
	if age, err := strconv.ParseInt(attributes[longtx.AgeKey], 10, 64); err != nil || age < searchEvidenceThreshold.Milliseconds() ||
		attributes["threshold_ms"] != strconv.FormatInt(searchEvidenceThreshold.Milliseconds(), 10) {
		t.Errorf("%s: age_ms %q and threshold_ms %q, want at least %d and %d", what, attributes[longtx.AgeKey], attributes["threshold_ms"],
			searchEvidenceThreshold.Milliseconds(), searchEvidenceThreshold.Milliseconds())
	}
}

// TestEachSearchTransactionsEvidenceNamesTheSearchThatOpenedIt runs real searches through the
// server's handler on a server store whose evidence threshold is 300 ms, each transaction held
// open by a lock of the test's own past the threshold, and holds the evidence record of each to
// the search that opened it: its initiating_path, every frame the watch captured of the stack
// that opened the transaction, names that search, and its tx, pid, backend_start and vxid are the
// identity Postgres gives the transaction, read while it is still held.
//
//   - A search by meaning: its transaction, held on embeddings (holdMeaningStatements), names
//     beginMeaningRead and runMeaningSearch.
//   - A search by keywords alone (keywords_only), held on message_blocks
//     (holdKeywordStatements): its transaction names runKeywordSearch and runKeywordsOnly, and
//     no function of a search by meaning.
//   - The keyword fallback after a meaning statement its bound ended: with the bound at 2 s and
//     both tables held, the fallback's transaction names runKeywordSearch and
//     runMeaningSearchWithFallback, and neither beginMeaningRead nor runMeaningSearch. The
//     fallback's allowance is past the run, so the keyword half's own bound (searchKeywordBound)
//     holds it.
//
// Each search then answers once its hold is let go.
func TestEachSearchTransactionsEvidenceNamesTheSearchThatOpenedIt(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault), which the server
	// store's transaction watch writes its records to.
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		hedgeQuery:                      queryVector(),
	}}
	raw := storetest.Open(t)
	watched, err := store.OpenServer(context.Background(), raw.Pool.Config().ConnString(), store.WithTransactionEvidenceAfter(searchEvidenceThreshold))
	if err != nil {
		t.Fatalf("open the server store: %v", err)
	}
	testcleanup.Add(t, watched.Pool.Close)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{store: watched, embedder: embedder})
	issue := createInteractionIssue(t, handler, "EVIDENCE", title, spec)
	processAllPending(t, database, embedder)
	served.searchFallbackBudget = pastTheRun
	logged := captureLog(t)
	search := func(query string) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, aliceSearch(t.Context(), "/api/v1/search", query))
			answered <- recorder
		}()
		return answered
	}

	release := holdMeaningStatements(t, raw)
	answered := search("q=" + hedgeQuery)
	meaning := searchEvidence(t, logged, "the evidence record of the search by meaning's transaction",
		[]string{evidenceMeaningRead, evidenceMeaningSearch}, nil)
	requireEvidenceOfHeldTransaction(t, raw, "the search by meaning", meaning)
	release()
	requireSearchAnswered(t, testwait.Receive(t, "the search by meaning to answer", answered), "", issue.Key)

	release = holdKeywordStatements(t, raw)
	answered = search("q=" + hedgeQuery + "&keywords_only=true")
	keywords := searchEvidence(t, logged, "the evidence record of the search by keywords alone's transaction",
		[]string{evidenceKeywordSearch, evidenceKeywordsOnly}, evidenceMeaningSearches)
	requireEvidenceOfHeldTransaction(t, raw, "the search by keywords alone", keywords)
	release()
	if answer := testwait.Receive(t, "the search by keywords alone to answer", answered); answer.Code != http.StatusOK {
		t.Fatalf("the search by keywords alone answered %d %s, want 200", answer.Code, answer.Body.String())
	}

	endSearchStatementsAt(t, served, 2*time.Second)
	releaseMeaning, releaseKeyword := holdMeaningStatements(t, raw), holdKeywordStatements(t, raw)
	answered = search("q=" + hedgeQuery)
	fallback := searchEvidence(t, logged, "the evidence record of the keyword fallback's transaction",
		[]string{evidenceKeywordSearch, evidenceWithFallback}, []string{evidenceMeaningRead, evidenceMeaningSearch})
	requireEvidenceOfHeldTransaction(t, raw, "the keyword fallback", fallback)
	releaseMeaning()
	releaseKeyword()
	requireSearchAnswered(t, testwait.Receive(t, "the search that fell back to answer", answered), contracts.SearchDegradedMeaningTimeout, issue.Key)
	for what, entry := range map[string]longtx.Entry{"search by meaning": meaning, "keyword fallback": fallback, "search by keywords alone": keywords} {
		t.Logf("the %s's evidence record: %v", what, entry.Attributes)
	}
}
