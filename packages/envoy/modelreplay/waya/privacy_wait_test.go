package waya

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

const (
	wayADir       = "tests/models/way-a"
	privacyWait   = 1800
	waitReportEnv = "LEGION_PRIVACY_WAIT_REPORT"
)

// waitReport records what a search says about the wait before Dispatch shows a project as private.
type waitReport struct {
	Model struct {
		File   string `json:"file"`
		SHA256 string `json:"sha256"`
	} `json:"model"`
	Search struct {
		Module   string `json:"module"`
		Property string `json:"property"`
		Held     bool   `json:"held"`
		Depth    int    `json:"depth"`
		States   int    `json:"states"`
		Source   string `json:"source"`
	} `json:"search"`
	WaitSeconds int `json:"wait_seconds"`
	LongestCase struct {
		Run     string `json:"run"`
		Seconds int    `json:"seconds"`
	} `json:"longest_constructed_case"`
	Assumptions []string `json:"assumptions"`
	QuietWait   struct {
		Modelled        bool   `json:"modelled"`
		ShowsNoEarlier  string `json:"shows_private_no_earlier_because"`
		ThirdHangSearch bool   `json:"third_hang_search"`
	} `json:"quiet_wait_v7"`
}

func (r waitReport) check(committedSHA256 string) error {
	switch {
	case r.Model.SHA256 != committedSHA256:
		return fmt.Errorf("the report is of a model with the SHA-256 %q, and the committed %s has %s", r.Model.SHA256, r.Model.File, committedSHA256)
	case r.Search.Module == "" || r.Search.Property != "WrittenSecrecy" || !r.Search.Held:
		return errors.New("the report names no search in which WrittenSecrecy held")
	case r.Search.Depth <= 0 || r.Search.States <= 0:
		return errors.New("the report does not say how deep the search went")
	case r.Search.Source == "":
		return errors.New("the report does not say which run its numbers come from")
	case len(r.Assumptions) == 0:
		return errors.New("the report names no assumptions")
	case r.LongestCase.Run == "" || r.LongestCase.Seconds <= 0:
		return errors.New("the report names no longest case")
	case r.WaitSeconds != privacyWait:
		return fmt.Errorf("the report is of a wait of %d s, not %d s", r.WaitSeconds, privacyWait)
	case r.LongestCase.Seconds > r.WaitSeconds:
		return fmt.Errorf("the longest case takes %d s, longer than the wait of %d s", r.LongestCase.Seconds, r.WaitSeconds)
	case !r.QuietWait.Modelled && (!r.QuietWait.ThirdHangSearch || r.QuietWait.ShowsNoEarlier == ""):
		return errors.New("the report neither models quiet-wait v7 nor binds the third-hang search to it")
	}
	return nil
}

func readWaitReport(body []byte) (waitReport, error) {
	var report waitReport
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	err := dec.Decode(&report)
	return report, err
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func TestPrivacyWaitReport(t *testing.T) {
	root, err := modelreplay.RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	path := os.Getenv(waitReportEnv)
	if path == "" {
		path = filepath.Join(root, wayADir, "private-wait.json")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	report, err := readWaitReport(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := report.check(fileSHA256(t, filepath.Join(root, wayADir, report.Model.File))); err != nil {
		t.Fatal(err)
	}
}

func TestWaitReportCheck(t *testing.T) {
	const committed = "0f"
	complete := func() waitReport {
		var r waitReport
		r.Model.File, r.Model.SHA256 = "way_a_written.qnt", committed
		r.Search.Module, r.Search.Property, r.Search.Held = "wayAWrittenRuleTlc", "WrittenSecrecy", true
		r.Search.Depth, r.Search.States, r.Search.Source = 24, 1000, "TLC searched it."
		r.WaitSeconds = 1800
		r.LongestCase.Run, r.LongestCase.Seconds = "unseenTwentyCaseTest", 1784
		r.Assumptions = []string{"One reader acts."}
		r.QuietWait.ThirdHangSearch, r.QuietWait.ShowsNoEarlier = true, "It only starts the wait again."
		return r
	}
	for _, tc := range []struct {
		name string
		edit func(*waitReport)
		want string
	}{
		{"the third-hang search bound to quiet-wait v7", func(*waitReport) {}, ""},
		{"a search of quiet-wait v7 itself", func(r *waitReport) {
			r.QuietWait.Modelled, r.QuietWait.ThirdHangSearch, r.QuietWait.ShowsNoEarlier = true, false, ""
		}, ""},
		{"a case as long as the wait", func(r *waitReport) { r.LongestCase.Seconds = 1800 }, ""},
		{"a case longer than the wait", func(r *waitReport) { r.LongestCase.Seconds = 1801 }, "takes 1801 s, longer than the wait of 1800 s"},
		{"a longer wait to cover a longer case", func(r *waitReport) { r.WaitSeconds, r.LongestCase.Seconds = 1900, 1801 }, "a wait of 1900 s, not 1800 s"},
		{"another model", func(r *waitReport) { r.Model.SHA256 = "0e" }, `the SHA-256 "0e"`},
		{"no binding to a model", func(r *waitReport) { r.Model.SHA256 = "" }, `the SHA-256 ""`},
		{"no longest case", func(r *waitReport) { r.LongestCase.Seconds = 0 }, "no longest case"},
		{"no run of the longest case", func(r *waitReport) { r.LongestCase.Run = "" }, "no longest case"},
		{"no assumptions", func(r *waitReport) { r.Assumptions = nil }, "no assumptions"},
		{"no depth", func(r *waitReport) { r.Search.Depth = 0 }, "how deep"},
		{"no states", func(r *waitReport) { r.Search.States = 0 }, "how deep"},
		{"no source of the numbers", func(r *waitReport) { r.Search.Source = "" }, "which run its numbers come from"},
		{"a search in which the property broke", func(r *waitReport) { r.Search.Held = false }, "no search in which WrittenSecrecy held"},
		{"a search of another property", func(r *waitReport) { r.Search.Property = "OldBeforeTwoHangs" }, "no search in which WrittenSecrecy held"},
		{"the third-hang search without the argument", func(r *waitReport) { r.QuietWait.ShowsNoEarlier = "" }, "neither models quiet-wait v7"},
		{"the argument without the third-hang search", func(r *waitReport) { r.QuietWait.ThirdHangSearch = false }, "neither models quiet-wait v7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := complete()
			tc.edit(&report)
			err := report.check(committed)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("the check gives %v, want %q", err, tc.want)
			}
		})
	}
}
