package holdrecord_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/natsgrant"
)

const today signedrecord.Set = ""

type setOfStop struct {
	set    signedrecord.Set
	route  string
	tables []string
}

var (
	todaysStop = setOfStop{today, "/v1/nats-hold", []string{"nats_hold", "nats_hold_log", "nats_hold_records", "nats_hold_record_deletes"}}
	nativeStop = setOfStop{signedrecord.Native, "/v1/nats-hold/native",
		[]string{"nats_hold_native", "nats_hold_native_log", "nats_hold_native_records", "nats_hold_native_record_deletes"}}
)

func (s setOfStop) String() string {
	if s.set == today {
		return "today's servers"
	}
	return "the new servers"
}

func (s setOfStop) client(t *testing.T, r rig) *holdrecord.Client {
	t.Helper()
	cfg := r.Config()
	cfg.Set = s.set
	client, err := holdrecord.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func (s setOfStop) contents(t *testing.T, r rig) map[string]string {
	t.Helper()
	contents := map[string]string{}
	for _, table := range s.tables {
		var rows string
		if err := r.Pool.QueryRow(t.Context(), `select coalesce(string_agg(stored::text, E'\n' order by stored::text), '') from `+table+` stored`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		contents[table] = rows
	}
	return contents
}

func (s setOfStop) requireUnchanged(t *testing.T, r rig, before map[string]string) {
	t.Helper()
	for table, rows := range s.contents(t, r) {
		if rows != before[table] {
			t.Errorf("%s changed:\n%s\nand it was\n%s", table, rows, before[table])
		}
	}
}

func bootstrap(t *testing.T, c *holdrecord.Client) {
	t.Helper()
	if err := c.Bootstrap(t.Context()); err != nil {
		t.Fatalf("write the first row: %v", err)
	}
}

func (s setOfStop) loseRow(t *testing.T, r rig) {
	t.Helper()
	if _, err := r.Pool.Exec(t.Context(), `delete from `+s.tables[0]); err != nil {
		t.Fatal(err)
	}
}

func putCohort(t *testing.T, c *holdrecord.Client, holdID string) {
	t.Helper()
	if _, err := c.PutRecord(t.Context(), holdID, "cohort", "programs", 0, json.RawMessage(`{"programs":["example"]}`)); err != nil {
		t.Fatalf("write the cohort of hold %s: %v", holdID, err)
	}
}

func TestAWholeStopOfEachSet(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ stops, other setOfStop }{{todaysStop, nativeStop}, {nativeStop, todaysStop}} {
		t.Run(row.stops.String(), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := newRig(t)
			other := row.other.client(t, r)
			bootstrap(t, other)
			hold(t, other, "h-other", holdrecord.WorkflowBucketsCreate, nil)
			putCohort(t, other, "h-other")
			before := row.other.contents(t, r)

			c := row.stops.client(t, r)
			bootstrap(t, c)
			const holdID = "h-whole"
			held := hold(t, c, holdID, holdrecord.WorkflowBucketsCreate, nil)
			row.stops.loseRow(t, r)
			c = row.stops.client(t, r)
			var mismatch *holdrecord.RestoreGenError
			if err := c.Bootstrap(ctx); !errors.As(err, &mismatch) || mismatch.RestoreGen != held.Gen+1 {
				t.Fatalf("the first row's write after the row was lost answered %v, want the gen %d to restore at", err, held.Gen+1)
			}
			var refusal *holdrecord.RouteError
			if got, err := c.RestoreRow(ctx, mismatch.RestoreGen, natsgrant.OperatorPhaseReleased, holdID, "released mid-hold"); !errors.As(err, &refusal) || refusal.Code != "bad_transition" {
				t.Fatalf("a released row restored under the journal of a running stop = %+v, %v; want 400 bad_transition", got, err)
			}
			restored, err := c.RestoreRow(ctx, mismatch.RestoreGen, natsgrant.OperatorPhaseHeld, holdID, "the row was lost")
			if err != nil || restored.Phase != natsgrant.OperatorPhaseHeld {
				t.Fatalf("restore the held row = %+v, %v", restored, err)
			}
			release(t, c, holdID)

			current, aborted := lastRow(t, c), "h-aborted"
			prepared, err := c.MoveRow(ctx, current.Gen, natsgrant.OperatorPhasePrepare, aborted, "prepare")
			if err != nil {
				t.Fatal(err)
			}
			putCohort(t, c, aborted)
			if err := c.DeleteCohort(ctx, aborted); err != nil {
				t.Fatalf("delete the cohort of a stop that is given up: %v", err)
			}
			if left, err := c.Records(ctx, aborted, "cohort"); err != nil || len(left) != 0 {
				t.Fatalf("the cohorts after their delete = %v, %v; want none", left, err)
			}
			if _, err := c.MoveRow(ctx, prepared.Gen, natsgrant.OperatorPhaseReleased, aborted, "given up"); err != nil {
				t.Fatal(err)
			}

			row.other.requireUnchanged(t, r, before)
			if got := lastRow(t, other); got.Phase != natsgrant.OperatorPhaseHeld || got.HoldID != "h-other" {
				t.Errorf("the other set's row is %+v after a whole stop of %s, want its own held one", got, row.stops)
			}
			if cohorts, err := other.Records(ctx, "h-other", "cohort"); err != nil || len(cohorts) != 1 {
				t.Errorf("the other set's cohorts are %v, %v after a whole stop of %s, want its one", cohorts, err, row.stops)
			}
			release(t, other, "h-other")
		})
	}
}

