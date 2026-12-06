package main

// Inputs of `loadgen ci-requested`: measured counts and latency, plus explicitly chosen stress
// workload and fixture construction settings. Each flag's value, default and source appear in the
// summary. A chosen workload is not presented as a measured production arrival rate.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"
)

// Bounds of the head shape: run and suite ids are numbered within their head's number
// (crNewHead), so a head holds at most crMaxRuns runs and crMaxSuites suites.
const (
	crMaxRuns     = 9999
	crMaxSuites   = 99
	crMaxStatuses = 99
)

// The recorded readings the defaults are, and their sources.
const (
	crDefaultOpenHeads    = 1747
	crDefaultUnreadHeads  = 694
	crDefaultStampedHeads = 1053
	crHeadsSource         = "read-only census of production's public.pull_request_heads at 2026-12-06T09:42:03Z: open heads, unread (ci_read_sha null or not head_sha) and stamped"
	crHeldReference       = "two separate samples of heads_held on production's CI reconcile pass lines, not one simultaneous census: 719 on the old process at 2026-12-06T06:49:04Z and 06:57:56Z, and 469 on the new process at 2026-12-06T08:23:13.887215094Z; each is that process's own retry waits, never seeded; the unread rows above are what the real reconcile reads and holds"

	crDefaultVerifyHeadsPerHour    = 1260
	crDefaultMinimumDistinctVerify = 1205
	crVerifySource                 = "accepted chosen stress workload: 21 new verify-request heads/minute (1,260/hour), with at least 1,205 distinct actual verify-request heads in each measured hour; not a measured production arrival rate"
	crStressInterpretation         = "A stress failure alone does not establish production's cause. Counts deduplicate actual listener requests, not log lines or pushed events, by measured head: canonical repository (owner/repo, lower-cased) and lower-cased head SHA, without the pull-request number."

	crDefaultReadHeadsPerHour = 12
	crReadSource              = "not measured: the even spacing that puts two read requests in each 10-minute window"

	crDefaultGitHubLatency = 688 * time.Millisecond
	crLatencySource        = "upper end of six production check-run proxy reads of 2026-12-06 07:00Z-09:30Z (Dispatch elapsed minus database time, 281 to 688 ms): it includes some Dispatch time, so it overstates GitHub's own latency"

	crDefaultCheckRuns      = 1
	crDefaultCheckSuites    = 1
	crDefaultCommitStatuses = 0
	crShapeSource           = "not measured: one page of each listing, so a head's read is three answers, as production's verify read lines (requests=3) show"

	crDefaultWithheldCompleteAfter = time.Minute
	crWithheldSource               = "not measured: GitHub finishes a withheld head's run this long after its last webhook, well inside the listener's 10 quiet minutes"
)

// crInputs is every input of the scenario.
type crInputs struct {
	OpenHeads, UnreadHeads, StampedHeads int
	HeldReferenceMin, HeldReferenceMax   int
	VerifyHeadsPerHour                   float64
	MinimumDistinctVerifyPerHour         int
	ReadHeadsPerHour                     float64
	GitHubLatency                        time.Duration
	CheckRuns, CheckSuites               int
	CommitStatuses                       int
	WithheldCompleteAfter                time.Duration
	LatencyInputFile                     string
	LatencyInputSHA256                   string
	LatencyMeasurement                   string
	LatencyInputSource                   string
}

// crShape is the head shape as the fake and the driver use it.
type crShape struct {
	Runs, Suites, Statuses int
}

func (in crInputs) shape() crShape {
	return crShape{Runs: in.CheckRuns, Suites: in.CheckSuites, Statuses: in.CommitStatuses}
}

