package pendingcap

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// These are the four actual background statement texts from endLapsedBatch,
// endCarriedBatch, EndPendingRequests(RequestsPastDeadline), and ServingClock.Beat.
// They are classifier fixtures, never a second implementation of those writers.
var backgroundStatementFixtures = []string{
	`select id, kind, runtime_id, slot, lease_expires_at from enrollments
		where revoked_at is null and lease_expires_at <= now() and not enrollment_lease_live(lease_expires_at)
		order by lease_expires_at limit $1 for update skip locked`,
	`select id, kind, runtime_id, slot, coalesce(session_id,''), dormant_since from enrollments
		where dormant_since is not null and dormant_since <= now() - make_interval(secs => $1)
		order by dormant_since limit $2 for update skip locked`,
	`with ended as (
	update requests set state=$2::text, decided_at=coalesce($3::timestamptz, now()), decided_by=$4::text, decision_detail=$5::text
	where state='pending' and pending_expires_at < $1
	returning id, enrollment_id, record_id
), audited as (
	insert into audit (kind, enrollment_id, request_id, actor, detail)
	select 'request.' || $2::text, enrollment_id, id, $6::text, coalesce($7::jsonb, '{}'::jsonb) from ended
), recorded as (
	insert into credential_request_events (record_id, event, actor, detail)
	select record_id, $2::text, $6::text, $5::text from ended where record_id is not null
)
select id, enrollment_id, record_id from ended`,
	`select set_config('lock_timeout', $1, true), set_config('statement_timeout', $1, true),
		set_config('idle_in_transaction_session_timeout', $1, true)`,
}

func requirePassingJudgments(t *testing.T, r report) {
	t.Helper()
	if len(r.Judgments) == 0 {
		t.Fatal("missing judgments")
	}
	for _, j := range r.Judgments {
		if j.Status != "PASS" {
			t.Fatalf("unexpected judgment: %+v", j)
		}
	}
}

func TestPendingCapEvidenceBackgroundSideEffectsAreNotReplayed(t *testing.T) {
	executions := []pgrelay.Execution{
		txControlExec("begin isolation level repeatable read read only"),
		selectorExec(true),
		txControlExec("commit"),
	}
	for _, sql := range backgroundStatementFixtures {
		executions = append(executions, pgrelay.Execution{
			SQL: sql, Transaction: 2,
			Results: []pgrelay.Result{{Tag: "SELECT 0"}},
		})
	}
	c := makeSealedCapture(1, executions...)
	r, pageTxs, err := inspect(c, 1, false, pgtype.NewMap())
	if err != nil {
		t.Fatal(err)
	}
	requirePassingJudgments(t, r)
	for _, e := range c.Executions[3:] {
		replay, err := shouldReplay(e, pageTxs)
		if err != nil || replay || !slices.Contains(r.Background, e.ID) {
			t.Fatalf("background execution %d: replay=%v err=%v background=%v", e.ID, replay, err, r.Background)
		}
	}
	for _, sql := range []string{
		"select * from enrollments for no key update",
		"select * from enrollments for share",
		"select * from enrollments for key share",
		"with x as (delete from enrollments returning id) select * from x",
		"with x as (insert into audit(kind) values('fixture') returning id) select * from x",
		"merge into audit using audit source on false when matched then delete",
		"select pg_notify('fixture','fixture')", "select nextval('fixture')", "select setval('fixture',1)",
		"select pg_advisory_xact_lock(1)", "select pg_try_advisory_lock(1)", "select pg_sleep(1)",
	} {
		if sideEffectFreeSQL(sql) {
			t.Fatalf("side-effect statement accepted for replay: %s", sql)
		}
	}
}

func TestPendingCapEvidenceForbiddenReadKeepsItsFailWithoutReplay(t *testing.T) {
	for name, sql := range map[string]string{
		"locking":        "select cr.id from credential_requests cr for update",
		"unordered_read": "select cr.id from credential_requests cr order by cr.created_at desc",
	} {
		t.Run(name, func(t *testing.T) {
			forbidden := pgrelay.Execution{
				SQL: sql, Transaction: 2,
				Results: []pgrelay.Result{{Tag: "SELECT 0"}},
			}
			c := makeSealedCapture(1,
				txControlExec("begin isolation level repeatable read read only"), selectorExec(true), txControlExec("commit"), forbidden)
			r, pageTxs, err := inspect(c, 1, false, pgtype.NewMap())
			if err != nil || anyUnknown(r) || !hasJudgment(r, "no-forbidden-read", "FAIL") {
				t.Fatalf("forbidden judgment lost: err=%v judgments=%+v", err, r.Judgments)
			}
			replay, err := shouldReplay(c.Executions[3], pageTxs)
			if err != nil || replay {
				t.Fatalf("forbidden read scheduled for replay: replay=%v err=%v", replay, err)
			}
		})
	}
}

