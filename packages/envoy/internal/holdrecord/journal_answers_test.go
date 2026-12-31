package holdrecord_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	canary   = "RECORD_VALUE_CANARY"
	overflow = "1844674407370955161600123456789"
)

func answer(status int, body string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return true
	}
}

func recordsRead(req *http.Request) bool {
	return req.Method == http.MethodGet && req.URL.Path == "/v1/nats-hold/records"
}

func rowRead(req *http.Request) bool {
	return req.Method == http.MethodGet && req.URL.Path == "/v1/nats-hold"
}

func TestHoldJournalAnswerErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a refusal names its method, route, status and a known code, and quotes nothing of its body", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		for _, x := range []struct {
			name   string
			status int
			body   string
			code   string
		}{
			{"a body holding a record value", http.StatusInternalServerError, `{"records":[{"value":"` + canary + `"}]}`, ""},
			{"a body that is not JSON", http.StatusBadGateway, canary, ""},
			{"a hold refusal coded with a code the client does not know", http.StatusConflict, `{"error":"` + canary + `","message":"x"}`, ""},
			{"a broker error coded with a code the client does not know", http.StatusServiceUnavailable, `{"code":"` + canary + `","error":"x"}`, ""},
			{"a hold refusal whose message holds a record value", http.StatusConflict, `{"error":"gen_mismatch","message":"` + canary + `"}`, "gen_mismatch"},
			{"a broker error whose text holds a record value", http.StatusServiceUnavailable, `{"code":"DATABASE_UNAVAILABLE","error":"` + canary + `"}`, "DATABASE_UNAVAILABLE"},
		} {
			r.once(recordsRead, answer(x.status, x.body))
			_, err := c.Records(ctx, "h-answers", "done")
			if err == nil {
				t.Fatalf("%s: Records answered no error", x.name)
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("%s: the error quotes the body: %v", x.name, err)
			}
			if want := "GET /v1/nats-hold/records answered " + strconv.Itoa(x.status); !strings.Contains(err.Error(), want) {
				t.Errorf("%s: the error %q does not name %q", x.name, err, want)
			}
			var route *holdrecord.RouteError
			switch coded := errors.As(err, &route); {
			case x.code == "" && (coded || !strings.Contains(err.Error(), "an unrecognized body")):
				t.Errorf("%s: answered %v, want a plain error naming an unrecognized body", x.name, err)
			case x.code != "" && (!coded || route.Code != x.code || route.Status != x.status):
				t.Errorf("%s: answered %v, want a RouteError %d %s", x.name, err, x.status, x.code)
			}
		}
	})

	t.Run("the broker's answer through an unreadable key set is issuer_unavailable carrying its Retry-After", func(t *testing.T) {
		hold := unreadablekeysettest.Read(t).HoldRoute
		var body struct{ Message string }
		if err := json.Unmarshal(hold.Body, &body); err != nil || body.Message == "" {
			t.Fatalf("the captured hold answer %s carries no message (%v)", hold.Body, err)
		}
		r := newRig(t)
		c := r.client(t)
		r.once(rowRead, func(w http.ResponseWriter, _ *http.Request) bool {
			hold.Write(w)
			return true
		})
		_, err := c.Row(ctx)
		var route *holdrecord.RouteError
		if !errors.As(err, &route) || route.Status != http.StatusServiceUnavailable || route.Code != "issuer_unavailable" || route.RetryAfter != 5*time.Second {
			t.Fatalf("Row through %s answered %v (%+v), want a RouteError 503 issuer_unavailable with RetryAfter 5s", hold.Request, err, route)
		}
		if route.Message != body.Message || strings.Contains(err.Error(), body.Message) {
			t.Errorf("the RouteError's Message is %q and its text %q; want the broker's message %q kept in Message and out of the text", route.Message, err, body.Message)
		}
		if want := "GET /v1/nats-hold answered 503 issuer_unavailable"; !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not name %q", err, want)
		}
	})

	t.Run("an answer that does not decode names its field and class, and quotes neither its number nor its text", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		r.once(recordsRead, answer(http.StatusOK, `{"records":[{"key":"hold","value":{},"gen":`+overflow+`,"sig":"x"}]}`))
		_, err := c.Records(ctx, "h-answers", "done")
		if err == nil || strings.Contains(err.Error(), overflow) || !strings.Contains(err.Error(), "its field records.0.gen does not fit uint64 (a type error)") {
			t.Errorf("a list whose gen overflows answered %v, want an error naming records.0.gen and a type error, without the number", err)
		}
		r.once(recordsRead, answer(http.StatusOK, canary))
		_, err = c.Records(ctx, "h-answers", "done")
		if err == nil || strings.Contains(err.Error(), canary) || !strings.Contains(err.Error(), "(a syntax error)") {
			t.Errorf("a list that is not JSON answered %v, want an error naming a syntax error, without the body", err)
		}
		r.once(rowRead, answer(http.StatusOK, `{"gen":1,"phase":"held","hold_id":"h-answers","signed_at":"`+canary+`","sig":"x"}`))
		_, err = c.Row(ctx)
		if !errors.Is(err, holdrecord.ErrUnknown) || strings.Contains(err.Error(), canary) || !strings.Contains(err.Error(), "signed_at") {
			t.Errorf("a row whose signed_at is not a time answered %v, want ErrUnknown naming signed_at, without its value", err)
		}
	})

	t.Run("a signed journal whose hold_gen overflows does not decode, and no error quotes the number", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		hold(t, c, "h-overflow", holdrecord.WorkflowCutover, nil)
		_, gen := journal(t, c, "h-overflow")
		value := json.RawMessage(`{"workflow":"cutover","ops":[],"complete":false,"hold_gen":` + overflow + `}`)
		if _, err := c.PutRecord(ctx, "h-overflow", "done", "hold", gen, value); err != nil {
			t.Fatal(err)
		}
		const want = "hold h-overflow's done record does not decode: its field hold_gen does not fit uint64 (a type error)"
		_, _, err := c.Journal(ctx, "h-overflow")
		if err == nil || strings.Contains(err.Error(), overflow) || !strings.Contains(err.Error(), want) {
			t.Errorf("Journal answered %v, want an error naming %q, without the number", err, want)
		}
		_, err = c.Admit(ctx, "h-overflow", cmd("create-bucket"), nil)
		if err == nil || strings.Contains(err.Error(), overflow) || !strings.Contains(err.Error(), want) {
			t.Errorf("Admit answered %v, want an error naming %q, without the number", err, want)
		}
	})

	t.Run("a DELETE that fails in transport answers an error with neither its URL nor its signature", func(t *testing.T) {
		r := newRig(t)
		c := r.client(t)
		const holdID = "h-delete-url"
		current := row(t, c)
		if _, err := c.MoveRow(ctx, current.Gen, natsgrant.OperatorPhasePrepare, holdID, "prepare"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.PutRecord(ctx, holdID, "cohort", "cohort", 0, json.RawMessage(`{"raised":["a"]}`)); err != nil {
			t.Fatal(err)
		}
		cfg := r.Config()
		cfg.HTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodDelete {
				return nil, errors.New("connection reset by peer")
			}
			return http.DefaultTransport.RoundTrip(req)
		})}
		failing, err := holdrecord.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		err = failing.DeleteCohort(ctx, holdID)
		if err == nil || strings.Contains(err.Error(), "sig=") || strings.Contains(err.Error(), "?") || !strings.Contains(err.Error(), "DELETE /v1/nats-hold/records") {
			t.Errorf("DeleteCohort through a failing transport answered %v; want an error naming DELETE /v1/nats-hold/records, with no query and no signature", err)
		}
	})
}