// register adds the inputs' flags to fs.
func (in *crInputs) register(fs *flag.FlagSet) {
	fs.IntVar(&in.OpenHeads, "open-heads", crDefaultOpenHeads, "open pull_request_heads rows seeded before the second Dispatch starts (must be unread plus stamped)")
	fs.IntVar(&in.UnreadHeads, "unread-heads", crDefaultUnreadHeads, "seeded rows whose ci_read_sha is null: the heads the reconcile pass must read and holds")
	fs.IntVar(&in.StampedHeads, "stamped-heads", crDefaultStampedHeads, "seeded rows whose ci_read_sha is their head_sha")
	fs.IntVar(&in.HeldReferenceMin, "held-heads-reference-min", 469, "measured reconcile heads_held reference minimum; reported only, never a seeded listener count")
	fs.IntVar(&in.HeldReferenceMax, "held-heads-reference-max", 719, "measured reconcile heads_held reference maximum; real retry state derives from unread rows")
	fs.Float64Var(&in.VerifyHeadsPerHour, "verify-heads-per-hour", crDefaultVerifyHeadsPerHour, "settled heads an hour whose webhooks have the listener ask Dispatch to verify them")
	fs.IntVar(&in.MinimumDistinctVerifyPerHour, "min-distinct-verify-heads-per-hour", crDefaultMinimumDistinctVerify, "required distinct actual listener verify-request heads in EACH measured hour, not pushed events or retry lines")
	fs.Float64Var(&in.ReadHeadsPerHour, "read-heads-per-hour", crDefaultReadHeadsPerHour, "heads an hour with a run GitHub finishes and no webhook reports, so the listener asks Dispatch to read them")
	fs.DurationVar(&in.GitHubLatency, "github-latency", crDefaultGitHubLatency, "how long the fake GitHub waits before each check-runs, check-suites and status answer")
	fs.StringVar(&in.LatencyInputFile, "latency-input", "", "measured JSON input with source, measurement and samples[].non_db_ms; github-latency must select a sample")
	fs.IntVar(&in.CheckRuns, "check-runs-per-head", crDefaultCheckRuns, "check runs GitHub holds for each head")
	fs.IntVar(&in.CheckSuites, "check-suites-per-head", crDefaultCheckSuites, "GitHub Actions check suites GitHub holds for each head")
	fs.IntVar(&in.CommitStatuses, "commit-statuses-per-head", crDefaultCommitStatuses, "commit statuses GitHub holds for each head")
	fs.DurationVar(&in.WithheldCompleteAfter, "withheld-complete-after", crDefaultWithheldCompleteAfter, "how long after a withheld head's last webhook GitHub finishes its run, sending no webhook (under 10m)")
}

// check refuses inputs the scenario cannot run on.
func (in *crInputs) check() error {
	switch {
	case in.OpenHeads < 0 || in.UnreadHeads < 0 || in.StampedHeads < 0:
		return fmt.Errorf("-open-heads, -unread-heads and -stamped-heads must be 0 or more, not %d, %d and %d", in.OpenHeads, in.UnreadHeads, in.StampedHeads)
	case in.UnreadHeads+in.StampedHeads != in.OpenHeads:
		return fmt.Errorf("-open-heads (%d) is not -unread-heads (%d) plus -stamped-heads (%d): every open head is one or the other", in.OpenHeads, in.UnreadHeads, in.StampedHeads)
	case in.HeldReferenceMin < 0 || in.HeldReferenceMax < in.HeldReferenceMin:
		return errors.New("-held-heads-reference-min must be nonnegative and at most -held-heads-reference-max")
	case !finite(in.VerifyHeadsPerHour) || in.VerifyHeadsPerHour <= 0 || in.VerifyHeadsPerHour > 36_000:
		return fmt.Errorf("-verify-heads-per-hour must be above 0 and at most 36000, not %v: every window needs a verify request", in.VerifyHeadsPerHour)
	case in.MinimumDistinctVerifyPerHour < 1:
		return errors.New("-min-distinct-verify-heads-per-hour must be positive")
	case !finite(in.ReadHeadsPerHour) || in.ReadHeadsPerHour <= 0 || in.ReadHeadsPerHour > 36_000:
		return fmt.Errorf("-read-heads-per-hour must be above 0 and at most 36000, not %v: every window needs a read request", in.ReadHeadsPerHour)
	case in.GitHubLatency < 0 || in.GitHubLatency > time.Minute:
		return fmt.Errorf("-github-latency must be 0 to 1m, not %s", in.GitHubLatency)
	case in.CheckRuns < 1 || in.CheckRuns > crMaxRuns:
		return fmt.Errorf("-check-runs-per-head must be 1 to %d, not %d", crMaxRuns, in.CheckRuns)
	case in.CheckSuites < 1 || in.CheckSuites > crMaxSuites || in.CheckSuites > in.CheckRuns:
		return fmt.Errorf("-check-suites-per-head must be 1 to %d and at most -check-runs-per-head, not %d", crMaxSuites, in.CheckSuites)
	case in.CommitStatuses < 0 || in.CommitStatuses > crMaxStatuses:
		return fmt.Errorf("-commit-statuses-per-head must be 0 to %d, not %d", crMaxStatuses, in.CommitStatuses)
	case in.WithheldCompleteAfter <= 0 || in.WithheldCompleteAfter >= 10*time.Minute:
		return errors.New("-withheld-complete-after must be above 0 and under 10m: GitHub must finish the run before the listener's first read request")
	}
	if in.LatencyInputFile != "" {
		raw, err := os.ReadFile(in.LatencyInputFile)
		if err != nil {
			return err
		}
		var input struct {
			Source      string `json:"source"`
			Measurement string `json:"measurement"`
			Samples     []struct {
				NonDBMs *float64 `json:"non_db_ms"`
			} `json:"samples"`
		}
		if err := json.Unmarshal(raw, &input); err != nil {
			return fmt.Errorf("-latency-input: %w", err)
		}
		found := false
		for _, sample := range input.Samples {
			if sample.NonDBMs == nil || !finite(*sample.NonDBMs) || *sample.NonDBMs < 0 || *sample.NonDBMs > 60_000 {
				return errors.New("-latency-input contains an invalid non_db_ms sample")
			}
			if time.Duration(*sample.NonDBMs*float64(time.Millisecond)) == in.GitHubLatency {
				found = true
			}
		}
		if input.Source == "" || input.Measurement == "" || !found {
			return errors.New("-latency-input needs source, measurement, and a non_db_ms sample equal to -github-latency; latency is never increased automatically")
		}
		in.LatencyInputSHA256 = crSHA256Hex(raw)
		in.LatencyInputSource, in.LatencyMeasurement = input.Source, input.Measurement
	}
	return nil
}

