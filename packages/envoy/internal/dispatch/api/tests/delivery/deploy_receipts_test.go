//go:build testhooks

package delivery_test

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	receiptRepo     = "example-org/deployment"
	receiptProgram  = "frontend"
	receiptOther    = "database"
	receiptService  = receiptRepo + "/.github/workflows/deploy.yaml@refs/heads/main"
	receiptSession  = "deploy-workflow-deploys"
	receiptOrigin   = int64(171972716)
	receiptDigest   = "sha256:" + "aa" + "00000000000000000000000000000000000000000000000000000000000000"
	otherDigest     = "sha256:" + "bb" + "00000000000000000000000000000000000000000000000000000000000000"
	receiptApplyURL = "https://example.test/runs/900/apply/"
)

type storedReceipt struct {
	OriginRepositoryID string `json:"origin_repository_id"`
	RunID              string `json:"run_id"`
	RunAttempt         string `json:"run_attempt"`
	RecordKey          string `json:"record_key"`
	ArchiveDigest      string `json:"archive_digest"`
	Status             string `json:"receipt_status"`
}

type receiptDeploy struct {
	ID           int64          `json:"id"`
	Repo         string         `json:"repo"`
	Program      string         `json:"program"`
	Commit       string         `json:"commit"`
	DeployedAt   time.Time      `json:"deployed_at"`
	URL          string         `json:"url"`
	Receipt      *storedReceipt `json:"receipt"`
	OrderOutcome string         `json:"order_outcome"`
}

type receiptRig struct {
	*testserver.BrokerTokenRig
	caller *testserver.BrokerCaller
	t      *testing.T
}

func receiptRecorderPolicy() string {
	return receiptService + "=" + receiptSession + "=" + receiptRepo + "=" + receiptProgram + " " +
		receiptService + "=" + receiptSession + "=" + receiptRepo + "=" + receiptOther
}

func newReceiptRig(t *testing.T, switched bool) *receiptRig {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		DeployRecorderRows:   testserver.MustDeployRecorderRows(t, receiptRecorderPolicy()),
		DeployRecorderOrigin: receiptOrigin,
	})
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.DeploysOnlyToken(caller.Jkt)
	answer.Service, answer.Session = receiptService, receiptSession
	rig.Broker.Says(receiptSession, answer)
	stranger := apitest.DeploysOnlyToken(caller.Jkt)
	stranger.Service, stranger.Session = receiptService, "another-session"
	rig.Broker.Says("another-session", stranger)
	if _, err := rig.Database.Pool.Exec(t.Context(),
		`insert into projects (key, name, default_assignee, default_repo) values ('DPLY', 'Deployment', 'alice', $1)
		on conflict (key) do update set default_repo = excluded.default_repo`, receiptRepo); err != nil {
		t.Fatalf("link a project to %s, so a deploy write has a known recipient: %v", receiptRepo, err)
	}
	if switched {
		if _, err := delivery.SwitchDeployPointer(t.Context(), rig.Database.Pool, true, true, "receipt-test-build"); err != nil {
			t.Fatalf("admit Apply receipts: %v", err)
		}
	}
	return &receiptRig{BrokerTokenRig: rig, caller: caller, t: t}
}

func (r *receiptRig) secondServer() *receiptRig {
	r.t.Helper()
	peer := testserver.NewBrokerTokenRigOn(r.t, testserver.TestServerOptions{
		Store:                storetest.Reopened(r.t, r.Database, func(*pgxpool.Config) {}),
		DeployRecorderRows:   testserver.MustDeployRecorderRows(r.t, receiptRecorderPolicy()),
		DeployRecorderOrigin: receiptOrigin,
	})
	answer := apitest.DeploysOnlyToken(r.caller.Jkt)
	answer.Service, answer.Session = receiptService, receiptSession
	peer.Broker.Says(receiptSession, answer)
	if peer.Database.Pool == r.Database.Pool {
		r.t.Fatal("the second server shares the first server's pool, so the two posts are one client")
	}
	return &receiptRig{BrokerTokenRig: peer, caller: r.caller, t: r.t}
}

func holdDeployProgram(t *testing.T, pool *store.Pool, repo, program string) func() {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(),
		`select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`, repo, program); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback(t.Context()) }
}