func TestTheClientKnowsEachWordThatTheHoldsRoutesRefuseWith(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../cmd/cipher-refgen/testdata/refusals.json")
	if err != nil {
		t.Fatal(err)
	}
	var listed struct{ Routes map[string][]string }
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	c := r.client(t)
	refusals := map[string]bool{}
	for route, answers := range listed.Routes {
		if _, path, _ := strings.Cut(route, " "); path != "/v1/nats-hold" && !strings.HasPrefix(path, "/v1/nats-hold/") {
			continue
		}
		for _, refusal := range answers {
			refusals[refusal] = true
		}
	}
	if len(refusals) == 0 {
		t.Fatal("the list of the broker's refusals names none of the hold's routes")
	}
	for refusal := range refusals {
		number, word, _ := strings.Cut(refusal, " ")
		status, err := strconv.Atoi(number)
		if err != nil {
			t.Fatalf("the refusal %q names no status: %v", refusal, err)
		}
		r.once(func(req *http.Request) bool { return req.URL.Path == "/v1/nats-hold/cutover" }, answer(status, `{"error":"`+word+`","code":"`+word+`"}`))
		var route *holdrecord.RouteError
		if _, err := c.Cutovers(context.Background()); !errors.As(err, &route) || route.Status != status || route.Code != word {
			t.Errorf("the refusal %s is read as %v, want a RouteError with its status and its word", refusal, err)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
