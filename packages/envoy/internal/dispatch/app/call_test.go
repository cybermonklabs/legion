//go:build testhooks

package app_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestCallNamesAMemberThatAShippedClientPassesOver calls one operation both ways: an answer that its
// type states and a refusal come back alike, and a member that the type lacks fails only here.
func TestCallNamesAMemberThatAShippedClientPassesOver(t *testing.T) {
	t.Parallel()
	answers := map[string]string{"stated": `{"name":"red"}`, "unknown": `{"name":"red","finish":{"gloss":true,"sheen":2}}`}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		answer, held := answers[r.URL.Query().Get("shade")]
		if !held {
			w.WriteHeader(http.StatusNotFound)
			answer = `{"code":"NOT_FOUND","error":"no paint has that name"}`
		}
		_, _ = io.WriteString(w, answer)
	}))
	testcleanup.Add(t, server.Close)

	for shade, refused := range map[string]bool{"stated": false, "unknown": true} {
		input := scratchops.ReadPaintInput{Name: "red", Shade: shade}
		shipped, err := scratchops.ReadPaint.Call(t.Context(), server.Client(), server.URL, input)
		if err != nil {
			t.Fatalf("the operation's own call, answered %s: %v", answers[shade], err)
		}
		answer, err := apptest.Call(t.Context(), scratchops.ReadPaint, server.Client(), server.URL, input)
		if refused != (err != nil && strings.Contains(err.Error(), `"sheen"`)) || !refused && answer.Output.Body != shipped.Output.Body {
			t.Errorf("the test's call, answered %s, gave %+v, %v, want an error that names sheen: %t", answers[shade], answer.Output, err, refused)
		}
	}
	_, err := apptest.Call(t.Context(), scratchops.ReadPaint, server.Client(), server.URL, scratchops.ReadPaintInput{Name: "red"})
	if problem := (*routing.Problem)(nil); !errors.As(err, &problem) || problem.Code() != "NOT_FOUND" {
		t.Errorf("the test's call of a refused read gave %v, want the refusal", err)
	}
}

type comparedRemark struct {
	Outcome string `json:"outcome"`
}

type remarkOrCompared struct {
	routing.JSONOf[scratchRemark]
	Status int
	Body   any
}

func TestCallReadsTheFormOfEachStatus(t *testing.T) {
	t.Parallel()
	operation := routing.Operation[remarkInput, remarkOrCompared]{
		Huma:    huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/scratch-remarks", DefaultStatus: http.StatusCreated},
		Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusOK, Body: comparedRemark{}}}},
	}
	for _, test := range []struct {
		status int
		answer string
		want   any
	}{
		{http.StatusCreated, `{"text":"dry"}`, scratchRemark{Text: "dry"}},
		{http.StatusOK, `{"outcome":"passed"}`, comparedRemark{Outcome: "passed"}},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(test.status)
			_, _ = io.WriteString(w, test.answer)
		}))
		testcleanup.Add(t, server.Close)
		answer, err := apptest.Call(t.Context(), operation, server.Client(), server.URL, remarkInput{Project: "ACME"})
		if err != nil || answer.Output.Body != test.want {
			t.Errorf("the call answered %d %s gave %+v, %v, want %+v", test.status, test.answer, answer.Output, err, test.want)
		}
	}
}