func TestPendingCapEvidenceReplayErrorRetainsStructuralFail(t *testing.T) {
	// A synthetic sealed ledger can establish the structural comparison even
	// when its SQL subsequently fails on the direct replay connection.
	c := makeSealedCapture(1, txControlExec("begin isolation level repeatable read read only"),
		selectorExec(true), selectorExec(true), txControlExec("commit"))
	r := replay(t, t.Context(), storetest.DatabaseURL(t), c, 1, false)
	if !anyUnknown(r) || !hasJudgment(r, "one-selection", "FAIL") {
		t.Fatalf("replay error replaced earlier FAIL: %+v", r.Judgments)
	}
}

func nonceFixture(sql string) pgrelay.Execution {
	return pgrelay.Execution{SQL: sql, Simple: true, Results: []pgrelay.Result{{
		Fields: []pgrelay.Field{{Name: "nonce", OID: 25}},
		Rows:   [][][]byte{{[]byte("nonce")}}, Tag: "SELECT 1",
	}}}
}

func captureWithWindowBackground() pgrelay.Capture {
	c := makeSealedCapture(1, nonceFixture("select 'safety_begin'"),
		txControlExec("begin isolation level repeatable read read only"), selectorExec(true), txControlExec("commit"),
		nonceFixture("select 'safety_end'"), pgrelay.Execution{
			SQL: "select id from enrollments for update skip locked", Transaction: 2,
			Results: []pgrelay.Result{{Tag: "SELECT 0"}},
		})
	for i := range c.Frames {
		c.Frames[i].Seq *= 10
	}
	for i := range c.Executions {
		e := &c.Executions[i]
		e.ID *= 10
		e.Start *= 10
		e.End *= 10
		e.Ready *= 10
		switch i {
		case 0:
			e.Connection, e.PID, e.Status = 3, 103, 'I'
		case 4:
			e.Connection, e.PID, e.Status = 4, 104, 'I'
		case 5:
			e.Connection, e.PID = 2, 102
		}
		for j := range c.Frames {
			if c.Frames[j].Seq == e.Start || c.Frames[j].Seq == e.End || c.Frames[j].Seq == e.Ready {
				c.Frames[j].Connection = e.Connection
				c.Frames[j].PID = e.PID
			}
		}
		e.Seal = e.EvidenceSeal()
	}
	c.Through *= 10
	return c
}

func moveExecution(c *pgrelay.Capture, index int, start, end, ready uint64) {
	e := &c.Executions[index]
	oldStart, oldEnd, oldReady := e.Start, e.End, e.Ready
	frames := c.Frames[:0]
	for _, frame := range c.Frames {
		switch frame.Seq {
		case oldStart:
			frame.Seq = start
		case oldEnd:
			frame.Seq = end
		case oldReady:
			frame.Seq = ready
		}
		if frame.Seq != 0 {
			frames = append(frames, frame)
		}
	}
	c.Frames = frames
	sort.Slice(c.Frames, func(i, j int) bool { return c.Frames[i].Seq < c.Frames[j].Seq })
	e.ID, e.Start, e.End, e.Ready = start, start, end, ready
	e.Seal = e.EvidenceSeal()
	c.Through = max(c.Through, ready, end, start)
}

