//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const (
	demoBuildA = apitest.AfterMergeC0
	demoBuildB = apitest.AfterMergeC1
	demoBuildC = apitest.NewHeadCommit
)

type demoStep struct {
	Step          string `json:"step"`
	Version       string `json:"version"`
	Run           string `json:"run"`
	Key           string `json:"key"`
	Build         string `json:"build"`
	AppliedAt     string `json:"applied_at"`
	Status        int    `json:"status"`
	Answer        string `json:"answer"`
	ReceiptStatus string `json:"receipt_status,omitempty"`
	OrderOutcome  string `json:"order_outcome,omitempty"`
	HistoryBefore int    `json:"history_before"`
	HistoryAfter  int    `json:"history_after"`
	CurrentBefore string `json:"current_before"`
	CurrentAfter  string `json:"current_after"`
}

type demoRow struct {
	ID     string `json:"id"`
	Build  string `json:"build"`
	URL    string `json:"url"`
	At     string `json:"at"`
	Writer string `json:"writer"`
}

type demoResult struct {
	Image    string              `json:"image"`
	Revision string              `json:"revision"`
	Version  string              `json:"version"`
	Steps    []demoStep          `json:"steps"`
	Rows     []demoRow           `json:"rows"`
	Probes   map[string]string   `json:"probes"`
	Inserts  map[string]int      `json:"inserts"`
	Observed map[string][]string `json:"observed"`
}