func awaitWaitingWriters(t *testing.T, pool *store.Pool, want int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var waiting int
		if err := pool.QueryRow(t.Context(), `select count(*) from pg_locks
			where locktype = 'advisory' and not granted
			and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d writers wait for the pair's lock, want %d: the two posts never overlapped", waiting, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func receiptBody(program, commit, key string, at time.Time) map[string]any {
	body := map[string]any{
		"repo": receiptRepo, "program": program, "commit": commit,
		"deployed_at": at.UTC().Format(time.RFC3339Nano), "url": receiptApplyURL + key,
		"apply_receipt": map[string]any{
			"origin_repository_id": "171972716", "run_id": "900", "run_attempt": "1",
			"record_key": key, "archive_digest": receiptDigest,
		},
	}
	return body
}

func (r *receiptRig) post(version, session string, body map[string]any, want int) receiptDeploy {
	r.t.Helper()
	path := "/api/" + version + "/deploys"
	response := r.Serve(r.caller.Presenting(r.t, http.MethodPost, path, session, body))
	if response.Code != want {
		r.t.Fatalf("%s: HTTP %d, want %d: %s", path, response.Code, want, response.Body)
	}
	if want != http.StatusOK && want != http.StatusCreated {
		return receiptDeploy{}
	}
	if version == "v1" {
		return apitest.DecodeBody[struct {
			Deploy receiptDeploy `json:"deploy"`
		}](r.t, response).Deploy
	}
	return apitest.DecodeBody[receiptDeploy](r.t, response)
}

func (r *receiptRig) refusal(version, session string, body map[string]any, status int, code apicode.Code) {
	r.t.Helper()
	path := "/api/" + version + "/deploys"
	response := r.Serve(r.caller.Presenting(r.t, http.MethodPost, path, session, body))
	if response.Code != status || !strings.Contains(response.Body.String(), code.Name()) {
		r.t.Fatalf("%s: HTTP %d %s; want %d %s", path, response.Code, response.Body, status, code.Name())
	}
}

func (r *receiptRig) rows(program string) int {
	r.t.Helper()
	var rows int
	if err := r.Database.Pool.QueryRow(r.t.Context(),
		`select count(*) from deploys where repo = $1 and program = $2`, receiptRepo, program).Scan(&rows); err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func (r *receiptRig) current(program string) int64 {
	r.t.Helper()
	deploy, err := delivery.CurrentDeployByPointer(r.t.Context(), r.Database.Pool, receiptRepo, program)
	if err != nil {
		r.t.Fatal(err)
	}
	return deploy.ID
}

func (r *receiptRig) written(program string) []bool {
	r.t.Helper()
	rows, err := r.Database.Pool.Query(r.t.Context(),
		`select coalesce((payload->>'current')::bool, false) from events
		where type = $1 and payload->>'program' = $2 order by id`, model.DeployWrittenEventType, program)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var selections []bool
	for rows.Next() {
		var current bool
		if err := rows.Scan(&current); err != nil {
			r.t.Fatal(err)
		}
		selections = append(selections, current)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return selections
}

// TestOneApplyKeepsOneDeployRowThroughEveryRetry is the contract's five arrival cases: a retry of
// the same key, a reapply of the same commit under a new key, an older Apply arriving after a
// newer one, the same key with other facts, and the same key posted twice at once.
func TestOneApplyKeepsOneDeployRowThroughEveryRetry(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, true)
			applied := appliedHoursAgo(6)
			first := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "apply-one", applied), http.StatusCreated)
			if first.ID == 0 || first.Receipt == nil || first.Receipt.Status != "stored" || first.OrderOutcome != "current" ||
				first.Receipt.RecordKey != "apply-one" || first.Receipt.RunID != "900" || first.Receipt.OriginRepositoryID != "171972716" {
				t.Fatalf("the first receipt answered %+v (receipt %+v); want a stored row, current, with its key", first, first.Receipt)
			}

			retry := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "apply-one", applied), http.StatusOK)
			if retry.ID != first.ID || retry.Receipt == nil || retry.Receipt.Status != "already_stored" {
				t.Fatalf("a retry of the stored key answered %+v; want row %d already_stored", retry, first.ID)
			}

			again := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "apply-two", applied.Add(time.Hour)), http.StatusCreated)
			if again.ID == first.ID || again.OrderOutcome != "current" || rig.current(receiptProgram) != again.ID {
				t.Fatalf("the same commit under a second key answered %+v; want its own row, current", again)
			}

			older := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC2, "apply-late", applied.Add(-time.Hour)), http.StatusCreated)
			if older.ID == 0 || older.OrderOutcome != "superseded" || rig.current(receiptProgram) != again.ID {
				t.Fatalf("an older Apply arriving late answered %+v and left current %d; want its own row, superseded, current %d",
					older, rig.current(receiptProgram), again.ID)
			}

			conflicting := receiptBody(receiptProgram, apitest.AfterMergeC2, "apply-one", applied)
			rig.refusal(version, receiptSession, conflicting, http.StatusConflict, apicode.DeployReceiptConflict)
			if rows := rig.rows(receiptProgram); rows != 3 {
				t.Fatalf("after the conflict the program holds %d rows, want 3", rows)
			}

			race := receiptBody(receiptProgram, apitest.AfterMergeC1, "apply-at-once", applied.Add(30*time.Minute))
			servers := []*receiptRig{rig, rig.secondServer()}
			codes := make([]int, len(servers))
			var wait sync.WaitGroup
			release := holdDeployProgram(t, rig.Database.Pool, receiptRepo, receiptProgram)
			for i, server := range servers {
				wait.Add(1)
				go func() {
					defer wait.Done()
					codes[i] = server.Serve(server.caller.Presenting(t, http.MethodPost, "/api/"+version+"/deploys", receiptSession, race)).Code
				}()
			}
			awaitWaitingWriters(t, rig.Database.Pool, 2)
			release()
			wait.Wait()
			created, stored := 0, 0
			for _, code := range codes {
				switch code {
				case http.StatusCreated:
					created++
				case http.StatusOK:
					stored++
				}
			}
			if created != 1 || stored != 1 {
				t.Fatalf("two servers posting one key answered %v; want exactly one 201 and one 200", codes)
			}
			if rows := rig.rows(receiptProgram); rows != 4 {
				t.Fatalf("two servers posting one key left %d rows, want 4", rows)
			}
			selections := rig.written(receiptProgram)
			want := []bool{true, true, false, false}
			if len(selections) != len(want) {
				t.Fatalf("deploy.written selections are %v; want one for each of the four stored rows", selections)
			}
			for i, current := range want {
				if selections[i] != current {
					t.Fatalf("deploy.written selections are %v; want %v, the outcomes current, current, superseded, superseded", selections, want)
				}
			}
		})
	}
}

// TestEqualApplyCompletionsLeaveTheCurrentBuildWhereItIs: the producer gives no order within one
// second, so an equal completion is history and the window does not reopen.
func TestEqualApplyCompletionsLeaveTheCurrentBuildWhereItIs(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, true)
			applied := appliedHoursAgo(6)
			first := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "tied-one", applied), http.StatusCreated)
			second := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC2, "tied-two", applied), http.StatusCreated)
			if second.OrderOutcome != "same_clock" || rig.current(receiptProgram) != first.ID {
				t.Fatalf("an equal completion answered %s and left current %d; want same_clock and row %d",
					second.OrderOutcome, rig.current(receiptProgram), first.ID)
			}
			third := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "tied-three", applied), http.StatusCreated)
			if third.OrderOutcome != "same_clock" || rig.current(receiptProgram) != first.ID || rig.rows(receiptProgram) != 3 {
				t.Fatalf("a third Apply at that second answered %s and left current %d of %d rows; want same_clock and row %d",
					third.OrderOutcome, rig.current(receiptProgram), rig.rows(receiptProgram), first.ID)
			}
		})
	}
}

// TestAProvedLaterRollbackBecomesCurrentOverALegacyIncumbent: a later Apply promotes whatever its
// commit, and an Apply that cannot be ordered against a server-stamped row holds current.
func TestAProvedLaterRollbackBecomesCurrentOverALegacyIncumbent(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, true)
			applied := appliedHoursAgo(6)
			forward := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC2, "forward", applied), http.StatusCreated)
			rollback := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "rollback", applied.Add(time.Minute)), http.StatusCreated)
			if rollback.OrderOutcome != "current" || rig.current(receiptProgram) != rollback.ID || rollback.ID == forward.ID {
				t.Fatalf("a proved later rollback answered %s and left current %d; want current and its own row %d",
					rollback.OrderOutcome, rig.current(receiptProgram), rollback.ID)
			}

			legacy := apitest.DeployBody(receiptOther, apitest.AfterMergeC2)
			legacy["repo"] = receiptRepo
			legacy["deployed_at"] = applied.Add(time.Hour).Format(time.RFC3339Nano)
			stamped := rig.post(version, receiptSession, legacy, http.StatusCreated)
			unresolved := rig.post(version, receiptSession, receiptBody(receiptOther, apitest.AfterMergeC1, "after-legacy", applied), http.StatusCreated)
			if unresolved.OrderOutcome != "order_unresolved" || rig.current(receiptOther) != stamped.ID {
				t.Fatalf("an earlier Apply against a server-stamped row answered %s and left current %d; want order_unresolved and row %d",
					unresolved.OrderOutcome, rig.current(receiptOther), stamped.ID)
			}
		})
	}
}

// TestAFiveFieldPostAtAPairThatHoldsAReceiptIsHistoryOnly: after the switch the legacy publisher's
// post cannot move a program whose current build an Apply receipt proves.
func TestAFiveFieldPostAtAPairThatHoldsAReceiptIsHistoryOnly(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, true)
			applied := appliedHoursAgo(6)
			proved := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "proved", applied), http.StatusCreated)

			later := apitest.DeployBody(receiptProgram, apitest.AfterMergeC2)
			later["repo"] = receiptRepo
			later["deployed_at"] = applied.Add(time.Hour).Format(time.RFC3339Nano)
			stored := rig.post(version, receiptSession, later, http.StatusCreated)
			if stored.OrderOutcome != "order_unresolved" || stored.Receipt != nil || rig.current(receiptProgram) != proved.ID {
				t.Fatalf("a later five-field post answered %+v and left current %d; want order_unresolved, no receipt and row %d",
					stored, rig.current(receiptProgram), proved.ID)
			}
			timeless := apitest.DeployBody(receiptProgram, apitest.NewHeadCommit)
			timeless["repo"] = receiptRepo
			byTheClock := rig.post(version, receiptSession, timeless, http.StatusCreated)
			if byTheClock.OrderOutcome != "order_unresolved" || rig.current(receiptProgram) != proved.ID {
				t.Fatalf("a five-field post with no time answered %s and left current %d; want order_unresolved and row %d",
					byTheClock.OrderOutcome, rig.current(receiptProgram), proved.ID)
			}
			earlier := apitest.DeployBody(receiptProgram, apitest.AfterMergeC2)
			earlier["repo"] = receiptRepo
			earlier["deployed_at"] = applied.Add(-time.Hour).Format(time.RFC3339Nano)
			rig.refusal(version, receiptSession, earlier, http.StatusConflict, apicode.DeployNotNewest)
			rows := rig.rows(receiptProgram)
			repeat := apitest.DeployBody(receiptProgram, apitest.AfterMergeC1)
			repeat["repo"] = receiptRepo
			again := rig.post(version, receiptSession, repeat, http.StatusOK)
			if again.ID != proved.ID || again.OrderOutcome != "" || rig.rows(receiptProgram) != rows ||
				rig.current(receiptProgram) != proved.ID {
				t.Fatalf("a repeat of the proved build answered %+v over %d rows, current %d; want row %d, no new row",
					again, rig.rows(receiptProgram), rig.current(receiptProgram), proved.ID)
			}

			var owed int
			if err := rig.Database.Pool.QueryRow(t.Context(),
				`select count(*) from deploys where repo = $1 and program = $2 and fanned_out_at is null`,
				receiptRepo, receiptProgram).Scan(&owed); err != nil {
				t.Fatal(err)
			}
			if owed != 1 {
				t.Fatalf("%d rows owe fan-out, want only the current one", owed)
			}
		})
	}
}

// TestOneRunsReceiptsReachEveryDestinationAndNoOtherCaller: one origin run writes a row at each
// destination it applied, the first destination's row survives a server that starts after it, and
// a caller that is not the configured recorder claims neither key.
func TestOneRunsReceiptsReachEveryDestinationAndNoOtherCaller(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, true)
			applied := appliedHoursAgo(6)
			front := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "destination", applied), http.StatusCreated)
			resumed := rig.secondServer()
			back := resumed.post(version, receiptSession, receiptBody(receiptOther, apitest.AfterMergeC1, "destination", applied), http.StatusCreated)
			if front.ID == back.ID || rig.current(receiptProgram) != front.ID || rig.current(receiptOther) != back.ID {
				t.Fatalf("one key at two destinations gave rows %d and %d; want one current row at each", front.ID, back.ID)
			}
			kept := resumed.read(version, receiptQuery(receiptProgram, "destination"))
			if len(kept) != 1 || kept[0].ID != front.ID || kept[0].Receipt == nil || kept[0].Receipt.RecordKey != "destination" {
				t.Fatalf("the server that resumed the publication read %+v at the first destination; want the row %d stored before it started",
					kept, front.ID)
			}
			stranger := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/deploys",
				receiptBody(receiptProgram, apitest.AfterMergeC1, "stranger", applied), "alice")
			if stranger.Code != http.StatusForbidden || !strings.Contains(stranger.Body.String(), apicode.DeployReceiptForbidden.Name()) {
				t.Fatalf("a caller that is not the recorder answered %d %s; want 403 %s",
					stranger.Code, stranger.Body, apicode.DeployReceiptForbidden.Name())
			}
			rig.refusal(version, "another-session", receiptBody(receiptProgram, apitest.AfterMergeC1, "other-session", applied),
				http.StatusForbidden, apicode.DeploysOnlyToken)
			rig.refusal(version, receiptSession,
				withReceiptField(receiptBody(receiptProgram, apitest.AfterMergeC1, "elsewhere", applied), "origin_repository_id", "12345"),
				http.StatusBadRequest, apicode.DeployReceiptInvalid)
			if rows := rig.rows(receiptProgram); rows != 1 {
				t.Fatalf("refused posts left %d rows at the frontend, want 1", rows)
			}
		})
	}
}

func withReceiptField(body map[string]any, name string, value any) map[string]any {
	receipt := map[string]any{}
	for key, held := range body["apply_receipt"].(map[string]any) {
		receipt[key] = held
	}
	receipt[name] = value
	body["apply_receipt"] = receipt
	return body
}

// TestTheKeyedReadFindsTheRowOfEachApplyKey is the readback the replay ledger resolves a key with:
// one row per key, the key as the server stored it, and no row where it holds none.
func TestTheKeyedReadFindsTheRowOfEachApplyKey(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, true)
			applied := appliedHoursAgo(6)
			first := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "read-one", applied), http.StatusCreated)
			second := rig.post(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC2, "read-two", applied.Add(time.Minute)), http.StatusCreated)
			for key, want := range map[string]int64{"read-one": first.ID, "read-two": second.ID} {
				read := rig.read(version, receiptQuery(receiptProgram, key))
				if len(read) != 1 || read[0].ID != want || read[0].Receipt == nil || read[0].Receipt.RecordKey != key ||
					read[0].Receipt.ArchiveDigest != receiptDigest || read[0].Receipt.Status != "" {
					t.Fatalf("the keyed read of %s answered %+v; want only row %d with its stored key", key, read, want)
				}
			}
			if read := rig.read(version, receiptQuery(receiptProgram, "never-posted")); len(read) != 0 {
				t.Fatalf("a key that holds no row answered %+v; want no row", read)
			}
			if read := rig.read(version, "&program="+receiptProgram+"&run_id=900"); read != nil {
				t.Fatal("a partial key answered rows; want 400 DEPLOY_INPUT")
			}
			current := rig.read(version, "")
			if len(current) != 1 || current[0].ID != second.ID || current[0].Receipt != nil {
				t.Fatalf("the plain current list answered %+v; want the current row alone, with no receipt", current)
			}
			if _, err := rig.Database.Pool.Exec(t.Context(),
				`update projects set default_repo = null where default_repo = $1`, receiptRepo); err != nil {
				t.Fatalf("unlink the repository from every project, the state a replay ledger reads in: %v", err)
			}
			unlinked := rig.read(version, receiptQuery(receiptProgram, "read-one"))
			if len(unlinked) != 1 || unlinked[0].ID != first.ID || unlinked[0].Receipt == nil ||
				unlinked[0].Receipt.RecordKey != "read-one" {
				t.Fatalf("with no project naming the repository the key read %+v; want row %d, the row it named before",
					unlinked, first.ID)
			}
		})
	}
}

func appliedHoursAgo(hours int) time.Time {
	return time.Now().UTC().Add(-time.Duration(hours) * time.Hour).Truncate(time.Second)
}

func receiptQuery(program, key string) string {
	return "&program=" + program + "&origin_repository_id=171972716&run_id=900&run_attempt=1&record_key=" + key
}

func (r *receiptRig) read(version, query string) []receiptDeploy {
	r.t.Helper()
	path := "/api/" + version + "/deploys?repo=example-org%2Fdeployment" + query
	response := apitest.DispatchRequest(r.t, r.Handler, http.MethodGet, path, nil, "alice")
	if response.Code == http.StatusBadRequest && strings.Contains(response.Body.String(), apicode.DeployInput.Name()) {
		return nil
	}
	if response.Code != http.StatusOK {
		r.t.Fatalf("%s: HTTP %d %s", path, response.Code, response.Body)
	}
	if version == "v1" {
		return apitest.DecodeBody[struct {
			Deploys []receiptDeploy `json:"deploys"`
		}](r.t, response).Deploys
	}
	return apitest.DecodeBody[struct {
		Items []receiptDeploy `json:"items"`
	}](r.t, response).Items
}

// TestAnExactLegacyRowIsAdoptedOnceAndNoOther: during the drain a receipt claims the row the
// legacy publisher wrote for that same Apply, and the server refuses every weaker claim.
func TestAnExactLegacyRowIsAdoptedOnceAndNoOther(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, true)
			applied := appliedHoursAgo(6)
			legacy := apitest.DeployBody(receiptProgram, apitest.AfterMergeC1)
			legacy["repo"] = receiptRepo
			legacy["deployed_at"] = applied.Format(time.RFC3339Nano)
			legacy["url"] = receiptApplyURL + "adopt"
			stamped := rig.post(version, receiptSession, legacy, http.StatusCreated)

			adopting := func(key string) map[string]any {
				body := receiptBody(receiptProgram, apitest.AfterMergeC1, key, applied)
				body["url"] = receiptApplyURL + "adopt"
				return withReceiptField(body, "adopts", strconv.FormatInt(stamped.ID, 10))
			}
			adopted := rig.post(version, receiptSession, adopting("adopt-one"), http.StatusOK)
			if adopted.ID != stamped.ID || adopted.Receipt == nil || adopted.Receipt.Status != "already_stored" ||
				adopted.OrderOutcome != "current" || rig.rows(receiptProgram) != 1 {
				t.Fatalf("the adoption answered %+v over %d rows; want row %d already_stored, current, with no second row",
					adopted, rig.rows(receiptProgram), stamped.ID)
			}
			rig.refusal(version, receiptSession, adopting("adopt-two"), http.StatusBadRequest, apicode.DeployReceiptInvalid)

			other := apitest.DeployBody(receiptOther, apitest.AfterMergeC1)
			other["repo"] = receiptRepo
			other["deployed_at"] = applied.Format(time.RFC3339Nano)
			other["url"] = receiptApplyURL + "other"
			elsewhere := rig.post(version, receiptSession, other, http.StatusCreated)
			wrongURL := receiptBody(receiptOther, apitest.AfterMergeC1, "adopt-three", applied)
			rig.refusal(version, receiptSession, withReceiptField(wrongURL, "adopts", strconv.FormatInt(elsewhere.ID, 10)),
				http.StatusBadRequest, apicode.DeployReceiptInvalid)
			if rig.rows(receiptOther) != 1 {
				t.Fatalf("a refused adoption left %d rows at the other program, want 1", rig.rows(receiptOther))
			}
		})
	}
}

// TestAnAdoptionOutsideItsPairAnswersAsAMissingDeploy: adopts tells a recorder nothing about rows
// outside the repository and program it posts for. The id of another repository's row, and of
// another program's row that a receipt names, answers byte for byte as an id that names no row.
func TestAnAdoptionOutsideItsPairAnswersAsAMissingDeploy(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, true)
			applied := appliedHoursAgo(6)
			claimed := rig.post(version, receiptSession, receiptBody(receiptOther, apitest.AfterMergeC1, "claimed", applied), http.StatusCreated)
			var foreign, missing int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `insert into deploys
				(repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
				select 'example-org/elsewhere', $2, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at
				from deploys where id = $1 returning id`, claimed.ID, receiptProgram).Scan(&foreign); err != nil {
				t.Fatalf("copy the claimed row into another repository: %v", err)
			}
			if err := rig.Database.Pool.QueryRow(t.Context(), `select max(id) + 1000 from deploys`).Scan(&missing); err != nil {
				t.Fatal(err)
			}
			answer := func(id int64) string {
				body := receiptBody(receiptProgram, apitest.AfterMergeC1, "adopt", applied)
				body["url"] = receiptApplyURL + "claimed"
				response := rig.Serve(rig.caller.Presenting(t, http.MethodPost, "/api/"+version+"/deploys", receiptSession,
					withReceiptField(body, "adopts", strconv.FormatInt(id, 10))))
				return strconv.Itoa(response.Code) + " " + response.Header().Get("Content-Type") + " " + response.Body.String()
			}
			want := answer(missing)
			if !strings.Contains(want, apicode.DeployReceiptInvalid.Name()) || !strings.Contains(want, "deploy "+strconv.FormatInt(missing, 10)+" ") {
				t.Fatalf("an id that names no row answered %s; want %s naming deploy %d", want, apicode.DeployReceiptInvalid.Name(), missing)
			}
			for name, id := range map[string]int64{"another repository's row": foreign, "another program's row a receipt names": claimed.ID} {
				got := strings.ReplaceAll(answer(id), "deploy "+strconv.FormatInt(id, 10)+" ", "deploy "+strconv.FormatInt(missing, 10)+" ")
				if got != want {
					t.Errorf("adopting %s, deploy %d, answered (its id shown as %d)\n%s\nwant the answer of an id that names no row\n%s",
						name, id, missing, got, want)
				}
			}
			if rows := rig.rows(receiptProgram); rows != 0 {
				t.Fatalf("refused adoptions left %d rows at the frontend, want none", rows)
			}
		})
	}
}

// TestBeforeTheSwitchTheBuildAnswersAsTheOneBeforeIt: the merged build is inert until an operator
// throws the switch. A receipt is refused, and a five-field post is recorded and read exactly as
// the release before this one records and reads it.
func TestBeforeTheSwitchTheBuildAnswersAsTheOneBeforeIt(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRig(t, false)
			applied := appliedHoursAgo(6)
			rig.refusal(version, receiptSession, receiptBody(receiptProgram, apitest.AfterMergeC1, "too-early", applied),
				http.StatusConflict, apicode.DeployReceiptsNotAdmitted)
			if rows := rig.rows(receiptProgram); rows != 0 {
				t.Fatalf("a refused receipt left %d rows, want none", rows)
			}
			body := apitest.DeployBody(receiptProgram, apitest.AfterMergeC1)
			body["repo"] = receiptRepo
			body["deployed_at"] = applied.Format(time.RFC3339Nano)
			first := rig.post(version, receiptSession, body, http.StatusCreated)
			if first.OrderOutcome != "" || first.Receipt != nil {
				t.Fatalf("an ordinary post answered %+v; want main's shape, with no receipt and no order outcome", first)
			}
			later := apitest.DeployBody(receiptProgram, apitest.AfterMergeC2)
			later["repo"] = receiptRepo
			later["deployed_at"] = applied.Add(time.Hour).Format(time.RFC3339Nano)
			second := rig.post(version, receiptSession, later, http.StatusCreated)
			read := rig.read(version, "")
			if len(read) != 1 || read[0].ID != second.ID {
				t.Fatalf("the current list answered %+v; want the newest row %d", read, second.ID)
			}
			earlier := apitest.DeployBody(receiptProgram, apitest.AfterMergeC1)
			earlier["repo"] = receiptRepo
			earlier["deployed_at"] = applied.Add(-time.Hour).Format(time.RFC3339Nano)
			rig.refusal(version, receiptSession, earlier, http.StatusConflict, apicode.DeployNotNewest)
		})
	}
}
