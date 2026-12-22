package githubapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func clientForMintAnswer(t *testing.T, mint http.HandlerFunc) *Client {
	t.Helper()
	return branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /app/installations/7":
			_, _ = fmt.Fprint(w, `{"permissions":{"contents":"read","issues":"write"}}`)
		case "POST /app/installations/7/access_tokens":
			mint(w, r)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestATokenMintReadsA216RepositoryAnswer(t *testing.T) {
	answer := githubtest.ReadFixture(t, "access-tokens-216.json")
	// The OpenAPI example grants issues:write. A mint that answers our read-only request grants reads.
	answer = bytes.Replace(answer, []byte(`"issues":"write"`), []byte(`"issues":"read"`), 1)
	client := clientForMintAnswer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(answer)
	})
	if token, err := client.Token(context.Background(), 7); err != nil || token != "test-installation-token" {
		t.Fatalf("mint from 216 repositories (%d bytes): token = %q, error = %v", len(answer), token, err)
	}
}

func TestATokenAnswerPastItsBoundFailsWithResponseTooLarge(t *testing.T) {
	const limit = 16 << 20
	chunk := strings.Repeat(" ", 64<<10)
	client := clientForMintAnswer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		for range limit / len(chunk) {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
		}
		_, _ = io.WriteString(w, " ")
	})
	token, err := client.Token(context.Background(), 7)
	var tooLarge *ResponseTooLargeError
	if token != "" || !errors.As(err, &tooLarge) || tooLarge.Limit != limit {
		t.Fatalf("mint past the limit: token = %q, error = %v; want a ResponseTooLargeError at %d", token, err, limit)
	}
	if want := "POST /app/installations/{id}/access_tokens"; tooLarge.Endpoint != want {
		t.Errorf("oversized mint endpoint = %q, want %q", tooLarge.Endpoint, want)
	}
	if got, want := tooLarge.Error(), "GitHub response body of POST /app/installations/{id}/access_tokens exceeds the 16777216-byte limit"; got != want {
		t.Errorf("oversized mint error = %q, want %q", got, want)
	}
}

func TestAMintAnswerWiderThanAskedByAnInventedPermissionIsRefused(t *testing.T) {
	client := clientForMintAnswer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"token":"test-installation-token","permissions":{"contents":"read","future_permission":"write"}}`)
	})
	if token, err := client.Token(context.Background(), 7); token != "" || err == nil || !strings.Contains(err.Error(), "wider than the reads asked for: it holds future_permission: write") {
		t.Fatalf("mint with unknown write permission: token = %q, error = %v; want a refusal naming future_permission: write", token, err)
	}
}