func writeDemoResult(t *testing.T, result demoResult) {
	t.Helper()
	result.Revision = os.Getenv("DCB_DEMO_REVISION")
	if result.Revision == "" {
		result.Revision = "UNKNOWN: the run named no DCB_DEMO_REVISION"
	}
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DEMONSTRATION %s %s\n%s", result.Image, result.Version, encoded)
	directory := os.Getenv("DCB_DEMO_OUT")
	if directory == "" {
		return
	}
	if err := os.WriteFile(directory+"/"+result.Image+"-"+result.Version+".json", encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *receiptRig) demoRow(t *testing.T, id int64) demoRow {
	t.Helper()
	var row demoRow
	var at time.Time
	if err := r.Database.Pool.QueryRow(t.Context(),
		`select id::text, commit_sha, url, deployed_at, recorded_by::text
		from deploys where id = $1`, id).Scan(&row.ID, &row.Build, &row.URL, &at, &row.Writer); err != nil {
		t.Fatal(err)
	}
	row.At = at.UTC().Format(time.RFC3339Nano)
	return row
}

func demoReceiptBody(commit, key string, at time.Time, run, attempt string) map[string]any {
	body := receiptBody(receiptProgram, commit, key, at)
	receipt := body["apply_receipt"].(map[string]any)
	receipt["run_id"], receipt["run_attempt"] = run, attempt
	return body
}

// TestTheIsolatedDemonstrationOfTheCandidate is row 8e(c) against this change: four Applies at one
// destination with retries, a reverse-order arrival, a conflicting post and one key posted to two
// servers at once, through both mounted routes and real PostgreSQL. The same protocol against the
// release before this one lives in the old tree's copy of this file.
func TestTheIsolatedDemonstrationOfTheCandidate(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, true)
			zero := appliedHoursAgo(6)
			result := demoResult{Image: "candidate", Version: version,
				Probes: map[string]string{}, Inserts: map[string]int{}, Observed: map[string][]string{}}
			ids := map[string]int64{}
			currentOf := func() string {
				id := rig.current(receiptProgram)
				for name, known := range ids {
					if known == id {
						return name
					}
				}
				if id == 0 {
					return "none"
				}
				return "unknown"
			}
			keyedRead := func(server *receiptRig, run, attempt, key string) []receiptDeploy {
				t.Helper()
				return server.read(version, "&program="+receiptProgram+"&origin_repository_id=171972716&run_id="+run+
					"&run_attempt="+attempt+"&record_key="+key)
			}
			absent := func(step, run, attempt, key string) {
				t.Helper()
				if before := keyedRead(rig, run, attempt, key); len(before) != 0 {
					t.Fatalf("%s: the key %s/%s %s already reads %+v before any post of it", step, run, attempt, key, before)
				}
			}
			holds := func(step string, server *receiptRig, run, attempt, key, build string, at time.Time, id int64) {
				t.Helper()
				read := keyedRead(server, run, attempt, key)
				if len(read) != 1 || read[0].ID != id {
					t.Fatalf("%s: the keyed read of %s/%s %s answered %+v; want row %d alone", step, run, attempt, key, read, id)
				}
				stored := read[0]
				if stored.Commit != build || stored.URL != receiptApplyURL+key || !stored.DeployedAt.Equal(at.UTC().Truncate(time.Microsecond)) {
					t.Fatalf("%s: the stored row is %+v; want commit %s, url %s and completion %s, the facts posted",
						step, stored, build, receiptApplyURL+key, at.UTC().Format(time.RFC3339Nano))
				}
				if stored.Receipt == nil || stored.Receipt.RunID != run || stored.Receipt.RunAttempt != attempt ||
					stored.Receipt.RecordKey != key || stored.Receipt.ArchiveDigest != receiptDigest ||
					stored.Receipt.OriginRepositoryID != "171972716" {
					t.Fatalf("%s: the stored receipt is %+v; want the key %s/%s %s of origin 171972716 with its digest",
						step, stored.Receipt, run, attempt, key)
				}
				var writer struct {
					Kind    string `json:"kind"`
					ID      string `json:"id"`
					Service string `json:"service"`
				}
				recorded := rig.demoRow(t, id).Writer
				if err := json.Unmarshal([]byte(recorded), &writer); err != nil {
					t.Fatalf("%s: row %d records the writer %s, which is not an actor: %v", step, id, recorded, err)
				}
				if writer.Kind != "session" || writer.ID != receiptSession || writer.Service != receiptService {
					t.Fatalf("%s: row %d records the writer %s; want session %s of service %s",
						step, id, recorded, receiptSession, receiptService)
				}
			}
			post := func(step, name, run, attempt, key, build string, at time.Time, want int) demoStep {
				t.Helper()
				record := demoStep{Step: step, Version: version, Run: run + "/" + attempt, Key: key, Build: build[:2],
					AppliedAt: at.UTC().Format(time.RFC3339), HistoryBefore: rig.rows(receiptProgram), CurrentBefore: currentOf()}
				if want == http.StatusCreated {
					absent(step, run, attempt, key)
				} else {
					holds(step+", before", rig, run, attempt, key, build, at, ids[name])
				}
				answer := rig.post(version, receiptSession, demoReceiptBody(build, key, at, run, attempt), want)
				record.Status = want
				if answer.Receipt != nil {
					record.ReceiptStatus = answer.Receipt.Status
				}
				record.OrderOutcome = answer.OrderOutcome
				if _, known := ids[name]; !known && answer.ID != 0 {
					ids[name] = answer.ID
				}
				for known, id := range ids {
					if id == answer.ID {
						record.Answer = known
					}
				}
				holds(step, rig, run, attempt, key, build, at, answer.ID)
				record.HistoryAfter, record.CurrentAfter = rig.rows(receiptProgram), currentOf()
				result.Steps = append(result.Steps, record)
				return record
			}

			first := post("1 publish run 101 attempt 1", "a1", "101", "1", "render", demoBuildA, zero, http.StatusCreated)
			if first.HistoryAfter != 1 || first.CurrentAfter != "a1" || first.OrderOutcome != "current" || first.ReceiptStatus != "stored" {
				t.Fatalf("step 1 answered %+v; want history 1, current a1, a stored row that is current", first)
			}
			retry := post("2 retry run 101 attempt 1", "a1", "101", "1", "render", demoBuildA, zero, http.StatusOK)
			if retry.HistoryAfter != 1 || retry.CurrentAfter != "a1" || retry.Answer != "a1" || retry.ReceiptStatus != "already_stored" {
				t.Fatalf("the retry answered %+v; want a1 already_stored and no second row", retry)
			}
			second := post("3 publish run 101 attempt 2", "a2", "101", "2", "render-retry", demoBuildA, zero.Add(time.Second), http.StatusCreated)
			if second.HistoryAfter != 2 || second.CurrentAfter != "a2" || second.OrderOutcome != "current" {
				t.Fatalf("the same build under a second attempt answered %+v; want its own row, current", second)
			}
			newer := post("4 publish run 103 attempt 1", "b", "103", "1", "render-b", demoBuildB, zero.Add(3*time.Second), http.StatusCreated)
			if newer.HistoryAfter != 3 || newer.CurrentAfter != "b" || newer.OrderOutcome != "current" {
				t.Fatalf("the newer build answered %+v; want its own row, current", newer)
			}
			reverse := post("5 publish run 102 attempt 1, arriving last", "c", "102", "1", "render-c", demoBuildC, zero.Add(2*time.Second), http.StatusCreated)
			if reverse.HistoryAfter != 4 || reverse.CurrentAfter != "b" || reverse.OrderOutcome != "superseded" {
				t.Fatalf("the reverse-order arrival answered %+v; want its own row, superseded, current unchanged", reverse)
			}
			late := post("6 retry run 101 attempt 1 again", "a1", "101", "1", "render", demoBuildA, zero, http.StatusOK)
			if late.HistoryAfter != 4 || late.CurrentAfter != "b" || late.Answer != "a1" || late.ReceiptStatus != "already_stored" {
				t.Fatalf("the late retry answered %+v; want a1 already_stored and nothing changed", late)
			}

			conflict := demoStep{Step: "7 post the first key with another build", Version: version, Run: "101/1", Key: "render",
				Build: demoBuildC[:2], AppliedAt: zero.UTC().Format(time.RFC3339),
				HistoryBefore: rig.rows(receiptProgram), CurrentBefore: currentOf(), Status: http.StatusConflict,
				Answer: apicode.DeployReceiptConflict.Name()}
			holds("7, before", rig, "101", "1", "render", demoBuildA, zero, ids["a1"])
			rig.refusal(version, receiptSession, demoReceiptBody(demoBuildC, "render", zero, "101", "1"), http.StatusConflict, apicode.DeployReceiptConflict)
			holds("7, after", rig, "101", "1", "render", demoBuildA, zero, ids["a1"])
			conflict.HistoryAfter, conflict.CurrentAfter = rig.rows(receiptProgram), currentOf()
			result.Steps = append(result.Steps, conflict)
			if conflict.HistoryAfter != 4 || conflict.CurrentAfter != "b" {
				t.Fatalf("the conflicting post left %+v; want four rows and current b", conflict)
			}

			race := demoStep{Step: "8 post run 103 attempt 2 to two servers at once", Version: version, Run: "103/2",
				Key: "render-b2", Build: demoBuildB[:2], AppliedAt: zero.Add(4 * time.Second).UTC().Format(time.RFC3339),
				HistoryBefore: rig.rows(receiptProgram), CurrentBefore: currentOf()}
			absent("8", "103", "2", "render-b2")
			body := demoReceiptBody(demoBuildB, "render-b2", zero.Add(4*time.Second), "103", "2")
			answers := make([]receiptDeploy, 2)
			codes := make([]int, 2)
			servers := []*receiptRig{rig, rig.secondServer()}
			var wait sync.WaitGroup
			release := holdDeployProgram(t, rig.Database.Pool, receiptRepo, receiptProgram)
			for i, server := range servers {
				wait.Add(1)
				go func() {
					defer wait.Done()
					response := server.Serve(server.caller.Presenting(t, http.MethodPost, "/api/"+version+"/deploys", receiptSession, body))
					codes[i] = response.Code
					if response.Code != http.StatusCreated && response.Code != http.StatusOK {
						return
					}
					if version == "v1" {
						answers[i] = apitest.DecodeBody[struct {
							Deploy receiptDeploy `json:"deploy"`
						}](t, response).Deploy
						return
					}
					answers[i] = apitest.DecodeBody[receiptDeploy](t, response)
				}()
			}
			awaitWaitingWriters(t, rig.Database.Pool, 2)
			release()
			wait.Wait()
			created, already := 0, 0
			for _, code := range codes {
				switch code {
				case http.StatusCreated:
					created++
				case http.StatusOK:
					already++
				}
			}
			if created != 1 || already != 1 {
				t.Fatalf("the two servers answered codes %v; want exactly one 201 and one 200", codes)
			}
			if answers[0].ID == 0 || answers[0].ID != answers[1].ID {
				t.Fatalf("the two servers answered rows %d and %d, codes %v; want one row named twice", answers[0].ID, answers[1].ID, codes)
			}
			ids["b2"] = answers[0].ID
			raced := zero.Add(4 * time.Second)
			holds("8, the first server", rig, "103", "2", "render-b2", demoBuildB, raced, answers[0].ID)
			holds("8, the second server", servers[1], "103", "2", "render-b2", demoBuildB, raced, answers[0].ID)
			race.Status, race.Answer = codes[0], "b2"
			race.ReceiptStatus, race.OrderOutcome = answers[0].Receipt.Status, answers[0].OrderOutcome
			race.HistoryAfter, race.CurrentAfter = rig.rows(receiptProgram), currentOf()
			result.Steps = append(result.Steps, race)
			result.Inserts["two servers, one key"] = race.HistoryAfter - race.HistoryBefore
			result.Observed["two server answers"] = []string{answers[0].Receipt.Status, answers[1].Receipt.Status}
			if race.HistoryAfter != 5 || race.CurrentAfter != "b2" {
				t.Fatalf("the two-server post left %+v; want one insert, history 5 and current b2", race)
			}
			stored, err := delivery.CurrentDeploys(t.Context(), rig.Database.Pool, receiptRepo)
			if err != nil {
				t.Fatal(err)
			}
			for _, deploy := range stored {
				if deploy.Program == receiptProgram {
					result.Probes["independent current read"] = deploy.Commit[:2]
				}
			}
			for _, name := range []string{"a1", "a2", "b", "c", "b2"} {
				result.Rows = append(result.Rows, rig.demoRow(t, ids[name]))
			}
			if len(result.Rows) != 5 {
				t.Fatalf("the demonstration recorded %d rows, want the five it stored", len(result.Rows))
			}
			writeDemoResult(t, result)
		})
	}
}
