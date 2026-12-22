package mergebotgithub_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func recordTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}
func recordFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/main-record/example.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func changedRecord(t *testing.T, change func(map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(recordFixture(t), &m); err != nil {
		t.Fatal(err)
	}
	change(m)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func selectedRecord(t *testing.T, data []byte) mergebotgithub.MainRecord {
	t.Helper()
	r, err := mergebotgithub.SelectMainRecord(context.Background(), repo, []mergebotgithub.RecordPublication{{ID: 10, CreatedAt: recordTime("2026-12-09T02:00:00Z"), Workflow: mergebotgithub.MainRecordWorkflow, Branch: "main", HeadRepository: repo, Conclusion: "success"}}, time.Time{}, func(context.Context, mergebotgithub.RecordPublication) ([]byte, error) { return data, nil })
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func confirms(t *testing.T, r mergebotgithub.MainRecord, target, key string, run int64, at time.Time, want bool) {
	t.Helper()
	got, err := r.Confirmed(repo, target, key, run, at)
	if err != nil || got != want {
		t.Fatalf("Confirmed = %v, %v; want %v", got, err, want)
	}
}

var recordKey = strings.Repeat("a", 64)

func TestFlakyRecordAdmitsTheExactRowAtItsKey(t *testing.T) {
	confirms(t, selectedRecord(t, recordFixture(t)), "//pkg:x_test", recordKey, 99, recordTime("2026-12-09T01:00:00Z"), true)
}
func TestFlakyRecordAdmitsNoConfirmationLaterThanTheFailedStart(t *testing.T) {
	r := selectedRecord(t, recordFixture(t))
	confirms(t, r, "//pkg:x_test", recordKey, 99, recordTime("2026-12-08T23:59:59Z"), false)
	confirms(t, r, "//pkg:x_test", recordKey, 99, recordTime("2026-12-09T00:00:00Z"), true)
}
func TestFlakyRecordNeverAdmitsAnExcludedRun(t *testing.T) {
	r := selectedRecord(t, recordFixture(t))
	for _, run := range []int64{1, 2, 5} {
		confirms(t, r, "//pkg:x_test", recordKey, run, recordTime("2026-12-09T01:00:00Z"), false)
	}
}
func TestFlakyRecordADifferentTargetAtTheKeyAdmitsNothing(t *testing.T) {
	confirms(t, selectedRecord(t, recordFixture(t)), "//pkg:other_test", recordKey, 99, recordTime("2026-12-09T01:00:00Z"), false)
}
func TestFlakyRecordAnEmptyKeyAdmitsNothing(t *testing.T) {
	r := selectedRecord(t, recordFixture(t))
	if got, err := r.Confirmed(repo, "//pkg:x_test", "", 99, recordTime("2026-12-09T01:00:00Z")); got || err == nil {
		t.Fatalf("empty key = %v, %v", got, err)
	}
}
func TestFlakyRecordACaseRowAuthorizesNoTarget(t *testing.T) {
	data := changedRecord(t, func(m map[string]any) { m["confirmed_cases"] = m["confirmed_flaky"]; m["confirmed_flaky"] = []any{} })
	confirms(t, selectedRecord(t, data), "//pkg:x_test", recordKey, 99, recordTime("2026-12-09T01:00:00Z"), false)
}
func TestFlakyRecordACompleteRecordWithoutTheRowIsFalseWithNoError(t *testing.T) {
	confirms(t, selectedRecord(t, recordFixture(t)), "//pkg:x_test", strings.Repeat("b", 64), 99, recordTime("2026-12-09T01:00:00Z"), false)
}

// A main record of a repository whose objects GitHub names in SHA-256 names its main commit by 64
// hex digits, and its rows admit as a SHA-1 repository's 40 do (the test above them).
func TestFlakyRecordOfASHA256RepositoryAdmitsItsRow(t *testing.T) {
	data := changedRecord(t, func(m map[string]any) {
		rows := m["confirmed_flaky"].([]any)
		rows[0].(map[string]any)["main_commit"] = strings.Repeat("1", 64)
	})
	confirms(t, selectedRecord(t, data), "//pkg:x_test", recordKey, 99, recordTime("2026-12-09T01:00:00Z"), true)
}

func publication(id int64, created string) mergebotgithub.RecordPublication {
	return mergebotgithub.RecordPublication{ID: id, CreatedAt: recordTime(created), Workflow: mergebotgithub.MainRecordWorkflow, Branch: "main", HeadRepository: repo, Conclusion: "success"}
}
func selectRecords(pubs []mergebotgithub.RecordPublication, payload map[int64][]byte) (mergebotgithub.MainRecord, error) {
	return mergebotgithub.SelectMainRecord(context.Background(), repo, pubs, time.Time{}, func(_ context.Context, p mergebotgithub.RecordPublication) ([]byte, error) {
		data, ok := payload[p.ID]
		if !ok {
			return nil, errors.New("artifact unavailable")
		}
		return data, nil
	})
}
func cutoffRecord(t *testing.T, cutoff string) []byte {
	return changedRecord(t, func(m map[string]any) { m["read_through"] = cutoff })
}
func TestFlakyRecordOrdersByReadThroughNotByUpload(t *testing.T) { testHistoricalRecord(t) }
func TestFlakyRecordALaterHistoricalUploadDoesNotDisplaceANewerCutoff(t *testing.T) {
	testHistoricalRecord(t)
}
func testHistoricalRecord(t *testing.T) {
	newer := publication(10, "2026-12-09T02:00:00Z")
	old := publication(20, "2026-12-09T03:00:00Z")
	r, err := selectRecords([]mergebotgithub.RecordPublication{newer, old}, map[int64][]byte{10: recordFixture(t), 20: cutoffRecord(t, "2026-12-08T00:00:00Z")})
	if err != nil || !r.ReadThrough.Equal(recordTime("2026-12-09T00:00:00Z")) {
		t.Fatalf("selection = %+v, %v", r, err)
	}
}
func TestFlakyRecordBreaksAnEqualCutoffByArtifactID(t *testing.T) {
	a, b := publication(10, "2026-12-09T02:00:00Z"), publication(20, "2026-12-09T01:00:00Z")
	r, err := selectRecords([]mergebotgithub.RecordPublication{a, b}, map[int64][]byte{10: recordFixture(t), 20: changedRecord(t, func(m map[string]any) { m["confirmed_flaky"] = []any{} })})
	if err != nil {
		t.Fatal(err)
	}
	confirms(t, r, "//pkg:x_test", recordKey, 99, recordTime("2026-12-09T01:00:00Z"), false)
}
func TestFlakyRecordHighestCutoffIncompleteDeniesBesideAnOlderComplete(t *testing.T) {
	a, b := publication(10, "2026-12-08T02:00:00Z"), publication(20, "2026-12-09T02:00:00Z")
	_, err := selectRecords([]mergebotgithub.RecordPublication{a, b}, map[int64][]byte{10: cutoffRecord(t, "2026-12-08T00:00:00Z"), 20: changedRecord(t, func(m map[string]any) { m["complete"] = false })})
	if err == nil {
		t.Fatal("incomplete highest cutoff admitted an older complete record")
	}
}
func TestFlakyRecordHighestCutoffFromAFailedProducerRunDenies(t *testing.T) {
	p := publication(20, "2026-12-09T02:00:00Z")
	p.Conclusion = "failure"
	_, err := selectRecords([]mergebotgithub.RecordPublication{p}, map[int64][]byte{20: recordFixture(t)})
	if err == nil {
		t.Fatal("failed producer admitted")
	}
}
func TestFlakyRecordAnExpiredArtifactCreatedBeforeTheCutoffDoesNotBlock(t *testing.T) {
	a, b := publication(10, "2026-12-08T23:59:59Z"), publication(20, "2026-12-09T02:00:00Z")
	a.Expired = true
	r, err := selectRecords([]mergebotgithub.RecordPublication{a, b}, map[int64][]byte{20: recordFixture(t)})
	if err != nil {
		t.Fatal(err)
	}
	confirms(t, r, "//pkg:x_test", recordKey, 99, recordTime("2026-12-09T01:00:00Z"), true)
}
func TestFlakyRecordAnUnreadableArtifactCreatedAfterTheCutoffDenies(t *testing.T) {
	a, b := publication(10, "2026-12-09T01:00:00Z"), publication(20, "2026-12-09T02:00:00Z")
	_, err := selectRecords([]mergebotgithub.RecordPublication{a, b}, map[int64][]byte{20: recordFixture(t)})
	if err == nil {
		t.Fatal("unreadable potentially newer cutoff admitted")
	}
}
func TestFlakyRecordRejectsACutoffLaterThanItsUpload(t *testing.T) {
	_, err := selectRecords([]mergebotgithub.RecordPublication{publication(10, "2026-12-08T23:59:59Z")}, map[int64][]byte{10: recordFixture(t)})
	if err == nil {
		t.Fatal("future cutoff admitted")
	}
}
func TestFlakyRecordIgnoresAnotherWorkflowOrBranch(t *testing.T) {
	for _, kind := range []string{"workflow", "branch", "fork"} {
		t.Run(kind, func(t *testing.T) {
			p := publication(30, "2026-12-09T03:00:00Z")
			switch kind {
			case "workflow":
				p.Workflow = ".github/workflows/other.yaml"
			case "branch":
				p.Branch = "scratch"
			case "fork":
				p.HeadRepository = "fork/widgets"
			}
			_, err := selectRecords([]mergebotgithub.RecordPublication{p}, nil)
			if err == nil {
				t.Fatal("foreign publication admitted")
			}
		})
	}
}
func TestFlakyRecordOfAnotherVersionIsUnsupported(t *testing.T) {
	_, err := selectRecords([]mergebotgithub.RecordPublication{publication(10, "2026-12-09T02:00:00Z")}, map[int64][]byte{10: changedRecord(t, func(m map[string]any) { m["version"] = 2 })})
	if err == nil {
		t.Fatal("unsupported version admitted")
	}
}
func TestFlakyRecordAsOfExcludesLaterPublications(t *testing.T) {
	_, err := mergebotgithub.SelectMainRecord(context.Background(), repo, []mergebotgithub.RecordPublication{publication(10, "2026-12-09T02:00:00Z")}, recordTime("2026-12-09T01:00:00Z"), func(context.Context, mergebotgithub.RecordPublication) ([]byte, error) {
		t.Fatal("read a publication after as-of")
		return nil, nil
	})
	if err == nil {
		t.Fatal("no publications admitted")
	}
}

func TestFlakyRecordAFailedSelectionUsesNoCachedAnswer(t *testing.T) {
	t.Parallel()
	z := stagingZip(t, "main-record.json", recordFixture(t))
	listFails := false
	listings := 0
	_, client := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/artifacts":
			listings++
			if listFails {
				http.NotFound(w, r)
				return
			}
			if r.URL.Query().Get("name") != "main-record" {
				t.Errorf("unfiltered publication listing: %s", r.URL)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "artifacts": []any{map[string]any{"id": 1, "name": "main-record", "created_at": "2026-12-09T02:00:00Z", "size_in_bytes": len(z), "digest": fmt.Sprintf("sha256:%x", sha256.Sum256(z)), "workflow_run": map[string]any{"id": 10}}}})
		case "/repos/" + repo + "/actions/runs/10":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 10, "path": mergebotgithub.MainRecordWorkflow, "head_branch": "main", "head_repository": map[string]any{"full_name": repo}, "status": "completed", "conclusion": "success"})
		case "/repos/" + repo + "/actions/artifacts/1/zip":
			w.Header().Set("Location", githubtest.URL(r, "/storage/1"))
			w.WriteHeader(http.StatusFound)
		case "/storage/1":
			_, _ = w.Write(z)
		default:
			t.Errorf("unexpected record request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	f := mergebotgithub.FlakyRecordFor("on", client)
	ok, err := f.Confirmed(t.Context(), repo, "//pkg:x_test", recordKey, 99, recordTime("2026-12-09T01:00:00Z"))
	if err != nil || !ok {
		t.Fatalf("initial admission = %v %v", ok, err)
	}
	listFails = true
	ok, err = f.Confirmed(t.Context(), repo, "//pkg:x_test", recordKey, 99, recordTime("2026-12-09T01:00:00Z"))
	if err == nil || ok || listings != 2 {
		t.Fatalf("cached eligibility survived failed selection: %v %v, listings %d", ok, err, listings)
	}
}

func TestFlakyRecordOffReadsNothing(t *testing.T) {
	t.Parallel()
	_, client := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("retry record off sent %s", r.URL)
		http.NotFound(w, r)
	})
	for _, mode := range []string{"", "off"} {
		f := mergebotgithub.FlakyRecordFor(mode, client)
		ok, err := f.Confirmed(t.Context(), repo, "//pkg:x_test", recordKey, 99, recordTime("2026-12-09T01:00:00Z"))
		if ok || !errors.Is(err, mergebotgithub.ErrRetryRecordOff) {
			t.Fatalf("off = %v %v", ok, err)
		}
	}
}
