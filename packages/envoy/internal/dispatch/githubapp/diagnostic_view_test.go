package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/lonecr"
)

// A request whose path holds a lone carriage return fails in each way a reconciliation read
// can: GitHub's refusal echoing the path, an outage the client notes, a dropped connection whose
// text holds the escaped URL and a response past its limit. The named caller's view of each
// shows the method and the path words with the failure's numbers alone, while the error itself
// keeps its text, type and unwrapping for every other reader.
func TestARequestErrorNamesNoLoneCRPath(t *testing.T) {
	t.Parallel()
	const sideA, sideB = "GHPATHAA", "GHPATHBB"
	workflow := ".github/workflows/" + sideA + "\r" + sideB + ".yml"
	echo := `{"message":"Not Found","path":"` + url.PathEscape(workflow) + `"}`
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("case") {
		case "status":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, echo)
		case "outage":
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, echo)
		case "dropped":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
		case "cap":
			fmt.Fprint(w, strings.Repeat("x", 64)+echo)
		}
	})
	path := "/repos/acme/widgets/actions/workflows/" + url.PathEscape(workflow) + "/runs?case="
	view := func(err error) error { return PathFailure(http.MethodGet, err) }

	for _, row := range []struct {
		name  string
		read  func(context.Context) (int, error)
		shown string
		noted bool
		typed func(error) bool
		kept  string
	}{
		{
			name: "status",
			read: func(ctx context.Context) (int, error) {
				_, status, header, err := client.Read(ctx, "ghs_test", path+"status")
				if err == nil {
					err = CheckResponse(status, header, nil)
				}
				return status, err
			},
			shown: "GET " + lonecr.LoneCRPathWords + ": status 404",
			typed: func(err error) bool {
				var status *StatusError
				return errors.As(err, &status) && status.Status == http.StatusNotFound
			},
			kept: "status 404",
		},
		{
			name: "outage",
			read: func(ctx context.Context) (int, error) {
				body, status, header, err := client.Read(ctx, "ghs_test", path+"outage")
				if err == nil {
					err = CheckResponse(status, header, body)
				}
				return status, err
			},
			shown: "GET " + lonecr.LoneCRPathWords + ": status 502",
			noted: true,
			typed: func(err error) bool {
				var status *StatusError
				return errors.As(err, &status) && strings.Contains(status.Body, sideA)
			},
			kept: sideA,
		},
		{
			name: "dropped",
			read: func(ctx context.Context) (int, error) {
				_, status, _, err := client.Read(ctx, "ghs_test", path+"dropped")
				return status, err
			},
			shown: "GET " + lonecr.LoneCRPathWords,
			noted: true,
			typed: func(err error) bool { var request *url.Error; return errors.As(err, &request) },
			kept:  "%0D",
		},
		{
			name: "cap",
			read: func(ctx context.Context) (int, error) {
				_, status, _, err := client.ReadWithin(ctx, "ghs_test", path+"cap", 32)
				return status, err
			},
			shown: "GET " + lonecr.LoneCRPathWords + ": over the 32-byte response limit",
			noted: true,
			typed: func(err error) bool {
				var large *ResponseTooLargeError
				return errors.As(err, &large) && large.Limit == 32
			},
			kept: "%0D",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, attempt := githubreads.Begin(context.Background(), githubreads.DeliveryReconcile)
			_, err := row.read(githubreads.WithView(ctx, view))
			if err == nil {
				t.Fatal("the read answered no error")
			}
			if !row.typed(err) || !strings.Contains(err.Error(), row.kept) {
				t.Errorf("the error lost its own type or text for its other readers")
			}
			shown := view(err)
			if shown.Error() != row.shown {
				t.Errorf("the view (%d bytes) is not %q", len(shown.Error()), row.shown)
			}
			if !errors.Is(shown, err) || !row.typed(shown) {
				t.Errorf("the view does not unwrap to the error it shows")
			}
			_, failed, cause := attempt.Outcome()
			if failed != row.noted {
				t.Fatalf("attempt failed = %t, want %t", failed, row.noted)
			}
			for name, text := range map[string]string{"view": shown.Error(), "cause": cause} {
				if strings.Contains(text, sideA) || strings.Contains(text, sideB) || strings.Contains(text, "%0D") || lonecr.HoldsALoneCR(text) {
					t.Errorf("the %s names the path (%d bytes)", name, len(text))
				}
			}
			if row.noted && cause != row.shown {
				t.Errorf("the cause (%d bytes) is not the view %q", len(cause), row.shown)
			}
		})
	}
}

