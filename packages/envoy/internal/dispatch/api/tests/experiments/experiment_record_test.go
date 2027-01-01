//go:build testhooks

package experiments_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/roundtrip"
)

const (
	recordAccount     = "dispatch-mlflow@example-project.iam.gserviceaccount.com"
	recordAudience    = "123456789012-example.apps.googleusercontent.com"
	recordMLflowName  = "Fixture Larkspur + Counters"
	recordMLflowID    = "42"
	recordAccessToken = "metadata-access-token"
	recordIDToken     = "minted-id-token"
	recordRun         = `{"info":{"run_id":"fixture-record-mockingbird","run_name":"larkspur-sweep"},"data":{"tags":[{"key":"experiment.id","value":"larkspur-sweep"},{"key":"experiment.repo","value":"https://github.com/example/larkspur-sweep"}]}}`
	recordOtherRun    = `{"info":{"run_id":"fixture-record-turnstone","run_name":"larkspur-sweep"},"data":{"tags":[{"key":"experiment.id","value":"larkspur-sweep"}]}}`
)

var (
	recordFrom       = time.Date(2032, 4, 17, 8, 12, 19, 47000000, time.UTC)
	recordTo         = time.Date(2032, 4, 17, 9, 53, 41, 634000000, time.UTC)
	recordObservedAt = time.Date(2032, 4, 18, 11, 19, 35, 208000000, time.UTC)
)

type recordCases struct {
	Experiment string       `json:"experiment"`
	From       time.Time    `json:"from"`
	To         time.Time    `json:"to"`
	Cases      []recordCase `json:"cases"`
}

type recordCase struct {
	Name   string `json:"name"`
	Search struct {
		Answer json.RawMessage `json:"answer"`
		Status int             `json:"status"`
	} `json:"search"`
	History       map[string][]json.RawMessage `json:"history"`
	Record        json.RawMessage              `json:"record"`
	Version       *time.Time                   `json:"version"`
	historyStatus int
}

type recordCaseRecord struct {
	Metrics    []string `json:"metrics"`
	RunID      *string  `json:"run_id"`
	RunName    *string  `json:"run_name"`
	Repository *string  `json:"repository"`
	Readings   []struct {
		At     time.Time          `json:"at"`
		Step   int64              `json:"step"`
		Values map[string]float64 `json:"values"`
	} `json:"readings"`
	Reason *string `json:"reason"`
}

type recordIAMCall struct {
	method, path, authorization string
	body                        map[string]any
}

type recordRig struct {
	settings api.ExperimentSettings
	mu       sync.Mutex
	idToken  string
	metadata []string
	iam      []recordIAMCall
	mlflow   []string
}

type recordAnswer struct {
	record     *api.ExperimentRecordReadForTest
	observedAt *time.Time
	version    *time.Time
	reason     *string
}

func newRecordRig(t *testing.T, standIn http.Handler) *recordRig {
	t.Helper()
	rig := &recordRig{idToken: recordIDToken}
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.mu.Lock()
		rig.metadata = append(rig.metadata, r.Header.Get("Metadata-Flavor")+" "+r.URL.Path)
		rig.mu.Unlock()
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/token" || r.Header.Get("Metadata-Flavor") != "Google" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"`+recordAccessToken+`","expires_in":3600,"token_type":"Bearer"}`)
	}))
	t.Cleanup(metadata.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(metadata.URL, "http://"))
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rig.mu.Lock()
		rig.iam = append(rig.iam, recordIAMCall{method: r.Method, path: r.URL.Path, authorization: r.Header.Get("Authorization"), body: body})
		token := rig.idToken
		rig.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
	}))
	t.Cleanup(iam.Close)
	mlflow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.mu.Lock()
		rig.mlflow = append(rig.mlflow, r.Header.Get("Authorization"))
		rig.mu.Unlock()
		standIn.ServeHTTP(w, r)
	}))
	t.Cleanup(mlflow.Close)
	rig.settings = api.ExperimentSettings{
		MLflowURL:            mlflow.URL,
		MLflowAudience:       recordAudience,
		MLflowAccount:        recordAccount,
		MLflowExperimentName: recordMLflowName,
		IAMCredentialsURL:    iam.URL,
	}
	return rig
}

func (rig *recordRig) read(settings api.ExperimentSettings, id string, from, to time.Time) recordAnswer {
	served := ExperimentTestServer.Direct(core.Deps{Experiments: settings, Clock: clocktest.WithNow(clock.Real(), func() time.Time { return recordObservedAt })})
	record, observedAt, version, reason := api.ServerExperimentRecordForTest(served, context.Background(), id, from, to)
	return recordAnswer{record: record, observedAt: observedAt, version: version, reason: reason}
}

func (rig *recordRig) calls() (metadata, iam, mlflow int) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return len(rig.metadata), len(rig.iam), len(rig.mlflow)
}

