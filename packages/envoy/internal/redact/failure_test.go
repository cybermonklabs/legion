package redact

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

const failureSecret = "hunter2pwFAILURE"

func TestClassPrintsTheFailuresKindAlone(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	parseErr := &url.Error{Op: "parse", URL: "https://user:" + failureSecret + "@host.example/%zz", Err: url.EscapeError("%zz")}
	closed := testport.Refused(t)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+failureSecret+"@"+closed+"/?token="+failureSecret, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, refusedErr := http.DefaultClient.Do(req)
	answer := &oauth2.RetrieveError{
		Response: &http.Response{StatusCode: http.StatusBadRequest},
		Body:     []byte("echo of " + failureSecret), ErrorCode: "invalid_grant", ErrorDescription: failureSecret,
	}
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"a value that does not parse", parseErr, "not a valid URL"},
		{"a refused connection, through net/http", refusedErr, "connection refused"},
		{"an OAuth answer with a registered code", answer, "the server answered HTTP 400 invalid_grant"},
		{"an OAuth answer with a code of its own", &oauth2.RetrieveError{
			Response: &http.Response{StatusCode: http.StatusUnauthorized}, ErrorCode: failureSecret,
		}, "the server answered HTTP 401"},
		{"a deadline", fmt.Errorf("call %s: %w", failureSecret, context.DeadlineExceeded), "timed out"},
		{"anything else", errors.New("refused " + failureSecret), "the request failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.err == nil {
				t.Fatal("the probe made no error")
			}
			got := Class(c.err)
			if got.Error() != c.want {
				t.Errorf("Class = %q, want %q", got, c.want)
			}
			if !errors.Is(got, c.err) {
				t.Errorf("Class(%v) does not unwrap to the error it classifies", c.err)
			}
		})
	}
	if Class(nil) != nil {
		t.Error("Class(nil) is not nil")
	}
}

func TestAnsweredNamesTheStatusAndARegisteredCodeAlone(t *testing.T) {
	for _, c := range []struct {
		name, body, want string
	}{
		{"an OAuth refusal", `{"error":"invalid_grant","error_description":"` + failureSecret + `"}`, "the server answered HTTP 400 invalid_grant"},
		{"a Google API refusal", `{"error":{"code":400,"message":"` + failureSecret + `","status":"PERMISSION_DENIED"}}`, "the server answered HTTP 400 PERMISSION_DENIED"},
		{"a code of the server's own", `{"error":"` + failureSecret + `"}`, "the server answered HTTP 400"},
		{"a body that is not JSON", "echo of " + failureSecret, "the server answered HTTP 400"},
		{"no body", "", "the server answered HTTP 400"},
		{"a body that reached the read limit", `{"error":"invalid_grant"}` + strings.Repeat(" ", AnswerLimit), "the server answered HTTP 400"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Answered(http.StatusBadRequest, []byte(c.body)); got != c.want {
				t.Errorf("Answered = %q, want %q", got, c.want)
			}
		})
	}
}

func TestFilePrintsTheOperationAndTheSystemsReasonAlone(t *testing.T) {
	_, missing := os.ReadFile(filepath.Join(t.TempDir(), failureSecret))
	_, isDir := os.ReadFile(t.TempDir())
	renamed := os.Rename(filepath.Join(t.TempDir(), failureSecret), filepath.Join(t.TempDir(), "x", failureSecret))
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"a missing file", missing, "open: no such file or directory"},
		{"a directory", isDir, "read: is a directory"},
		{"a rename", renamed, "rename: no such file or directory"},
		{"a path error holding no errno", &fs.PathError{Op: "open", Path: failureSecret, Err: errors.New(failureSecret)}, "open failed"},
		{"no file error at all", errors.New("open " + failureSecret), "the call failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.err == nil {
				t.Fatal("the probe made no error")
			}
			got := File(c.err)
			if got.Error() != c.want {
				t.Errorf("File = %q, want %q", got, c.want)
			}
			if strings.Contains(got.Error(), failureSecret) {
				t.Errorf("File = %q, which holds the path", got)
			}
			if !errors.Is(got, c.err) {
				t.Errorf("File(%v) does not unwrap to the error it names", c.err)
			}
		})
	}
	if !errors.Is(File(missing), fs.ErrNotExist) || !errors.Is(File(missing), syscall.ENOENT) {
		t.Error("File's error of a missing file is not fs.ErrNotExist")
	}
	if File(nil) != nil {
		t.Error("File(nil) is not nil")
	}
}