func TestPendingCapEvidenceBackgroundBoundaryAndErrorAreDemoted(t *testing.T) {
	for _, which := range []string{"straddling-end", "straddling-start", "errored", "closed-before-window"} {
		t.Run(which, func(t *testing.T) {
			c := captureWithWindowBackground()
			switch which {
			case "straddling-end":
				moveExecution(&c, 5, 125, 170, 180)
				c.Issues = []pgrelay.CaptureIssue{{Seq: 126, Connection: 2, Reason: "operation incomplete at snapshot"}}
			case "straddling-start":
				moveExecution(&c, 5, 1, 35, 36)
				c.Issues = []pgrelay.CaptureIssue{{Seq: 5, Connection: 2, Reason: "background operation overlapped the begin nonce"}}
			case "errored":
				moveExecution(&c, 5, 125, 127, 129)
				c.Executions[5].ErrorCode = "57014"
				c.Executions[5].Seal = c.Executions[5].EvidenceSeal()
				for i := range c.Frames {
					if c.Frames[i].Seq == 127 {
						c.Frames[i].Kind = 'E'
					}
				}
				c.Issues = []pgrelay.CaptureIssue{{Seq: 128, Connection: 2, Reason: "background operation failed"}}
			case "closed-before-window":
				moveExecution(&c, 5, 1, 0, 0)
				c.ClosedConnections = []pgrelay.ConnectionEnd{{Connection: 2, Seq: 5}}
			}
			window, err := c.Window("select 'safety_begin'", "select 'safety_end'")
			if err != nil {
				t.Fatal(err)
			}
			r, _, err := inspect(window, 1, false, pgtype.NewMap())
			if err != nil {
				t.Fatal(err)
			}
			requirePassingJudgments(t, r)
			if which == "closed-before-window" {
				if len(window.Executions) != 3 || len(r.Background) != 0 {
					t.Fatalf("closed old execution poisoned next window: %+v", r.Background)
				}
			} else if len(r.Background) != 1 || r.Background[0] != c.Executions[5].ID || r.complete[c.Executions[5].ID] {
				t.Fatalf("background execution was lost or made replayable: %+v", r.Background)
			}
			if len(window.Issues) != len(c.Issues) {
				t.Fatal("background ledger issue was discarded")
			}
		})
	}
}

func TestPendingCapEvidenceRequiredBoundaryCrossingIsUnknown(t *testing.T) {
	for _, sql := range []string{
		"select ready from pending_membership_generations", "select record_id from pending_memberships",
		"select record_id from pending_membership_entries",
		"select count(*) from credential_requests",
	} {
		t.Run(sql, func(t *testing.T) {
			c := captureWithWindowBackground()
			c.Executions[5].SQL = sql
			moveExecution(&c, 5, 125, 170, 180)
			window, err := c.Window("select 'safety_begin'", "select 'safety_end'")
			if err != nil {
				t.Fatal(err)
			}
			r, _, err := inspect(window, 1, false, pgtype.NewMap())
			if err == nil || !anyUnknown(r) {
				t.Fatalf("required crossing accepted: err=%v judgments=%+v", err, r.Judgments)
			}
		})
	}
	t.Run("page-selector", func(t *testing.T) {
		c := captureWithWindowBackground()
		moveExecution(&c, 2, 70, 80, 181)
		window, err := c.Window("select 'safety_begin'", "select 'safety_end'")
		if err != nil {
			t.Fatal(err)
		}
		r, _, err := inspect(window, 1, false, pgtype.NewMap())
		if err == nil || !anyUnknown(r) {
			t.Fatalf("straddling page accepted: err=%v judgments=%+v", err, r.Judgments)
		}
	})
}

func TestPendingCapEvidenceResponsePersistenceIsRedacted(t *testing.T) {
	body := []byte(`{"pending":[{"record_id":"row-1","approve_url":"https://approval.example/secret","identifiers":["private-name"],"reason":"private-reason"}],"next_after":"private-cursor","total":1,"limit":100,"offset":0}`)
	r := report{Version: 1}
	r.recordResponse(200, body)
	encoded, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-name", "private-reason", "private-cursor", "approval.example"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("raw pending payload persisted: %s", encoded)
		}
	}
	digest := sha256.Sum256(body)
	var redacted struct {
		Pending []struct {
			RecordID string `json:"record_id"`
		} `json:"pending"`
		NextAfter            string `json:"next_after"`
		Total, Limit, Offset int
	}
	if err := json.Unmarshal(r.Response, &redacted); err != nil {
		t.Fatal(err)
	}
	if r.ResponseSHA256 != hex.EncodeToString(digest[:]) || len(redacted.Pending) != 1 ||
		redacted.Pending[0].RecordID != "row-1" || redacted.NextAfter != "<continuation>" ||
		redacted.Total != 1 || redacted.Limit != 100 || redacted.Offset != 0 {
		t.Fatalf("incorrect response identity or redaction: hash=%s body=%s", r.ResponseSHA256, r.Response)
	}
}
