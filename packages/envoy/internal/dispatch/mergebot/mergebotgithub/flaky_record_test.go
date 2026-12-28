package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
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
func TestFlakyRecordDecodesAHistoricalSHA256Repository(t *testing.T) {
	data := changedRecord(t, func(m map[string]any) {
		rows := m["confirmed_flaky"].([]any)
		rows[0].(map[string]any)["main_commit"] = strings.Repeat("1", 64)
	})
	if record := selectedRecord(t, data); len(record.ConfirmedFlaky) != 1 || record.ConfirmedFlaky[0].MainCommit != strings.Repeat("1", 64) {
		t.Fatalf("historical main commit was lost: %+v", record)
	}
}

func TestFlakyRecordRefusesAMainCommitThatIsNoWholeCommitID(t *testing.T) {
	for name, commit := range map[string]string{
		"39 digits":            strings.Repeat("1", 39),
		"63 digits":            strings.Repeat("1", 63),
		"65 digits":            strings.Repeat("1", 65),
		"64 upper-case digits": strings.Repeat("A", 64),
	} {
		t.Run(name, func(t *testing.T) {
			data := changedRecord(t, func(m map[string]any) {
				m["confirmed_flaky"].([]any)[0].(map[string]any)["main_commit"] = commit
			})
			if _, err := selectRecords([]mergebotgithub.RecordPublication{publication(10, "2026-12-09T02:00:00Z")}, map[int64][]byte{10: data}); err == nil || !strings.Contains(err.Error(), "incomplete flaky target") {
				t.Fatalf("a main commit of %s gave %v", name, err)
			}
		})
	}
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
func TestFlakyRecordOrdersByReadThroughNotByUpload(t *testing.T) {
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
	if len(r.ConfirmedFlaky) != 0 {
		t.Fatalf("the higher artifact ID must win, got %+v", r.ConfirmedFlaky)
	}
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
	if len(r.ConfirmedFlaky) != 1 || r.ConfirmedFlaky[0].Target != "//pkg:x_test" || r.ConfirmedFlaky[0].InputKey != strings.Repeat("a", 64) {
		t.Fatalf("the newer artifact's test and key were lost: %+v", r.ConfirmedFlaky)
	}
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
