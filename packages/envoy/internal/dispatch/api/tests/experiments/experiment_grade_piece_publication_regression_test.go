//go:build testhooks

package experiments_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

func TestGradeSourceKeepsCompletedPublicationWhenLaterPieceRefuses(t *testing.T) {
	t.Parallel()
	const (
		project      = "GRADE"
		experimentID = "off-hour-grade"
		runKey       = "saved-off-hour-attempt"
		measure      = "c-throughput"
		firstListed  = "2026-12-17T12:20:00Z"
		secondListed = "2026-12-17T14:25:00Z"
		refusal      = "the store refuses Dispatch's reader the scoped grade read events.experiment_grade_facts_scoped (ClickHouse code 497)"
		statementEnd = "\nFROM events.experiment_grade_facts_scoped" +
			"(project = {project:String}, experiment_id = {experiment_id:String}, since = {since:Int64}, until = {until:Int64})\nFORMAT JSONEachRow"
	)
	for _, tc := range []struct {
		name, listingProject, wantVersion string
		refused                           bool
	}{
		{name: "both window pieces complete", listingProject: project, wantVersion: secondListed},
		{name: "later window piece refuses", listingProject: project, wantVersion: firstListed, refused: true},
		{name: "first listing belongs to a different project", listingProject: "OTHER", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instant := func(text string) time.Time {
				t.Helper()
				at, err := time.Parse(time.RFC3339, text)
				if err != nil {
					t.Fatal(err)
				}
				return at
			}
			jsonText := func(value any) string {
				t.Helper()
				body, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				return string(body)
			}
			listing := func(rowProject, from, until, listed string) string {
				return jsonText(map[string]any{
					"kind": "coverage", "project": rowProject, "experiment_id": experimentID, "run_key": runKey,
					"measure": measure, "state": "complete", "reason": nil,
					"covered_from": instant(from).UnixMilli(), "covered_until": instant(until).UnixMilli(), "listed_at": instant(listed).UnixMilli(),
					"repository_id": nil, "repo": nil, "branch": nil, "commit": nil, "release_slug": nil, "release_commit": nil,
					"run_id": nil, "run_attempt": nil, "pushed_at": nil, "graded_at": nil, "loaded_at": nil, "decision_url": nil,
					"grade_failed": nil, "checked": map[string]float64{}, "totals": map[string]float64{}, "evidence": map[string]string{},
				})
			}
			grade := func(id, pushed string, functions float64) string {
				return jsonText(map[string]any{
					"kind": "grade", "project": project, "experiment_id": experimentID, "run_key": runKey,
					"measure": measure, "state": "graded", "reason": nil, "covered_from": nil, "covered_until": nil, "listed_at": nil,
					"repository_id": 4001, "repo": "example/proofs", "branch": "main", "commit": "commit-" + id,
					"release_slug": nil, "release_commit": nil, "run_id": id, "run_attempt": 1, "pushed_at": instant(pushed).UnixMilli(),
					"graded_at": nil, "loaded_at": nil, "decision_url": nil, "grade_failed": 0,
					"checked":  map[string]float64{"built.functions": functions, "built.proofs": 3, "built.links": 4, "points": 5},
					"totals":   map[string]float64{"functions": 20, "proofs": 10, "links": 11, "points": 12},
					"evidence": map[string]string{"build": "ok", "collector": "ok"},
				})
			}

			const windowStart = "2026-12-10T12:15:00Z"
			const windowEnd = "2026-12-17T12:15:00Z"
			first := listing(tc.listingProject, windowStart, "2026-12-17T12:00:00Z", firstListed)
			disjoint := listing(project, "2026-12-10T12:00:00Z", "2026-12-10T12:10:00Z", "2026-12-17T16:30:00Z")
			second := listing(project, "2026-12-17T12:00:00Z", windowEnd, secondListed)
			before := listing(project, "2026-12-03T12:15:00Z", windowStart, "2026-12-17T18:45:00Z")
			pieces := []struct {
				name, since, until string
				rows               []string
			}{
				{"window first", "2026-12-10T12:00:00Z", "2026-12-17T12:00:00Z", []string{first, disjoint,
					grade("window-run", "2026-12-11T08:05:00Z", 12)}},
				{"window second", "2026-12-17T12:00:00Z", "2026-12-17T13:00:00Z", []string{second}},
				{"before first", "2026-12-03T12:00:00Z", "2026-12-10T12:00:00Z", []string{before,
					grade("before-run", "2026-12-09T10:30:00Z", 8)}},
				{"before second", "2026-12-10T12:00:00Z", "2026-12-10T13:00:00Z", []string{before}},
			}
			expectedQueries := make([]string, len(pieces))
			for i, piece := range pieces {
				expectedQueries[i] = url.Values{
					"param_project":       {project},
					"param_experiment_id": {experimentID},
					"param_since":         {strconv.FormatInt(instant(piece.since).UnixMilli(), 10)},
					"param_until":         {strconv.FormatInt(instant(piece.until).UnixMilli(), 10)},
					"wait_end_of_query":   {"1"},
					"output_format_json_quote_64bit_integers": {"0"},
				}.Encode()
			}

			var mu sync.Mutex
			var statuses []int
			store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				index := len(statuses)
				name, status, exception := "unexpected", http.StatusBadRequest, ""
				defer func() {
					statuses = append(statuses, status)
					t.Logf("Store %s: %s %s -> HTTP %d, ClickHouse exception %q", name, r.Method, r.URL.RequestURI(), status, exception)
				}()
				if index >= len(pieces) {
					t.Errorf("extra Store request %s %s", r.Method, r.URL.RequestURI())
					http.Error(w, "extra fixture request", status)
					return
				}
				piece := pieces[index]
				name = piece.name
				statement, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || r.URL.Path != "/" || r.URL.Query().Encode() != expectedQueries[index] ||
					!strings.HasPrefix(string(statement), "SELECT ") || !strings.HasSuffix(string(statement), statementEnd) {
					t.Errorf("%s request = %s %s, SQL %q, body error %v; want POST /?%s with the parameterized scoped grade SELECT",
						name, r.Method, r.URL.RequestURI(), statement, err, expectedQueries[index])
					http.Error(w, "request does not match fixture", status)
					return
				}
				if name == "window second" && tc.refused {
					status, exception = http.StatusForbidden, "497"
					w.Header().Set("X-ClickHouse-Exception-Code", exception)
					http.Error(w, "Code: 497. DB::Exception: fixture reader has insufficient privileges. (ACCESS_DENIED)", status)
					return
				}
				status = http.StatusOK
				if _, err := fmt.Fprintln(w, strings.Join(piece.rows, "\n")); err != nil {
					t.Errorf("write %s Store response: %v", name, err)
				}
			}))
			t.Cleanup(store.Close)
			s := api.ServerForTest{Server: &core.Server{Telemetry: telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetry.Login{User: "reader"}})}}
			grades, source := api.ServerExperimentGradesReadForTest(&s, t.Context(), project, experimentID, instant(windowStart), instant(windowEnd))

			mu.Lock()
			gotStatuses := slices.Clone(statuses)
			mu.Unlock()
			wantStatuses := []int{200, 200, 200, 200}
			if tc.refused {
				wantStatuses[1] = 403
			}
			if !slices.Equal(gotStatuses, wantStatuses) {
				t.Fatalf("Store request census = %v, want %v in window-first, window-second, before-first, before-second order", gotStatuses, wantStatuses)
			}
			t.Logf("Store request census %v; grade response has %d measures; source = %s", gotStatuses, len(grades.Measures), jsonText(source))
			if source.ObservedAt == nil || source.ObservedAt.IsZero() {
				t.Errorf("source.observed_at = %s, want a read time", jsonText(source.ObservedAt))
			}
			if tc.refused {
				if len(grades.Measures) != 0 || grades.Reason == nil || *grades.Reason != refusal {
					t.Errorf("grades = %s, want unknown measures with reason %q", jsonText(grades), refusal)
				}
				if source.Reason == nil || *source.Reason != refusal {
					t.Errorf("source.reason = %s, want %q", jsonText(source.Reason), refusal)
				}
			} else {
				if len(grades.Measures) != 1 || grades.Reason != nil || source.Reason != nil {
					t.Fatalf("grades = %s, source = %s, want one known measure and no source-wide reason", jsonText(grades), jsonText(source))
				}
				item := grades.Measures[0]
				if item.Measure != measure || item.Reason != nil || len(item.Coverage) != 2 ||
					item.Coverage[0].ListedAt == nil || item.Coverage[0].ListedAt.Format(time.RFC3339Nano) != firstListed ||
					item.Coverage[1].ListedAt == nil || item.Coverage[1].ListedAt.Format(time.RFC3339Nano) != secondListed ||
					len(item.Runs) != 1 || item.Runs[0].RunID == nil || *item.Runs[0].RunID != "window-run" ||
					item.Before == nil || item.Before.RunID == nil || *item.Before.RunID != "before-run" ||
					item.Added == nil || item.Added.BuildFunctions == nil || *item.Added.BuildFunctions != 4 || !item.Added.CoversWindow {
					t.Errorf("measure = %s, want both eligible listings, the window and before runs, and +4 built functions across the window", jsonText(item))
				}
			}
			if tc.wantVersion == "" {
				if source.Version != nil || source.PublishedAt != nil {
					t.Errorf("source = %s, want null version and published_at for a foreign listing", jsonText(source))
				}
				return
			}
			if source.Version == nil || *source.Version != tc.wantVersion {
				t.Errorf("source.version = %s, want %q", jsonText(source.Version), tc.wantVersion)
			}
			if source.PublishedAt == nil || source.PublishedAt.Format(time.RFC3339Nano) != tc.wantVersion {
				t.Errorf("source.published_at = %s, want %q", jsonText(source.PublishedAt), tc.wantVersion)
			}
		})
	}
}
