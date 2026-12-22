package api

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type testReportInput struct {
	Repository string           `json:"repository" required:"true"`
	Commit     string           `json:"commit" required:"true"`
	RunID      int64            `json:"run_id" required:"true"`
	RunAttempt int              `json:"run_attempt" required:"true"`
	RunKind    string           `json:"run_kind" required:"true" enum:"pull_request,group,main"`
	Tests      []testReportTest `json:"tests" required:"true" nullable:"false"`
}

type testReportTest struct {
	TestID  string            `json:"test_id" required:"true"`
	Checks  []testReportCheck `json:"checks" required:"true" nullable:"false"`
	Outcome string            `json:"outcome" required:"true" enum:"pass,fail,not_run"`
}

type testReportCheck struct {
	Issue    string `json:"issue" required:"true"`
	Block    string `json:"block" required:"true"`
	Revision int    `json:"revision" required:"true"`
}

type testReportReceipt struct {
	ReportID int64               `json:"report_id"`
	Refused  []testReportRefusal `json:"refused" nullable:"false"`
	Stale    []testReportStale   `json:"stale,omitempty"`
}

type testReportRefusal struct {
	Issue  string `json:"issue"`
	Block  string `json:"block"`
	TestID string `json:"test_id"`
}

type testReportStale struct {
	Issue           string `json:"issue"`
	Block           string `json:"block"`
	TestID          string `json:"test_id"`
	Revision        int    `json:"revision"`
	CurrentRevision int    `json:"current_revision"`
}

func (s *server) postTestReport(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	credential := actor.Credential
	if credential == nil || !credential.ResultsOnly || credential.CI == nil {
		writeError(w, r, apicode.ResultsScopeRequired, "only a CI job's results token writes test reports")
		return
	}
	input := v2Body[testReportInput](r)
	if err := validateTestReport(&input, v2BodyBytes(r)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx, project := r.Context(), r.PathValue("key")
	identity, err := s.verifyTestReportRun(ctx, project, *credential.CI, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	input.Repository = identity.Repository
	receipt, err := s.storeTestReport(ctx, project, identity, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, receipt)
}

func validateTestReport(input *testReportInput, body []byte) error {
	if unknown := undeclaredMembers(input, body); len(unknown) != 0 {
		return errorf(apicode.ResultInput, "test report names undeclared members: %s", strings.Join(unknown, ", "))
	}
	owner, repository, slash := strings.Cut(input.Repository, "/")
	if !slash || owner == "" || repository == "" || strings.Contains(repository, "/") || strings.ContainsFunc(input.Repository, unicode.IsSpace) {
		return errorf(apicode.ResultInput, "repository must be a GitHub owner/name")
	}
	if !commitid.Valid(input.Commit) {
		return errorf(apicode.ResultInput, "commit is the commit the job tested: "+commitid.Words)
	}
	if input.RunID <= 0 || input.RunAttempt <= 0 || input.RunAttempt > math.MaxInt32 {
		return errorf(apicode.ResultInput, "run_id and run_attempt must name a positive GitHub run and attempt")
	}
	switch input.RunKind {
	case "pull_request", "group", "main":
	default:
		return errorf(apicode.ResultInput, "run_kind must be pull_request, group or main")
	}
	if input.Tests == nil {
		return errorf(apicode.ResultInput, "tests must be an array")
	}

	// The v2 decoder ignores unknown members. Use its original bytes to check nested objects too.
	var raw struct {
		Tests []json.RawMessage `json:"tests"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return errorf(apicode.ResultInput, "invalid test report: %v", err)
	}
	seenTests := make(map[string]struct{}, len(input.Tests))
	for i := range input.Tests {
		test := &input.Tests[i]
		if unknown := undeclaredMembers(test, raw.Tests[i]); len(unknown) != 0 {
			return errorf(apicode.ResultInput, "tests[%d] names undeclared members: %s", i, strings.Join(unknown, ", "))
		}
		if strings.HasPrefix(test.TestID, "@@//") {
			test.TestID = test.TestID[2:]
		}
		if !strings.HasPrefix(test.TestID, "//") || len(test.TestID) == 2 || strings.ContainsFunc(test.TestID, unicode.IsSpace) {
			return errorf(apicode.ResultInput, "tests[%d].test_id must name a // or @@// Bazel test", i)
		}
		if _, seen := seenTests[test.TestID]; seen {
			return errorf(apicode.ResultInput, "tests[%d] repeats test_id %q", i, test.TestID)
		}
		seenTests[test.TestID] = struct{}{}
		switch test.Outcome {
		case "pass", "fail", "not_run":
		default:
			return errorf(apicode.ResultInput, "tests[%d].outcome must be pass, fail or not_run", i)
		}
		var seenChecks map[testReportCheck]struct{}
		if len(test.Checks) > 1 {
			seenChecks = make(map[testReportCheck]struct{}, len(test.Checks))
		}
		if test.Checks == nil {
			return errorf(apicode.ResultInput, "tests[%d].checks must be an array", i)
		}
		var testRaw struct {
			Checks []json.RawMessage `json:"checks"`
		}
		if err := json.Unmarshal(raw.Tests[i], &testRaw); err != nil {
			return errorf(apicode.ResultInput, "invalid tests[%d]: %v", i, err)
		}
		for j, check := range test.Checks {
			if unknown := undeclaredMembers(check, testRaw.Checks[j]); len(unknown) != 0 {
				return errorf(apicode.ResultInput, "tests[%d].checks[%d] names undeclared members: %s", i, j, strings.Join(unknown, ", "))
			}
			if strings.TrimSpace(check.Issue) == "" || strings.TrimSpace(check.Block) == "" || check.Revision <= 0 || check.Revision > math.MaxInt32 {
				return errorf(apicode.ResultInput, "tests[%d].checks[%d] must name an issue, block and positive revision", i, j)
			}
			if seenChecks != nil {
				if _, seen := seenChecks[check]; seen {
					return errorf(apicode.ResultInput, "tests[%d].checks[%d] repeats a check revision", i, j)
				}
				seenChecks[check] = struct{}{}
			}
		}
	}
	return nil
}