// A named caller shows GitHub's text in its diagnostics with each lone carriage return that the
// shown cut leaves as a line feed, including one the cut splits from its line feed, while the
// error keeps its body, message, status, wait and type, and its own text for every other reader.
func TestPreparedGitHubResponseTextKeepsSemanticErrors(t *testing.T) {
	t.Parallel()
	refused := &StatusError{Status: http.StatusUnprocessableEntity, Body: `{"message":"first` + "\r" + `second` + "\r\n" + `third"}`}
	wrapped := fmt.Errorf("page 1 (after 3 attempts): %w", refused)
	if got, want := PreparedError(wrapped).Error(), "page 1 (after 3 attempts): status 422: "+`{"message":"first`+"\n"+`second`+"\r\n"+`third"}`; got != want {
		t.Errorf("prepared refusal = %q, want %q", got, want)
	}
	if !strings.Contains(wrapped.Error(), "first\rsecond") {
		t.Errorf("the refusal's own text changed")
	}
	var status *StatusError
	if !errors.As(PreparedError(wrapped), &status) || status != refused || status.Body != `{"message":"first`+"\r"+`second`+"\r\n"+`third"}` {
		t.Errorf("the prepared error lost the refusal or its body")
	}

	split := &StatusError{Status: http.StatusNotFound, Body: strings.Repeat("a", shownBodyRunes-1) + "\r\nrest"}
	prepared := PreparedError(split).Error()
	if lonecr.HoldsALoneCR(prepared) || !strings.Contains(prepared, strings.Repeat("a", shownBodyRunes-1)+"\n… (") {
		t.Errorf("the cut's lone carriage return was not shown as a line feed (%d bytes)", len(prepared))
	}
	if !lonecr.HoldsALoneCR(split.Error()) {
		t.Errorf("the default text no longer ends its cut where ShownBody does")
	}

	limited := &RateLimitError{Status: http.StatusForbidden, Wait: time.Minute, Body: "slow\rdown"}
	shown := PreparedError(fmt.Errorf("list jobs: %w", limited))
	if got, want := shown.Error(), "list jobs: rate-limited by GitHub (status 403), next request in 1m0s: slow\ndown"; got != want {
		t.Errorf("prepared limit = %q, want %q", got, want)
	}
	if again, ok := AsRateLimit(shown); !ok || again != limited || again.Wait != time.Minute {
		t.Errorf("the prepared limit lost its wait")
	}

	plain := fmt.Errorf("upsert run: %w", errors.New("no\rGitHub answer"))
	if PreparedError(plain) != plain {
		t.Errorf("an error with no GitHub answer was changed")
	}
	clean := fmt.Errorf("page 1: %w", &StatusError{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`})
	if PreparedError(clean) != clean {
		t.Errorf("an answer with no lone carriage return was changed")
	}

	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, "bad\rgateway")
	})
	ctx, attempt := githubreads.Begin(context.Background(), githubreads.DeliveryReconcile)
	if _, status, _, err := client.Read(githubreads.WithView(ctx, PreparedError), "ghs_test", "/repos/acme/widgets/actions/runs/7/jobs"); err != nil || status != http.StatusBadGateway {
		t.Fatalf("read = %d, %v; want GitHub's 502", status, err)
	}
	if _, failed, cause := attempt.Outcome(); !failed || lonecr.HoldsALoneCR(cause) || !strings.HasSuffix(cause, ": status 502: bad\ngateway") {
		t.Errorf("the client's note was not prepared: failed %t, cause %q", failed, cause)
	}
}