func lastRow(t *testing.T, c *holdrecord.Client) holdrecord.Row {
	t.Helper()
	current, err := c.Row(t.Context())
	if err != nil {
		t.Fatalf("read the row: %v", err)
	}
	return current
}

func (r rig) send(t *testing.T, method, route string, query url.Values, body map[string]any) (int, string) {
	t.Helper()
	sent, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, r.URL+route+"?"+query.Encode(), bytes.NewReader(sent))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+holdrecordtest.OperatorToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var refusal struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&refusal)
	return resp.StatusCode, refusal.Error
}

func TestARecordOfOneSetIsNoneOfTheOther(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ signed, sent setOfStop }{{todaysStop, nativeStop}, {nativeStop, todaysStop}} {
		t.Run("signed for "+row.signed.String(), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			c := row.sent.client(t, r)
			bootstrap(t, c)
			const holdID = "h-prepared"
			if _, err := c.MoveRow(t.Context(), 1, natsgrant.OperatorPhasePrepare, holdID, "prepare"); err != nil {
				t.Fatal(err)
			}
			putCohort(t, c, holdID)
			value, signedAt := json.RawMessage(`{"programs":["another"]}`), time.Now().UTC().Truncate(time.Microsecond)
			sign := func(lines []string) string {
				sig, err := signedrecord.Sign(r.SigningKey, lines)
				if err != nil {
					t.Fatal(err)
				}
				return sig
			}
			for _, set := range []setOfStop{row.signed, row.sent} {
				for name, write := range map[string]func() (int, string){
					"1 a record": func() (int, string) {
						return r.send(t, http.MethodPut, row.sent.route+"/records", nil, map[string]any{"hold_id": holdID, "kind": "cohort", "key": "other", "value": value,
							"expected_gen": 0, "sig": sign(set.set.Record(holdID, "cohort", "other", 1, value))})
					},
					"2 a delete": func() (int, string) {
						return r.send(t, http.MethodDelete, row.sent.route+"/records", url.Values{"hold_id": {holdID}, "kind": {"cohort"}, "key": {"programs"}, "gen": {"1"},
							"sig": {sign(set.set.RecordDelete(holdID, "cohort", "programs", 1))}}, nil)
					},
					"3 a move": func() (int, string) {
						return r.send(t, http.MethodPut, row.sent.route, nil, map[string]any{"expected_gen": 2, "phase": "released", "hold_id": holdID, "reason": "r",
							"signed_at": signedAt.Format(time.RFC3339Nano), "sig": sign(set.set.HoldRow(3, "released", holdID, signedAt))})
					},
				} {
					if set.set == row.sent.set && !strings.HasPrefix(name, "1") {
						continue
					}
					status, code := write()
					if refused := status == http.StatusBadRequest && code == "bad_signature"; refused != (set.set != row.sent.set) {
						t.Errorf("%s that is signed for %s = %d %s at the routes of %s", name[2:], set, status, code, row.sent)
					}
				}
			}

			if _, err := r.Pool.Exec(t.Context(), `insert into `+row.signed.tables[0]+` select * from `+row.sent.tables[0]); err != nil {
				t.Fatal(err)
			}
			if got, err := row.signed.client(t, r).Row(t.Context()); !errors.Is(err, holdrecord.ErrUnknown) {
				t.Errorf("a row of %s that was copied to the table of %s reads as %+v, %v; want unknown", row.sent, row.signed, got, err)
			}
			for _, set := range []setOfStop{row.signed, row.sent} {
				store := natshold.Store{Pool: r.Pool, Schema: schemaOf(t, r), Set: set.set}
				phase, known := natscallout.NewHoldView(store.Read, []ed25519.PublicKey{r.VerifyKey}, nil, nil).On(set.set).State(t.Context())
				if known != (set.set == row.sent.set) {
					t.Errorf("the auth service at %s reads the row as %q, known %t", set, phase, known)
				}
			}
		})
	}
}

