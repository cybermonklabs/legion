// Package runnerserver is the merge bot's runner: it tests one push of a staging with Bazel on the
// executor service an operator's file names, and answers the bot over the API whose wire is
// package runner's.
package runnerserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/oidc"
)

var (
	runName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// stagingRef is a staging push's branch: automation/merge-bot-run/ where the runner judges the
	// staging, automation/merge-bot/ where GitHub's group run does; both name the staging, a
	// UUIDv7, and the push's number.
	stagingRef = regexp.MustCompile(`^automation/merge-bot(?:-run)?/([0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12})/([1-9][0-9]{0,8})$`)
)

// check refuses a request the runner cannot run, naming the field and never the credential. A
// request with a staging is a staging run, whose ref names that staging and push; one without is a
// record run of main: ref main and push 0.
func check(req runner.Request, repo string) error {
	if err := readOnly(req.Read); err != nil {
		return err
	}
	refuse := func(format string, args ...any) error {
		return &runner.APIError{Status: http.StatusBadRequest, Code: runner.CodeBadRequest, Message: fmt.Sprintf(format, args...)}
	}
	switch {
	case !runName.MatchString(req.Run):
		return refuse("run must be 1 to 128 letters, digits, '.', '_', ':' or '-', starting with a letter or digit")
	case req.Repo != repo:
		return refuse("repo %q is not %q, the repository this runner tests", req.Repo, repo)
	case !commitID.MatchString(req.SHA):
		return refuse("sha must be a 40-hex commit id")
	case !commitID.MatchString(req.Base):
		return refuse("base must be a 40-hex commit id")
	}
	if req.Staging == "" {
		if req.Ref != "main" || req.Push != 0 {
			return refuse("a request without a staging is a record run of main, ref main and push 0, not ref %q push %d", req.Ref, req.Push)
		}
		return nil
	}
	m := stagingRef.FindStringSubmatch(req.Ref)
	if m == nil {
		return refuse("ref %q is neither automation/merge-bot-run/<UUIDv7>/<n> nor automation/merge-bot/<UUIDv7>/<n>", req.Ref)
	}
	if m[1] != req.Staging || m[2] != strconv.Itoa(req.Push) {
		return refuse("ref %q names another staging or push than staging %q push %d", req.Ref, req.Staging, req.Push)
	}
	return nil
}

// readOnly refuses read access that GitHub did not answer as read-only when the bot minted it: a
// token with no permissions, and a permission that is not read. The runner fetches and never
// pushes, so a grant to write is one it must not hold.
func readOnly(read runner.ReadAccess) error {
	refuse := func(format string, args ...any) error {
		return &runner.APIError{Status: http.StatusBadRequest, Code: runner.CodeWriteGrant, Message: fmt.Sprintf(format, args...)}
	}
	if read.Token != "" && len(read.Permissions) == 0 {
		return refuse("read names a token and no permissions, so nothing shows the token read-only")
	}
	for _, name := range slices.Sorted(maps.Keys(read.Permissions)) {
		if read.Permissions[name] != "read" {
			return refuse("read's permission %q is not read", name)
		}
	}
	return nil
}

// same says two requests name one push of one staging at one commit: a repeat of the call.
func same(a, b runner.Request) bool {
	return a.Run == b.Run && a.Repo == b.Repo && a.Staging == b.Staging && a.Push == b.Push &&
		a.SHA == b.SHA && a.Base == b.Base && a.Ref == b.Ref
}

// API is the runner's in-cluster API, which only the bot reaches: every route serves only a caller
// admit admits, by a projected token verifier verifies of a subject accounts lists.
func (r *Runner) API(verifier *oidc.LazyVerifier, accounts []string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/runs", r.serveStart)
	mux.HandleFunc("GET /v1/runs/{run}", r.serveResult)
	mux.HandleFunc("POST /v1/runs/{run}/cancel", r.serveCancel)
	mux.HandleFunc("GET /v1/health", r.serveHealth)
	return admit(verifier, accounts, mux)
}

func (r *Runner) serveStart(w http.ResponseWriter, req *http.Request) {
	var body runner.Request
	decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		code := runner.CodeBadRequest
		// A field the wire does not have carries a grant no permission shows read-only, such as a
		// staging grant's proxy or access.
		if unknownField(err) {
			code = runner.CodeWriteGrant
		}
		writeError(w, &runner.APIError{Status: http.StatusBadRequest, Code: code, Message: "the body is not one request: " + jsonFault(err)})
		return
	}
	result, created, err := r.Start(body)
	if err != nil {
		writeError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(w, status, result)
}

func (r *Runner) serveResult(w http.ResponseWriter, req *http.Request) {
	result, ok := r.Result(req.PathValue("run"))
	if !ok {
		writeError(w, &runner.APIError{Status: http.StatusNotFound, Code: runner.CodeUnknownRun, Message: "this runner holds no run " + strconv.Quote(req.PathValue("run"))})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (r *Runner) serveCancel(w http.ResponseWriter, req *http.Request) {
	result, err := r.Cancel(req.PathValue("run"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (r *Runner) serveHealth(w http.ResponseWriter, req *http.Request) {
	writeJSON(w, http.StatusOK, r.Health(req.Context()))
}

// jsonFault names what was wrong with a body without echoing any of it.
func jsonFault(err error) string {
	var syntax *json.SyntaxError
	var field *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Sprintf("invalid JSON at byte %d", syntax.Offset)
	case errors.As(err, &field):
		return fmt.Sprintf("field %s is not a %s", field.Field, field.Type)
	case unknownField(err):
		return err.Error()
	}
	return "unreadable"
}

// unknownField says the decoder refused a field the wire does not have; encoding/json gives that
// refusal no type of its own.
func unknownField(err error) bool { return strings.HasPrefix(err.Error(), "json: unknown field ") }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	var api *runner.APIError
	if !errors.As(err, &api) {
		api = &runner.APIError{Status: http.StatusInternalServerError, Code: "internal", Message: err.Error()}
	}
	writeJSON(w, api.Status, api)
}
