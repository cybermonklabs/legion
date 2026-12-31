//go:build testhooks

package checks_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

const passAndFailHead = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"

type passAndFailCheck struct {
	BlockID    string `json:"block_id"`
	PassStands struct {
		Answer   string `json:"answer"`
		Reason   string `json:"reason"`
		Subjects []struct {
			Basis struct {
				Commit string `json:"commit"`
			} `json:"basis"`
			Answer  string   `json:"answer"`
			Reason  string   `json:"reason"`
			Results []string `json:"results"`
		} `json:"subjects"`
	} `json:"pass_stands"`
}

type passAndFailRig struct {
	apitest.HeadRuleRig
}

func newPassAndFailRig(t *testing.T) passAndFailRig {
	t.Helper()
	rig := testserver.NewHeadRuleRig(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, passAndFailHead, "open", rig.Issue)
	return passAndFailRig{rig}
}

func (r passAndFailRig) Record(t *testing.T, role, verdict string) string {
	t.Helper()
	fields := map[string]any{"role": role}
	if verdict == "fail" {
		fields["failed"] = 1
	}
	response := testserver.RecordResult(t, r.Handler, r.Issue, apitest.ResultBody("k1", verdict, passAndFailHead, fields))
	if response.Code != http.StatusCreated {
		t.Fatalf("record %s's %s of k1: status=%d body=%s", role, verdict, response.Code, response.Body.String())
	}
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &recorded); err != nil || recorded.Result.ID == "" {
		t.Fatalf("decode the recorded %s: %v (body %s)", verdict, err, response.Body.String())
	}
	return recorded.Result.ID
}

func (r passAndFailRig) retract(t *testing.T, result string) {
	t.Helper()
	response := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v1/results/"+result+"/retract",
		map[string]any{"reason": "Recorded against the wrong build."}, "alice")
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("retract %s: status=%d body=%s", result, response.Code, response.Body.String())
	}
}

func (r passAndFailRig) Read(t *testing.T, at string) passAndFailCheck {
	t.Helper()
	target := "/api/v1/issues/" + r.Issue + "/results"
	if at != "" {
		target += "?at=" + at
	}
	response := apitest.DispatchRequest(t, r.Handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.Issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []passAndFailCheck `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.Issue, err)
	}
	for _, check := range read.Checks {
		if check.BlockID == "k1" {
			return check
		}
	}
	t.Fatalf("the read of %s holds no check k1: %s", r.Issue, response.Body.String())
	return passAndFailCheck{}
}

func (r passAndFailRig) Head(t *testing.T, what, answer, reason string, results []string) {
	t.Helper()
	check := r.Read(t, "")
	if len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.Commit != passAndFailHead {
		t.Fatalf("%s: k1 has the subjects %+v, want the head of #70 alone", what, check.PassStands.Subjects)
	}
	subject := check.PassStands.Subjects[0]
	if subject.Answer != answer || subject.Reason != reason || check.PassStands.Answer != answer {
		t.Fatalf("%s: the head reads %q (reason %q) and the check %q, want %q (reason %q) for both",
			what, subject.Answer, subject.Reason, check.PassStands.Answer, answer, reason)
	}
	if results != nil && !slices.Equal(subject.Results, results) {
		t.Fatalf("%s: the head's results are %v, want %v", what, subject.Results, results)
	}
}

func TestAPassAndAFailAtOneHeadReadNotKnown(t *testing.T) {
	t.Parallel()
	t.Run("a pass then a fail", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		pass := rig.Record(t, "tester", "pass")
		fail := rig.Record(t, "tester", "fail")
		rig.Head(t, "the tester's pass, then its fail", "unknown", "pass_and_fail", []string{pass, fail})
	})
	t.Run("a fail then a pass", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		rig.Record(t, "tester", "fail")
		rig.Record(t, "tester", "pass")
		rig.Head(t, "the tester's fail, then its pass", "unknown", "pass_and_fail", nil)
	})
	t.Run("a pass of the implementer and a fail of the tester", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		rig.Record(t, "implementer", "pass")
		rig.Record(t, "tester", "fail")
		rig.Head(t, "the implementer's pass and the tester's fail", "unknown", "pass_and_fail", nil)
	})
	t.Run("a later pass", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		rig.Record(t, "tester", "pass")
		fail := rig.Record(t, "tester", "fail")
		later := rig.Record(t, "tester", "pass")
		rig.Head(t, "a pass after the pass and the fail", "unknown", "pass_and_fail", []string{later, fail})
	})
	t.Run("a read at the commit", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		rig.Record(t, "tester", "pass")
		rig.Record(t, "tester", "fail")
		if at := rig.Read(t, passAndFailHead); at.PassStands.Answer != "unknown" || at.PassStands.Reason != "pass_and_fail" {
			t.Fatalf("a read at the head answers %+v, want unknown for pass_and_fail", at.PassStands)
		}
	})
	t.Run("the fail retracted", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		pass := rig.Record(t, "tester", "pass")
		rig.retract(t, rig.Record(t, "tester", "fail"))
		rig.Head(t, "the pass, with the fail retracted", "yes", "", []string{pass})
	})
	t.Run("the pass retracted", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		pass := rig.Record(t, "tester", "pass")
		fail := rig.Record(t, "tester", "fail")
		rig.retract(t, pass)
		rig.Head(t, "the fail, with the pass retracted", "no", "fail", []string{fail})
	})
}

func TestAHeadNamesTheNewestResultsThatDecideIt(t *testing.T) {
	t.Parallel()
	t.Run("the newest pass and the newest fail", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		rig.Record(t, "tester", "pass")
		rig.Record(t, "tester", "fail")
		pass := rig.Record(t, "implementer", "pass")
		fail := rig.Record(t, "implementer", "fail")
		rig.Head(t, "two passes and two fails", "unknown", "pass_and_fail", []string{pass, fail})
	})
	t.Run("the newest pass of each role", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		rig.Record(t, "tester", "pass")
		tester := rig.Record(t, "tester", "pass")
		implementer := rig.Record(t, "implementer", "pass")
		rig.Head(t, "two tester passes and an implementer pass", "yes", "", []string{implementer, tester})
	})
	t.Run("the newest of two fails", func(t *testing.T) {
		t.Parallel()
		rig := newPassAndFailRig(t)
		rig.Record(t, "tester", "fail")
		fail := rig.Record(t, "implementer", "fail")
		rig.Head(t, "two fails", "no", "fail", []string{fail})
	})
}