func recordStandIn(t *testing.T, standIn recordCase) http.Handler {
	t.Helper()
	runs := map[string]bool{}
	var searched struct {
		Runs []struct {
			Info struct {
				RunID string `json:"run_id"`
			} `json:"info"`
		} `json:"runs"`
	}
	if standIn.Search.Answer != nil {
		if err := json.Unmarshal(standIn.Search.Answer, &searched); err != nil {
			t.Fatalf("the stand-in's search answer: %v", err)
		}
	}
	if len(searched.Runs) == 1 {
		runs[searched.Runs[0].Info.RunID] = true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/2.0/mlflow/experiments/get-by-name", func(w http.ResponseWriter, r *http.Request) {
		if !slices.Equal(r.URL.Query()["experiment_name"], []string{recordMLflowName}) {
			http.Error(w, "no such experiment", http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprintf(w, `{"experiment":{"experiment_id":%q,"name":%q}}`, recordMLflowID, recordMLflowName)
	})
	mux.HandleFunc("POST /api/2.0/mlflow/runs/search", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ExperimentIDs []string `json:"experiment_ids"`
			Filter        string   `json:"filter"`
			RunViewType   string   `json:"run_view_type"`
			MaxResults    int      `json:"max_results"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("Content-Type") != "application/json" ||
			!slices.Equal(body.ExperimentIDs, []string{recordMLflowID}) || body.Filter != "tags.`experiment.id` = 'larkspur-sweep'" ||
			body.RunViewType != "ACTIVE_ONLY" || body.MaxResults != 2 {
			http.Error(w, fmt.Sprintf("not the search of the experiment's run: %+v", body), http.StatusBadRequest)
			return
		}
		if standIn.Search.Status != 0 {
			w.WriteHeader(standIn.Search.Status)
			return
		}
		_, _ = w.Write(standIn.Search.Answer)
	})
	mux.HandleFunc("GET /api/2.0/mlflow/metrics/get-history", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if !runs[query.Get("run_id")] || query.Get("max_results") != "25000" {
			http.Error(w, "not a history read of the one run", http.StatusBadRequest)
			return
		}
		if standIn.historyStatus != 0 {
			http.Error(w, "the stand-in fails history reads", standIn.historyStatus)
			return
		}
		pages := standIn.History[query.Get("metric_key")]
		if len(pages) == 0 {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		index := 0
		if token := query.Get("page_token"); token != "" {
			index = -1
			for at, page := range pages {
				var paged struct {
					Next string `json:"next_page_token"`
				}
				if json.Unmarshal(page, &paged) == nil && paged.Next == token && at+1 < len(pages) {
					index = at + 1
				}
			}
			if index < 0 {
				http.Error(w, "no page follows that token", http.StatusBadRequest)
				return
			}
		}
		_, _ = w.Write(pages[index])
	})
	return mux
}

func recordAnswers(search string, history map[string]string) recordCase {
	standIn := recordCase{History: map[string][]json.RawMessage{}}
	if search != "" {
		standIn.Search.Answer = json.RawMessage(search)
	}
	for key, page := range history {
		standIn.History[key] = []json.RawMessage{json.RawMessage(page)}
	}
	return standIn
}

func recordPoints(points ...string) string {
	return `{"metrics":[` + strings.Join(points, ",") + `]}`
}

func recordPoint(key, value string, ms int64) string {
	return fmt.Sprintf(`{"key":%q,"value":%s,"timestamp":%d,"step":%d}`, key, value, ms, ms)
}

func recordText(value *string) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprintf("%q", *value)
}

func recordJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func recordDifferences(t *testing.T, got *api.ExperimentRecordReadForTest, want recordCaseRecord) []string {
	t.Helper()
	if got == nil {
		return []string{"record is null, want the object"}
	}
	var read recordCaseRecord
	if err := json.Unmarshal([]byte(recordJSON(t, got)), &read); err != nil {
		t.Fatal(err)
	}
	var differences []string
	if !slices.Equal(read.Metrics, want.Metrics) {
		differences = append(differences, fmt.Sprintf("metrics %q, want %q", read.Metrics, want.Metrics))
	}
	for _, member := range []struct {
		name      string
		got, want *string
	}{{"run_id", read.RunID, want.RunID}, {"run_name", read.RunName, want.RunName}, {"repository", read.Repository, want.Repository}} {
		if recordText(member.got) != recordText(member.want) {
			differences = append(differences, fmt.Sprintf("%s %s, want %s", member.name, recordText(member.got), recordText(member.want)))
		}
	}
	if read.Readings == nil {
		differences = append(differences, "readings is null, want a list")
	}
	if len(read.Readings) != len(want.Readings) {
		differences = append(differences, fmt.Sprintf("%d readings, want %d", len(read.Readings), len(want.Readings)))
	} else {
		for index, reading := range read.Readings {
			wanted := want.Readings[index]
			if !reading.At.Equal(wanted.At) || reading.Step != wanted.Step || !maps.Equal(reading.Values, wanted.Values) {
				differences = append(differences, fmt.Sprintf("reading %d is %s step %d %v, want %s step %d %v", index,
					reading.At.Format(time.RFC3339Nano), reading.Step, reading.Values, wanted.At.Format(time.RFC3339Nano), wanted.Step, wanted.Values))
			}
		}
	}
	switch {
	case want.Reason == nil && read.Reason != nil:
		differences = append(differences, fmt.Sprintf("reason %s, want null", recordText(read.Reason)))
	case want.Reason != nil && (read.Reason == nil || *read.Reason == ""):
		differences = append(differences, fmt.Sprintf("reason %s, want a text", recordText(read.Reason)))
	case want.Reason != nil && *want.Reason != "*" && *read.Reason != *want.Reason:
		differences = append(differences, fmt.Sprintf("reason %s, want %s", recordText(read.Reason), recordText(want.Reason)))
	}
	return differences
}

func recordInstant(value *time.Time) string {
	if value == nil {
		return "null"
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// TestTheRecordOfEachSharedCase serves the synthetic answers in testdata/mlflow-record-cases.json
// and checks each resulting record and version. A reason of "*" accepts any nonempty reason.
// Numeric values compare by value and timestamps compare by instant. The stand-in requires an
// exact experiment name, an active-run search by label ID with a limit of two, and metric history
// requests for the selected run.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestTheRecordOfEachSharedCase(t *testing.T) {
	raw, err := os.ReadFile("testdata/mlflow-record-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases recordCases
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases.Cases) == 0 {
		t.Fatal("UNKNOWN: testdata/mlflow-record-cases.json holds no case, so no record was judged")
	}
	if cases.Experiment != "larkspur-sweep" || !cases.From.Equal(recordFrom) || !cases.To.Equal(recordTo) {
		t.Fatalf("UNKNOWN: the cases are of %q in [%s, %s), want larkspur-sweep in [%s, %s)", cases.Experiment, cases.From, cases.To, recordFrom, recordTo)
	}
	for _, sharedCase := range cases.Cases {
		t.Run(sharedCase.Name, func(t *testing.T) {
			var want recordCaseRecord
			if err := json.Unmarshal(sharedCase.Record, &want); err != nil {
				t.Fatal(err)
			}
			rig := newRecordRig(t, recordStandIn(t, sharedCase))
			got := rig.read(rig.settings, cases.Experiment, cases.From, cases.To)
			for _, difference := range recordDifferences(t, got.record, want) {
				t.Errorf("%s", difference)
			}
			if recordInstant(got.version) != recordInstant(sharedCase.Version) {
				t.Errorf("version %s, want %s", recordInstant(got.version), recordInstant(sharedCase.Version))
			}
			if got.record != nil && recordText(got.reason) != recordText(got.record.Reason) {
				t.Errorf("the source's reason %s, want the record's %s", recordText(got.reason), recordText(got.record.Reason))
			}
		})
	}
}

// A run whose histories hold readings in the window gives them, the run's names, no reason, the
// newest reading's at as the version and the read's own time as observedAt. The control is the
// same run with one history MLflow fails to give (HTTP 500): the record names the run and is
// unknown, with no reading and no version.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestARunWithReadingsGivesThem(t *testing.T) {
	standIn := recordAnswers(`{"runs":[`+recordRun+`]}`, map[string]string{
		"checked.points": recordPoints(recordPoint("checked.points", "29", 1965804417026)),
		"total.points":   recordPoints(recordPoint("total.points", "23", 1965804417026)),
	})
	rig := newRecordRig(t, recordStandIn(t, standIn))
	got := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo)
	if got.record == nil {
		t.Fatal("record is null, want the object")
	}
	if want := `{"metrics":["checked.points","total.points","checked.built.functions","checked.built.proofs","checked.built.links","total.functions"],` +
		`"run_id":"fixture-record-mockingbird","run_name":"larkspur-sweep","repository":"example/larkspur-sweep",` +
		`"readings":[{"at":"2032-04-17T08:46:57.026Z","step":1965804417026,"values":{"checked.points":29,"total.points":23}}],"reason":null}`; recordJSON(t, got.record) != want {
		t.Errorf("record %s, want %s", recordJSON(t, got.record), want)
	}
	if recordInstant(got.version) != "2032-04-17T08:46:57.026Z" || recordInstant(got.observedAt) != "2032-04-18T11:19:35.208Z" || got.reason != nil {
		t.Errorf("version %s, observedAt %s, reason %s; want 2032-04-17T08:46:57.026Z, 2032-04-18T11:19:35.208Z and null",
			recordInstant(got.version), recordInstant(got.observedAt), recordText(got.reason))
	}
	standIn.historyStatus = http.StatusInternalServerError
	failed := newRecordRig(t, recordStandIn(t, standIn))
	control := failed.read(failed.settings, "larkspur-sweep", recordFrom, recordTo)
	if control.record == nil || control.record.Reason == nil || !strings.Contains(*control.record.Reason, "HTTP 500") || len(control.record.Readings) != 0 ||
		recordText(control.record.RunID) != `"fixture-record-mockingbird"` || control.version != nil {
		t.Errorf("control: a history MLflow fails gives record %s and version %s, want the run named, no reading, a reason naming HTTP 500 and no version",
			recordJSON(t, control.record), recordInstant(control.version))
	}
}

type recordMLflowRequest struct {
	path, metric, token string
	deadline            time.Time
	hasDeadline         bool
}

type pagedRecordRead struct {
	recordAnswer
	requests        []recordMLflowRequest
	began           time.Time
	iamRequestBegan time.Time
}

func readPagedRecord(t *testing.T, nextTokens []string) pagedRecordRead {
	t.Helper()
	standIn := recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, map[string]string{
		"checked.points": recordPoints(recordPoint("checked.points", "29", 1965804417026)),
	}))
	rig := newRecordRig(t, standIn)
	settings := rig.settings
	var read pagedRecordRead
	var mu sync.Mutex
	var pages int
	settings.HTTP = &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		origin := r.URL.Scheme + "://" + r.URL.Host
		switch origin {
		case rig.settings.IAMCredentialsURL:
			read.iamRequestBegan = time.Now()
			return http.DefaultTransport.RoundTrip(r)
		case rig.settings.MLflowURL:
		default:
			return nil, fmt.Errorf("unexpected record request origin %s", origin)
		}
		if r.Body != nil {
			defer r.Body.Close()
		}
		query := r.URL.Query()
		deadline, hasDeadline := r.Context().Deadline()
		call := recordMLflowRequest{
			path: r.URL.Path, metric: query.Get("metric_key"), token: query.Get("page_token"),
			deadline: deadline, hasDeadline: hasDeadline,
		}
		paged := call.path == "/api/2.0/mlflow/metrics/get-history" && call.metric == "total.points"
		mu.Lock()
		read.requests = append(read.requests, call)
		requestCount := len(read.requests)
		page := pages
		if paged {
			pages++
		}
		mu.Unlock()

		reply := httptest.NewRecorder()
		switch {
		case requestCount > 16:
			http.Error(reply, "request script exhausted", http.StatusConflict)
		case r.Header.Get("Authorization") != "Bearer minted-id-token":
			http.Error(reply, "missing the minted identity token", http.StatusUnauthorized)
		case !paged:
			standIn.ServeHTTP(reply, r)
		case r.Method != http.MethodGet || query.Get("run_id") != "fixture-record-mockingbird" || query.Get("max_results") != "25000":
			http.Error(reply, "unexpected metric history query", http.StatusBadRequest)
		case page >= len(nextTokens):
			http.Error(reply, "history script exhausted", http.StatusConflict)
		default:
			var wantToken string
			if page > 0 {
				wantToken = nextTokens[page-1]
			}
			if call.token != wantToken {
				http.Error(reply, "unexpected page token", http.StatusBadRequest)
				break
			}
			var point string
			switch {
			case page == 0:
				point = recordPoint("total.points", "23", 1965804417026)
			case nextTokens[page] == "":
				point = recordPoint("total.points", "71", 1965807247871)
			}
			_, _ = fmt.Fprintf(reply, `{"metrics":[%s],"next_page_token":%q}`, point, nextTokens[page])
		}
		return reply.Result(), nil
	})}
	served := ExperimentTestServer.Direct(core.Deps{Experiments: settings, Clock: clocktest.WithNow(clock.Real(), func() time.Time { return recordObservedAt })})
	read.began = time.Now()
	record, observedAt, version, reason := api.ServerExperimentRecordForTest(served, context.Background(), "larkspur-sweep", recordFrom, recordTo)
	read.recordAnswer = recordAnswer{record: record, observedAt: observedAt, version: version, reason: reason}
	return read
}

func assertRecordHistoryRequests(t *testing.T, read pagedRecordRead, wantPages int, wantTokens []string) {
	t.Helper()
	if len(read.requests) < 2 || read.requests[0].path != "/api/2.0/mlflow/experiments/get-by-name" ||
		read.requests[1].path != "/api/2.0/mlflow/runs/search" {
		t.Fatalf("request trace %+v, want lookup followed by run search", read.requests)
	}
	var tokens []string
	for _, call := range read.requests[2:] {
		if call.path != "/api/2.0/mlflow/metrics/get-history" {
			t.Errorf("request after run search was %s, want metric history", call.path)
		}
		if call.metric == "total.points" {
			tokens = append(tokens, call.token)
		}
	}
	if len(tokens) != wantPages || !slices.Equal(tokens, wantTokens) {
		t.Errorf("total.points requested %d pages with tokens %q, want %d with %q", len(tokens), tokens, wantPages, wantTokens)
	}
}

func assertPagedRecordSuccess(t *testing.T, read pagedRecordRead, wantRequests int) {
	t.Helper()
	if len(read.requests) != wantRequests {
		t.Errorf("MLflow received %d requests, want %d", len(read.requests), wantRequests)
	}
	if read.record == nil {
		t.Fatal("record is null, want the run's record")
	}
	const readings = `[{"at":"2032-04-17T08:46:57.026Z","step":1965804417026,"values":{"checked.points":29,"total.points":23}},` +
		`{"at":"2032-04-17T09:34:07.871Z","step":1965807247871,"values":{"total.points":71}}]`
	if got := recordJSON(t, read.record.Readings); got != readings {
		t.Errorf("readings %s, want %s", got, readings)
	}
	if read.record.Reason != nil || read.reason != nil || recordInstant(read.version) != "2032-04-17T09:34:07.871Z" {
		t.Errorf("record reason %s, source reason %s, version %s, want null reasons and version 2032-04-17T09:34:07.871Z",
			recordText(read.record.Reason), recordText(read.reason), recordInstant(read.version))
	}
}

//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestMLflowRecordHistoryPagination(t *testing.T) {
	for _, test := range []struct {
		name         string
		nextTokens   []string
		wantTokens   []string
		wantPages    int
		wantRequests int
		reasonWords  []string
	}{
		{
			name:        "immediate repeat",
			nextTokens:  []string{"fixture-cursor-repeat", "fixture-cursor-repeat"},
			wantTokens:  []string{"", "fixture-cursor-repeat"},
			wantPages:   2,
			reasonWords: []string{"repeat"},
		},
		{
			name:        "two-token cycle",
			nextTokens:  []string{"fixture-cursor-amber", "fixture-cursor-blue", "fixture-cursor-amber"},
			wantTokens:  []string{"", "fixture-cursor-amber", "fixture-cursor-blue"},
			wantPages:   3,
			reasonWords: []string{"repeat"},
		},
		{
			name:        "eight continuation pages",
			nextTokens:  []string{"fixture-cursor-1", "fixture-cursor-2", "fixture-cursor-3", "fixture-cursor-4", "fixture-cursor-5", "fixture-cursor-6", "fixture-cursor-7", "fixture-cursor-8", ""},
			wantTokens:  []string{"", "fixture-cursor-1", "fixture-cursor-2", "fixture-cursor-3", "fixture-cursor-4", "fixture-cursor-5", "fixture-cursor-6", "fixture-cursor-7"},
			wantPages:   8,
			reasonWords: []string{"8", "page"},
		},
		{
			name:         "eighth page terminates",
			nextTokens:   []string{"fixture-cursor-1", "fixture-cursor-2", "fixture-cursor-3", "fixture-cursor-4", "fixture-cursor-5", "fixture-cursor-6", "fixture-cursor-7", ""},
			wantTokens:   []string{"", "fixture-cursor-1", "fixture-cursor-2", "fixture-cursor-3", "fixture-cursor-4", "fixture-cursor-5", "fixture-cursor-6", "fixture-cursor-7"},
			wantPages:    8,
			wantRequests: 15,
		},
		{
			name:         "finite history",
			nextTokens:   []string{"fixture-cursor-amber", "fixture-cursor-blue", ""},
			wantTokens:   []string{"", "fixture-cursor-amber", "fixture-cursor-blue"},
			wantPages:    3,
			wantRequests: 10,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			read := readPagedRecord(t, test.nextTokens)
			assertRecordHistoryRequests(t, read, test.wantPages, test.wantTokens)
			if read.record == nil || recordText(read.record.RunID) != `"fixture-record-mockingbird"` ||
				recordText(read.record.RunName) != `"larkspur-sweep"` || recordText(read.record.Repository) != `"example/larkspur-sweep"` {
				t.Fatalf("record %s, want the known run header", recordJSON(t, read.record))
			}
			if len(test.reasonWords) == 0 {
				assertPagedRecordSuccess(t, read, test.wantRequests)
				return
			}
			if got := recordJSON(t, read.record.Readings); got != "[]" || read.version != nil {
				t.Errorf("readings %s and version %s, want [] and null", got, recordInstant(read.version))
			}
			reason := recordText(read.record.Reason)
			if read.record.Reason == nil || read.reason == nil || *read.record.Reason != *read.reason {
				t.Errorf("record reason %s and source reason %s, want the same availability reason", reason, recordText(read.reason))
			}
			for _, word := range test.reasonWords {
				if !strings.Contains(strings.ToLower(reason), word) {
					t.Errorf("availability reason %s, want it to name %q", reason, word)
				}
			}
			record := recordJSON(t, read.record)
			sourceReason := recordText(read.reason)
			for _, token := range test.nextTokens {
				if token != "" && (strings.Contains(record, token) || strings.Contains(sourceReason, token)) {
					t.Errorf("record or source reason exposes page token %q", token)
				}
			}
		})
	}
}

//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestMLflowRecordSharesOneDeadline(t *testing.T) {
	t.Run("MLflow requests", func(t *testing.T) {
		read := readPagedRecord(t, []string{"fixture-cursor-amber", "fixture-cursor-blue", ""})
		assertRecordHistoryRequests(t, read, 3, []string{"", "fixture-cursor-amber", "fixture-cursor-blue"})
		assertPagedRecordSuccess(t, read, 10)

		lookup := read.requests[0]
		if !lookup.hasDeadline || lookup.deadline.IsZero() || !lookup.deadline.After(read.began) {
			t.Errorf("lookup request deadline = %v (present %t), want a deadline after the record began", lookup.deadline, lookup.hasDeadline)
		}
		if read.iamRequestBegan.IsZero() || lookup.deadline.After(read.iamRequestBegan.Add(time.Minute)) {
			t.Errorf("lookup deadline %v, want a ceiling within one minute of the record start, bracketed by %v and IAM request at %v",
				lookup.deadline, read.began, read.iamRequestBegan)
		}
		for _, request := range read.requests[1:] {
			if !request.hasDeadline || request.deadline.IsZero() || !request.deadline.Equal(lookup.deadline) {
				t.Errorf("%s %s token %q deadline = %v (present %t), want lookup's absolute deadline %v",
					request.path, request.metric, request.token, request.deadline, request.hasDeadline, lookup.deadline)
			}
		}
	})
	t.Run("metadata cancellation", testMLflowRecordMetadataCancellation)
}

func testMLflowRecordMetadataCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	arrived, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/token" ||
			r.Header.Get("Metadata-Flavor") != "Google" {
			http.NotFound(w, r)
			return
		}
		close(arrived)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-release:
			w.Header().Set("Metadata-Flavor", "Google")
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(metadata.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(metadata.URL, "http://"))
	settings := api.ExperimentSettings{
		MLflowURL:            "https://mlflow.invalid",
		MLflowAudience:       recordAudience,
		MLflowAccount:        recordAccount,
		MLflowExperimentName: recordMLflowName,
		IAMCredentialsURL:    "https://iam.invalid",
		HTTP: &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_ = r.Body.Close()
			}
			err := fmt.Errorf("unexpected IAM or MLflow request: %s %s", r.Method, r.URL)
			t.Error(err)
			return nil, err
		})},
	}
	served := ExperimentTestServer.Direct(core.Deps{Experiments: settings})
	go func() {
		defer close(release)
		select {
		case <-arrived:
			cancel()
		case <-ctx.Done():
			return
		}
		select {
		case <-canceled:
		case <-time.After(2 * time.Second):
		}
	}()
	record, observedAt, version, reason := api.ServerExperimentRecordForTest(served, ctx, "larkspur-sweep", recordFrom, recordTo)
	select {
	case <-arrived:
	default:
		t.Fatalf("metadata access-token request never reached the stand-in, source reason %s", recordText(reason))
	}
	<-release
	select {
	case <-canceled:
	default:
		t.Fatalf("metadata access-token request stayed open after caller cancellation, source reason %s", recordText(reason))
	}
	if record == nil {
		t.Fatal("record is null, want an unknown record")
	}
	if record.RunID != nil || record.RunName != nil || record.Repository != nil ||
		recordJSON(t, record.Readings) != "[]" || observedAt != nil || version != nil {
		t.Errorf("record %s, observed at %v, version %v, want no run, readings or timestamps",
			recordJSON(t, record), observedAt, version)
	}
	if reason == nil || !strings.Contains(*reason, "no identity token to read MLflow with") || recordText(record.Reason) != recordText(reason) {
		t.Errorf("record reason %s and source reason %s, want matching identity-token availability reasons",
			recordText(record.Reason), recordText(reason))
	}
}

// The window keeps a reading at its start and leaves out one at its end and one before its start.
// The control widens the window's end by a millisecond, which takes the reading at the old end. A
// bound inside a millisecond is exact too, as a reading at millisecond t is in the window when
// from <= t < to. Moving the bounds half a millisecond earlier still keeps the start and omits
// the end. Moving them half a millisecond later leaves out the start and keeps the old end.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestTheWindowKeepsItsStartAndLeavesOutItsEnd(t *testing.T) {
	rig := newRecordRig(t, recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, map[string]string{
		"total.points": recordPoints(
			recordPoint("total.points", "67", 1965802339046),
			recordPoint("total.points", "23", 1965802339047),
			recordPoint("total.points", "71", 1965807247871),
			recordPoint("total.points", "157", 1965808421634)),
	})))
	ats := func(answer recordAnswer) string {
		if answer.record == nil {
			return "no record"
		}
		var kept []string
		for _, reading := range answer.record.Readings {
			kept = append(kept, reading.At.Format(time.RFC3339Nano))
		}
		return strings.Join(kept, " ")
	}
	if got := ats(rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo)); got != "2032-04-17T08:12:19.047Z 2032-04-17T09:34:07.871Z" {
		t.Errorf("the exact window keeps %s, want 2032-04-17T08:12:19.047Z 2032-04-17T09:34:07.871Z", got)
	}
	if got := ats(rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo.Add(time.Millisecond))); got != "2032-04-17T08:12:19.047Z 2032-04-17T09:34:07.871Z 2032-04-17T09:53:41.634Z" {
		t.Errorf("control: the window extended by one millisecond keeps %s, want the reading at 01:00 too", got)
	}
	half := time.Millisecond / 2
	if got := ats(rig.read(rig.settings, "larkspur-sweep", recordFrom.Add(-half), recordTo.Add(-half))); got != "2032-04-17T08:12:19.047Z 2032-04-17T09:34:07.871Z" {
		t.Errorf("the window shifted earlier by half a millisecond keeps %s, want 2032-04-17T08:12:19.047Z 2032-04-17T09:34:07.871Z", got)
	}
	if got := ats(rig.read(rig.settings, "larkspur-sweep", recordFrom.Add(half), recordTo.Add(half))); got != "2032-04-17T09:34:07.871Z 2032-04-17T09:53:41.634Z" {
		t.Errorf("the window shifted later by half a millisecond keeps %s, want 2032-04-17T09:34:07.871Z 2032-04-17T09:53:41.634Z", got)
	}
}

// TestTheRecordIsNullWithoutMLflowAccess checks that an absent access setting or experiment name
// leaves the record null with a reason and sends no request to metadata, IAM Credentials or MLflow.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestTheRecordIsNullWithoutMLflowAccess(t *testing.T) {
	rig := newRecordRig(t, recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, map[string]string{
		"total.points": recordPoints(recordPoint("total.points", "23", 1965804417026)),
	})))
	for name, unset := range map[string]func(*api.ExperimentSettings){
		"DISPATCH_MLFLOW_URL":             func(s *api.ExperimentSettings) { s.MLflowURL = "" },
		"DISPATCH_MLFLOW_AUDIENCE":        func(s *api.ExperimentSettings) { s.MLflowAudience = "" },
		"DISPATCH_MLFLOW_ACCOUNT":         func(s *api.ExperimentSettings) { s.MLflowAccount = "" },
		"DISPATCH_MLFLOW_EXPERIMENT_NAME": func(s *api.ExperimentSettings) { s.MLflowExperimentName = "" },
	} {
		settings := rig.settings
		unset(&settings)
		got := rig.read(settings, "larkspur-sweep", recordFrom, recordTo)
		if got.record != nil || got.reason == nil || !strings.Contains(*got.reason, "MLflow access is not configured") || got.observedAt != nil || got.version != nil {
			t.Errorf("%s unset: record %s, reason %s, observedAt %s, version %s; want a null record beside a reason that the access is not configured, and no times",
				name, recordJSON(t, got.record), recordText(got.reason), recordInstant(got.observedAt), recordInstant(got.version))
		}
		if name == "DISPATCH_MLFLOW_EXPERIMENT_NAME" && !strings.Contains(core.Deref(got.reason), name) {
			t.Errorf("the unavailable reason %s does not name %s", recordText(got.reason), name)
		}
	}
	if metadata, iam, mlflow := rig.calls(); metadata+iam+mlflow != 0 {
		t.Errorf("without the access the reader asked the metadata server %d times, IAM Credentials %d and MLflow %d, want none", metadata, iam, mlflow)
	}
	control := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo)
	if control.record == nil || control.reason != nil || len(control.record.Readings) != 1 {
		t.Errorf("control: with the access, record %s and reason %s, want the run's one reading and no reason", recordJSON(t, control.record), recordText(control.reason))
	}
}

// MLflow's refusal of the read, HTTP 401 or 403 (as its proxy refuses a token of another audience
// or account), gives the record object with no run, readings [] and a reason naming the status,
// the read's time and no version. The control is MLflow's answer: the run's record.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestMLflowsRefusalIsAnUnknownRecord(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		standIn := recordAnswers("", nil)
		standIn.Search.Status = status
		rig := newRecordRig(t, recordStandIn(t, standIn))
		got := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo)
		want := `{"metrics":["checked.points","total.points","checked.built.functions","checked.built.proofs","checked.built.links","total.functions"],` +
			`"run_id":null,"run_name":null,"repository":null,"readings":[],"reason":"MLflow refused the read of runs/search: HTTP ` + fmt.Sprint(status) + `"}`
		if recordJSON(t, got.record) != want || recordText(got.reason) != fmt.Sprintf("%q", "MLflow refused the read of runs/search: HTTP "+fmt.Sprint(status)) ||
			recordInstant(got.observedAt) != "2032-04-18T11:19:35.208Z" || got.version != nil {
			t.Errorf("HTTP %d: record %s, reason %s, observedAt %s, version %s; want %s, its reason, the read's time and no version",
				status, recordJSON(t, got.record), recordText(got.reason), recordInstant(got.observedAt), recordInstant(got.version), want)
		}
	}
	rig := newRecordRig(t, recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, map[string]string{
		"total.points": recordPoints(recordPoint("total.points", "23", 1965804417026)),
	})))
	if control := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo); control.record == nil || control.reason != nil || len(control.record.Readings) != 1 {
		t.Errorf("control: MLflow's answer gives record %s and reason %s, want the run's one reading and no reason", recordJSON(t, control.record), recordText(control.reason))
	}
}

// A search that gives no run, or two runs, reads unknown with no run named and no reading. The
// control is a search that gives one run, which the record names.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestNoRunOrTwoRunsIsAnUnknownRecord(t *testing.T) {
	history := map[string]string{"total.points": recordPoints(recordPoint("total.points", "23", 1965804417026))}
	for name, search := range map[string]string{
		"no runs member": `{}`,
		"no run":         `{"runs":[]}`,
		"two runs":       `{"runs":[` + recordRun + `,` + recordOtherRun + `]}`,
	} {
		rig := newRecordRig(t, recordStandIn(t, recordAnswers(search, history)))
		got := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo)
		if got.record == nil || got.record.RunID != nil || got.record.RunName != nil || len(got.record.Readings) != 0 || got.record.Reason == nil || got.version != nil {
			t.Errorf("%s: record %s and version %s, want no run named, no reading, a reason and no version", name, recordJSON(t, got.record), recordInstant(got.version))
		}
		if got.reason == nil || !strings.Contains(*got.reason, "active run") || strings.Contains(*got.reason, recordMLflowName) {
			t.Errorf("%s: reason %s, want an active-run refusal with the experiment name omitted", name, recordText(got.reason))
		}
		if _, _, calls := rig.calls(); calls != 2 {
			t.Errorf("%s: MLflow received %d requests, want only the experiment lookup and run search", name, calls)
		}
	}
	rig := newRecordRig(t, recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, history)))
	if control := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo); control.record == nil || recordText(control.record.RunID) != `"fixture-record-mockingbird"` || control.reason != nil {
		t.Errorf("control: one run gives record %s, want run fixture-record-mockingbird and no reason", recordJSON(t, control.record))
	}
}

// A reading that has points of only some of the six keys holds those keys alone in values: a key
// with no point is absent, not null and not 0, and a recorded 0 is 0. The control is a reading
// with a point of each key, whose values hold all six.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestAReadingHoldsOnlyTheKeysItHasPointsOf(t *testing.T) {
	values := func(history map[string]string) string {
		rig := newRecordRig(t, recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, history)))
		got := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo)
		if got.record == nil || len(got.record.Readings) != 1 {
			return "no one reading: " + recordJSON(t, got.record)
		}
		return recordJSON(t, got.record.Readings[0].Values)
	}
	some := map[string]string{
		"checked.points": recordPoints(recordPoint("checked.points", "0", 1965804417026)),
		"total.points":   recordPoints(recordPoint("total.points", "23", 1965804417026)),
	}
	if got := values(some); got != `{"checked.points":0,"total.points":23}` {
		t.Errorf("a reading of two keys has values %s, want {\"checked.points\":0,\"total.points\":8}", got)
	}
	every := maps.Clone(some)
	for key, value := range map[string]string{"checked.built.functions": "181", "checked.built.proofs": "207", "checked.built.links": "211", "total.functions": "251"} {
		every[key] = recordPoints(recordPoint(key, value, 1965804417026))
	}
	if got := values(every); got != `{"checked.points":0,"total.points":23,"checked.built.functions":181,"checked.built.proofs":207,"checked.built.links":211,"total.functions":251}` {
		t.Errorf("control: a reading of the six keys has values %s, want all six", got)
	}
}

// The run's tag experiment.repo, https://github.com/<owner>/<name> with .git at its end, names
// the repository <owner>/<name>. The control is the same run with no such tag: the repository is
// null.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestTheRunsRepositoryTagNamesTheRepository(t *testing.T) {
	history := map[string]string{"total.points": recordPoints(recordPoint("total.points", "23", 1965804417026))}
	repository := func(run string) string {
		rig := newRecordRig(t, recordStandIn(t, recordAnswers(`{"runs":[`+run+`]}`, history)))
		got := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo)
		if got.record == nil {
			return "no record"
		}
		return recordText(got.record.Repository)
	}
	if got := repository(`{"info":{"run_id":"fixture-record-mockingbird","run_name":"larkspur-sweep"},"data":{"tags":[{"key":"experiment.repo","value":"https://github.com/acme-labs/larkspur-sweep.git"}]}}`); got != `"acme-labs/larkspur-sweep"` {
		t.Errorf("the tag https://github.com/acme-labs/larkspur-sweep.git names repository %s, want acme-labs/larkspur-sweep", got)
	}
	if got := repository(`{"info":{"run_id":"fixture-record-mockingbird","run_name":"larkspur-sweep"},"data":{"tags":[{"key":"experiment.id","value":"larkspur-sweep"}]}}`); got != "null" {
		t.Errorf("control: a run with no experiment.repo tag names repository %s, want null", got)
	}
}

// A point of the six keys whose value is not a finite number, anywhere in the run's history and
// also before the window, reads unknown: MLflow writes NaN and the infinities as strings, and a
// number too large for a double is an infinity. The control is the same history with a finite
// value there.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestANonFiniteValueMakesTheRecordUnknown(t *testing.T) {
	read := func(value string) recordAnswer {
		rig := newRecordRig(t, recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, map[string]string{
			"checked.points": recordPoints(recordPoint("checked.points", value, 1965801088609)),
			"total.points":   recordPoints(recordPoint("total.points", "23", 1965804417026)),
		})))
		return rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo)
	}
	for _, value := range []string{`"NaN"`, `"Infinity"`, `"-Infinity"`, `1e999`} {
		if got := read(value); got.record == nil || got.record.Reason == nil || !strings.Contains(*got.record.Reason, "not a finite number") ||
			len(got.record.Readings) != 0 || got.version != nil {
			t.Errorf("a value %s before the window gives record %s and version %s, want unknown with a reason naming the value that is not a finite number",
				value, recordJSON(t, got.record), recordInstant(got.version))
		}
	}
	if control := read("0"); control.record == nil || control.reason != nil || len(control.record.Readings) != 1 {
		t.Errorf("control: a finite value before the window gives record %s, want the reading in the window and no reason", recordJSON(t, control.record))
	}
}

// A label that names no experiment ID reads unknown with no run and asks nothing of MLflow. The
// control is the label's ID, which MLflow is asked for.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestALabelWithNoExperimentIDIsAnUnknownRecord(t *testing.T) {
	rig := newRecordRig(t, recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, map[string]string{
		"total.points": recordPoints(recordPoint("total.points", "23", 1965804417026)),
	})))
	for _, id := range []string{"", "EXP-xb", "exp' OR '1'='1"} {
		got := rig.read(rig.settings, id, recordFrom, recordTo)
		if got.record == nil || got.record.RunID != nil || len(got.record.Readings) != 0 || recordText(got.reason) != fmt.Sprintf("%q", api.ExperimentNoIDForTest) || got.observedAt != nil {
			t.Errorf("id %q: record %s, reason %s, observedAt %s; want no run, no reading, the reason that the label names no experiment, and no read",
				id, recordJSON(t, got.record), recordText(got.reason), recordInstant(got.observedAt))
		}
	}
	if metadata, iam, mlflow := rig.calls(); metadata+iam+mlflow != 0 {
		t.Errorf("a label with no ID asked the metadata server %d times, IAM Credentials %d and MLflow %d, want none", metadata, iam, mlflow)
	}
	if control := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo); control.record == nil || control.reason != nil {
		t.Errorf("control: the ID larkspur-sweep gives record %s and reason %s, want the run's record", recordJSON(t, control.record), recordText(control.reason))
	}
}

// Dispatch reads MLflow with the identity token of DISPATCH_MLFLOW_ACCOUNT: it takes its own access
// token from the metadata server GCE_METADATA_HOST names, spends it as the bearer of IAM
// Credentials' generateIdToken for the account, with the audience and includeEmail true, and sends
// the token IAM gives as the bearer of every MLflow request. The control is an MLflow that admits
// only that token, while IAM gives another: MLflow refuses the read, and the record says so.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestMLflowIsReadWithTheAccountsMintedToken(t *testing.T) {
	standIn := recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, map[string]string{
		"total.points": recordPoints(recordPoint("total.points", "23", 1965804417026)),
	}))
	admitting := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer minted-id-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		standIn.ServeHTTP(w, r)
	})
	rig := newRecordRig(t, admitting)
	got := rig.read(rig.settings, "larkspur-sweep", recordFrom, recordTo)
	if got.record == nil || got.reason != nil || len(got.record.Readings) != 1 {
		t.Errorf("record %s, reason %s, want the run's one reading", recordJSON(t, got.record), recordText(got.reason))
	}
	rig.mu.Lock()
	metadata, iam, mlflow := slices.Clone(rig.metadata), slices.Clone(rig.iam), slices.Clone(rig.mlflow)
	rig.mu.Unlock()
	if !slices.Equal(metadata, []string{"Google /computeMetadata/v1/instance/service-accounts/default/token"}) {
		t.Errorf("the metadata server was asked %q, want one access token read with Metadata-Flavor: Google", metadata)
	}
	if len(iam) != 1 || iam[0].method != http.MethodPost ||
		iam[0].path != "/v1/projects/-/serviceAccounts/dispatch-mlflow@example-project.iam.gserviceaccount.com:generateIdToken" ||
		iam[0].authorization != "Bearer "+recordAccessToken ||
		!maps.Equal(iam[0].body, map[string]any{"audience": "123456789012-example.apps.googleusercontent.com", "includeEmail": true}) {
		t.Errorf("IAM Credentials was asked %+v, want one POST of generateIdToken for the account with the audience and includeEmail, bearing the metadata access token", iam)
	}
	if len(mlflow) != 8 || slices.ContainsFunc(mlflow, func(authorization string) bool { return authorization != "Bearer minted-id-token" }) {
		t.Errorf("MLflow was asked with %q, want 8 requests each bearing the minted token", mlflow)
	}
	other := newRecordRig(t, admitting)
	other.idToken = "another-id-token"
	if control := other.read(other.settings, "larkspur-sweep", recordFrom, recordTo); control.record == nil || control.reason == nil || !strings.Contains(*control.reason, "HTTP 401") {
		t.Errorf("control: IAM gives another token, and the record is %s with reason %s, want MLflow's refusal, HTTP 401", recordJSON(t, control.record), recordText(control.reason))
	}
}

// TestTheItemAnswerCarriesTheRecordAndItsSource holds the item route to send, as record, the
// record that the MLflow read gives, and as sources.record that read's time, the time of the
// window's newest reading as its version and as its published_at, and its reason; and to name no
// repository built from the experiment ID. Without an MLflow experiment name, the route sends a
// null record with a reason and no source timestamps.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST (t.Setenv) to the stand-in metadata server.
func TestTheItemAnswerCarriesTheRecordAndItsSource(t *testing.T) {
	rig := newRecordRig(t, recordStandIn(t, recordAnswers(`{"runs":[`+recordRun+`]}`, map[string]string{
		"total.points": recordPoints(recordPoint("total.points", "23", 1965804417026)),
	})))
	settings := rig.settings
	want := rig.read(settings, "larkspur-sweep", recordFrom, recordTo)
	if want.record == nil || len(want.record.Readings) != 1 || want.version == nil || want.reason != nil {
		t.Fatalf("UNKNOWN: the stand-in gives record %s, version %s and reason %s, want one reading and no reason",
			recordJSON(t, want.record), recordInstant(want.version), recordText(want.reason))
	}
	read := func(settings api.ExperimentSettings) api.ExperimentActivityReadForTest {
		handler, _, _ := ExperimentTestServer.Mount(t, ExperimentTestServerOptions{Experiments: settings})
		apitest.SeedLegionProjects(t, handler, "SBX")
		experimentIssue(t, handler, "SBX", "experiment:larkspur-sweep")
		answer, _ := experimentRead(t, handler, "alice", "SBX", "experiment:larkspur-sweep", experimentWindow(recordFrom, recordTo))
		return answer
	}

	answer := read(settings)
	source := answer.Sources.Record
	if recordJSON(t, answer.Record) != recordJSON(t, want.record) || source.ObservedAt == nil || source.Reason != nil ||
		recordText(source.Version) != fmt.Sprintf("%q", want.version.Format(time.RFC3339Nano)) ||
		source.PublishedAt == nil || !source.PublishedAt.Equal(*want.version) {
		t.Errorf("record %s beside source %s; want the read's record %s, its read time, version and published_at %s and no reason",
			recordJSON(t, answer.Record), recordJSON(t, source), recordJSON(t, want.record), want.version.Format(time.RFC3339Nano))
	}
	if got := answer.Delivered.Repositories; len(got) != 0 {
		t.Errorf("delivered.repositories = %q, want none: no repository is built from the experiment ID", got)
	}

	metadata, iam, mlflow := rig.calls()
	settings.MLflowExperimentName = ""
	control := read(settings)
	if source := control.Sources.Record; control.Record != nil ||
		!strings.Contains(core.Deref(source.Reason), "DISPATCH_MLFLOW_EXPERIMENT_NAME") ||
		source.ObservedAt != nil || source.Version != nil || source.PublishedAt != nil {
		t.Errorf("without an experiment name: record %s and source %s, want a null record, a reason naming the setting and no timestamps",
			recordJSON(t, control.Record), recordJSON(t, source))
	}
	if gotMetadata, gotIAM, gotMLflow := rig.calls(); gotMetadata != metadata || gotIAM != iam || gotMLflow != mlflow {
		t.Errorf("without an experiment name: additional requests to metadata (%d), IAM (%d), or MLflow (%d)",
			gotMetadata-metadata, gotIAM-iam, gotMLflow-mlflow)
	}
	if got := control.Delivered.Repositories; len(got) != 0 {
		t.Errorf("control: delivered.repositories = %q, want none: no repository is built from the experiment ID", got)
	}
}