func schemaOf(t *testing.T, r rig) string {
	t.Helper()
	var schema string
	if err := r.Pool.QueryRow(t.Context(), `select current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

// TestAnOlderBrokerStopsNoWrongSet asks a broker of before these routes, which answers each path that
// it does not know with 404.
func TestAnOlderBrokerStopsNoWrongSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRig(t)
	todays := todaysStop.client(t, r)
	bootstrap(t, todays)
	const holdID = "h-todays"
	held := hold(t, todays, holdID, holdrecord.WorkflowBucketsCreate, nil)
	putCohort(t, todays, holdID)
	before := todaysStop.contents(t, r)
	r.Intercept(func(w http.ResponseWriter, req *http.Request) bool {
		unknown := strings.HasPrefix(req.URL.Path, nativeStop.route)
		if unknown {
			http.NotFound(w, req)
		}
		return unknown
	})
	c := nativeStop.client(t, r)
	for name, call := range map[string]func() error{
		"Row":       func() error { _, err := c.Row(ctx); return err },
		"Bootstrap": func() error { return c.Bootstrap(ctx) },
		"MoveRow": func() error {
			_, err := c.MoveRow(ctx, held.Gen, natsgrant.OperatorPhaseReleased, holdID, "r")
			return err
		},
		"RestoreRow": func() error {
			_, err := c.RestoreRow(ctx, held.Gen+1, natsgrant.OperatorPhaseReleased, holdID, "r")
			return err
		},
		"Records": func() error { _, err := c.Records(ctx, "h-none", "cohort"); return err },
		"PutRecord": func() error {
			_, err := c.PutRecord(ctx, holdID, "cohort", "other", 0, json.RawMessage(`{}`))
			return err
		},
		"DeleteCohort": func() error { return c.DeleteCohort(ctx, "h-none") },
		"Cutovers":     func() error { _, err := c.Cutovers(ctx); return err },
		"PutCutover":   func() error { _, err := c.PutCutover(ctx, "session", "done", holdID); return err },
	} {
		if err := call(); err == nil {
			t.Errorf("%s of the new servers' stop ends without an error at a broker that does not know it", name)
		}
	}
	todaysStop.requireUnchanged(t, r, before)
}

func TestAClientNamesASetThatHasAStop(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	cfg := r.Config()
	cfg.Set = "nativ"
	if _, err := holdrecord.New(cfg); err == nil {
		t.Fatal("a client of a set that has no stop was made")
	}
}