// crInputLine is one input as the summary prints it.
type crInputLine struct {
	Flag    string `json:"flag"`
	Value   string `json:"value"`
	Default string `json:"default"`
	Source  string `json:"source"`
}

// lines is every input with its value, its default and where the value came from: the default's
// recorded source, or "set by flag" when the run was given another value.
func (in crInputs) lines() []crInputLine {
	line := func(name string, value, def any, source string) crInputLine {
		v, d := fmt.Sprint(value), fmt.Sprint(def)
		if v != d {
			source = "set by flag: not the recorded reading (" + source + ")"
		}
		return crInputLine{Flag: "-" + name, Value: v, Default: d, Source: source}
	}
	return []crInputLine{
		line("open-heads", in.OpenHeads, crDefaultOpenHeads, crHeadsSource),
		line("unread-heads", in.UnreadHeads, crDefaultUnreadHeads, crHeadsSource),
		line("stamped-heads", in.StampedHeads, crDefaultStampedHeads, crHeadsSource),
		line("held-heads-reference-min", in.HeldReferenceMin, 469, crHeldReference),
		line("held-heads-reference-max", in.HeldReferenceMax, 719, crHeldReference),
		line("verify-heads-per-hour", in.VerifyHeadsPerHour, float64(crDefaultVerifyHeadsPerHour), crVerifySource),
		line("min-distinct-verify-heads-per-hour", in.MinimumDistinctVerifyPerHour, crDefaultMinimumDistinctVerify, crVerifySource),
		line("read-heads-per-hour", in.ReadHeadsPerHour, float64(crDefaultReadHeadsPerHour), crReadSource),
		line("github-latency", in.GitHubLatency, crDefaultGitHubLatency, crLatencySource),
		{Flag: "-latency-input", Value: in.LatencyInputFile, Source: in.LatencyInputSource + "; " + in.LatencyMeasurement + "; sha256=" + in.LatencyInputSHA256},
		line("check-runs-per-head", in.CheckRuns, crDefaultCheckRuns, crShapeSource),
		line("check-suites-per-head", in.CheckSuites, crDefaultCheckSuites, crShapeSource),
		line("commit-statuses-per-head", in.CommitStatuses, crDefaultCommitStatuses, crShapeSource),
		line("withheld-complete-after", in.WithheldCompleteAfter, crDefaultWithheldCompleteAfter, crWithheldSource),
	}
}