func TestMaskedPrintsItsTextAndUnwrapsToTheError(t *testing.T) {
	cause := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	err := fmt.Errorf("get https://%s@issuer.example: %w", failureSecret, cause)
	got := Masked(err, "the server answered HTTP 404")
	if got.Error() != "the server answered HTTP 404" {
		t.Errorf("Masked = %q, want the text it was given alone", got)
	}
	if errors.Unwrap(got) != err {
		t.Errorf("Masked unwraps to %v, want the error it masks", errors.Unwrap(got))
	}
	var op *net.OpError
	if !errors.Is(got, syscall.ECONNREFUSED) || !errors.As(got, &op) || op != cause {
		t.Error("errors.Is and errors.As do not reach through Masked to the cause")
	}
	if Masked(nil, "the server answered HTTP 404") != nil {
		t.Error("Masked(nil, text) is not nil")
	}
}

type hiddenAnswer struct{ answer error }

func (hiddenAnswer) Error() string   { return "the answer came too late" }
func (hiddenAnswer) Timeout() bool   { return true }
func (h hiddenAnswer) Unwrap() error { return h.answer }

// Each code and description Refusal gives stands in the text the error prints, and it gives none
// of an answer that the text withholds.
func TestRefusalGivesWhatTheErrorsTextPrints(t *testing.T) {
	const endpoint, words = "https://issuer.example/token", "the client is not registered"
	refused := func(change func(*oauth2.RetrieveError)) error {
		answer := &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusBadRequest}, ErrorCode: "invalid_client", ErrorDescription: words}
		if change != nil {
			change(answer)
		}
		return answer
	}
	leaky := refused(func(answer *oauth2.RetrieveError) {
		answer.ErrorDescription = "https://user:" + failureSecret + "@host.example"
	})
	cut := refused(func(answer *oauth2.RetrieveError) { answer.Body = make([]byte, AnswerLimit) })
	own := refused(func(answer *oauth2.RetrieveError) { answer.ErrorCode = "own_code" })
	for _, c := range []struct {
		name              string
		err               error
		code, description string
	}{
		{"a printed answer", CauseAt(refused(nil), endpoint, endpoint), "invalid_client", words},
		{"a printed answer under two causes", fmt.Errorf("exchange: %w: %w", errors.New("unavailable"), CauseAt(refused(nil), endpoint, endpoint)), "invalid_client", words},
		{"a description that may hold a credential", CauseAt(leaky, endpoint, endpoint), "invalid_client", descriptionNotPrinted},
		{"an endpoint that holds a credential", CauseAt(refused(nil), endpoint+"?key=k", endpoint+"?key=k"), "", ""},
		{"an answer cut at the limit", CauseAt(cut, endpoint, endpoint), "", ""},
		{"a registered code alone", Class(refused(nil)), "invalid_client", ""},
		{"a code of the server's own", Class(own), "", ""},
		{"a timeout that hides the answer it wraps", CauseAt(fmt.Errorf("%s: %w", failureSecret+"@host.example/a?b", hiddenAnswer{refused(nil)}), endpoint, endpoint), "", ""},
		{"no answer", CauseAt(errors.New("no answer"), endpoint, endpoint), "", ""},
		{"no error", nil, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, description := Refusal(c.err)
			if code != c.code || description != c.description {
				t.Errorf("Refusal(%v) = %q, %q, want %q, %q", c.err, code, description, c.code, c.description)
			}
			if c.err != nil && (!strings.Contains(c.err.Error(), code) || !strings.Contains(c.err.Error(), description)) {
				t.Errorf("the error prints %q, which lacks the code %q or the description %q", c.err, code, description)
			}
		})
	}
}
