package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	upkeepLoopLine       = "dispatch: starting the index upkeep"
	upkeepStartedLine    = "dispatch: index upkeep started"
	upkeepRefusedLine    = "dispatch: index upkeep refused"
	upkeepRebuildLine    = "dispatch: index upkeep rebuild"
	upkeepNoGaugeLine    = "dispatch: index upkeep has no gauge; it starts no rebuild"
	upkeepGaugeFailing   = "dispatch: database gauge failing"
	upkeepStatementBuild = "rebuild"
	coveragePassLine     = "dispatch embedqueue: coverage pass"
)

var upkeepGaugeFields = []string{"busy_cores", "statement_cores", "current_cores", "newest_sample", "sample_age", "free_bytes", "reserve_bytes", "growable_bytes"}

type upkeepStatement struct {
	At        time.Time `json:"at"`
	Pod       string    `json:"pod"`
	Table     string    `json:"table"`
	Statement string    `json:"statement,omitempty"`
	Index     string    `json:"index,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
}

type upkeepRefusals struct {
	Count int               `json:"count"`
	Last  map[string]string `json:"last"`
}

type upkeepGauge struct {
	State        string            `json:"state"`
	At           *time.Time        `json:"at,omitempty"`
	Reading      map[string]string `json:"reading,omitempty"`
	FailingSince string            `json:"failing_since,omitempty"`
	LastError    string            `json:"last_error,omitempty"`
	failingAt    time.Time
}

// coveragePass is one pass of the server's embedding queue over what the copy holds. Repaired counts the
// issues whose stored hash was not that of their present text, each settled or queued to be embedded.
type coveragePass struct {
	At       time.Time `json:"at"`
	Pod      string    `json:"pod"`
	Repaired int64     `json:"repaired"`
}

type upkeepSummary struct {
	Logs             int                        `json:"logs"`
	Pods             []string                   `json:"pods"`
	LoopStartedPods  []string                   `json:"loop_started_pods"`
	RebuilderStarted bool                       `json:"rebuilder_started"`
	Started          []upkeepStatement          `json:"started"`
	Rebuilds         []upkeepStatement          `json:"rebuilds"`
	Refused          map[string]*upkeepRefusals `json:"refused"`
	NoGaugePods      []string                   `json:"no_gauge_pods"`
	Gauge            upkeepGauge                `json:"gauge"`
	CoveragePasses   []coveragePass             `json:"coverage_passes"`
}

func upkeepPodOf(path string) string {
	name := strings.TrimSuffix(filepath.Base(path), ".log")
	for _, prefix := range []string{"final-metrics-", afterHourLogPrefix, swapLogPrefix} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			return rest
		}
	}
	return name
}

func addPod(pods []string, pod string) []string {
	if slices.Contains(pods, pod) {
		return pods
	}
	return append(pods, pod)
}

func (s *upkeepSummary) take(pod string, at time.Time, f map[string]string) {
	if strings.HasPrefix(f["msg"], coveragePassLine) {
		if repaired, err := strconv.ParseInt(f["repaired"], 10, 64); err == nil {
			s.CoveragePasses = append(s.CoveragePasses, coveragePass{At: at, Pod: pod, Repaired: repaired})
		}
		return
	}
	statement := upkeepStatement{At: at, Pod: pod, Table: f["table"], Statement: f["statement"], Index: f["index"], Outcome: f["outcome"]}
	switch f["msg"] {
	case upkeepLoopLine:
		s.LoopStartedPods = addPod(s.LoopStartedPods, pod)
	case upkeepStartedLine:
		s.Started = append(s.Started, statement)
		s.RebuilderStarted = s.RebuilderStarted || f["statement"] == upkeepStatementBuild
	case upkeepRebuildLine:
		s.Rebuilds = append(s.Rebuilds, statement)
	case upkeepRefusedLine:
		r := s.Refused[f["guard"]]
		if r == nil {
			r = &upkeepRefusals{}
			s.Refused[f["guard"]] = r
		}
		r.Count++
		r.Last = map[string]string{}
		for k, v := range f {
			if k != "level" && k != "msg" {
				r.Last[k] = v
			}
		}
	case upkeepNoGaugeLine:
		s.NoGaugePods = addPod(s.NoGaugePods, pod)
	case upkeepGaugeFailing:
		if at.After(s.Gauge.failingAt) {
			s.Gauge.failingAt = at
			s.Gauge.FailingSince = cmp.Or(f["last_good_at"], f["first_pass_at"])
			s.Gauge.LastError = f["last_error"]
		}
	}
	if f["msg"] != upkeepStartedLine && f["msg"] != upkeepRefusedLine {
		return
	}
	reading := map[string]string{}
	for _, k := range upkeepGaugeFields {
		if v, ok := f[k]; ok {
			reading[k] = v
		}
	}
	if len(reading) > 0 && (s.Gauge.At == nil || at.After(*s.Gauge.At)) {
		s.Gauge.At, s.Gauge.Reading = &at, reading
	}
}

func summarizeUpkeep(logs []string) (upkeepSummary, error) {
	s := upkeepSummary{Logs: len(logs), Pods: []string{}, LoopStartedPods: []string{}, Started: []upkeepStatement{}, Rebuilds: []upkeepStatement{},
		Refused: map[string]*upkeepRefusals{}, NoGaugePods: []string{}, CoveragePasses: []coveragePass{}}
	seen := map[string]bool{}
	for _, path := range logs {
		pod := upkeepPodOf(path)
		s.Pods = addPod(s.Pods, pod)
		f, err := openStepLog(path)
		if err != nil {
			return s, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
		for sc.Scan() {
			line := sc.Text()
			key := pod + "\x00" + line
			if (!strings.Contains(line, "index upkeep") && !strings.Contains(line, upkeepGaugeFailing) && !strings.Contains(line, coveragePassLine)) || seen[key] {
				continue
			}
			fields, ok := serverLineFields(line)
			if !ok {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, fields["time"])
			if err != nil {
				continue
			}
			seen[key] = true
			s.take(pod, at.UTC(), fields)
		}
		err = sc.Err()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return s, fmt.Errorf("%s: %w", path, err)
		}
	}
	slices.Sort(s.LoopStartedPods)
	slices.Sort(s.NoGaugePods)
	byTime := func(a, b upkeepStatement) int { return a.At.Compare(b.At) }
	slices.SortStableFunc(s.Started, byTime)
	slices.SortStableFunc(s.Rebuilds, byTime)
	slices.SortStableFunc(s.CoveragePasses, func(a, b coveragePass) int { return a.At.Compare(b.At) })
	switch {
	case !s.Gauge.failingAt.IsZero() && (s.Gauge.At == nil || s.Gauge.failingAt.After(*s.Gauge.At)):
		s.Gauge.State, s.Gauge.At, s.Gauge.Reading = "failing", nil, nil
	case s.Gauge.At != nil:
		s.Gauge.State, s.Gauge.FailingSince, s.Gauge.LastError = "read", "", ""
	default:
		s.Gauge.State = "never_read"
	}
	return s, nil
}

func runUpkeepLinesCommand(args []string) error {
	fs := newCommandFlagSet("upkeep-lines", "-out <file> <pod log>...",
		`Summarizes, from the Dispatch pods' logs of a shape run (each final-metrics-<pod>.log, `+afterHourLogPrefix+`<pod>.log or
`+swapLogPrefix+`<pod>.log of every step, a pod's line read once however many steps followed its log), what the
server's index upkeep did, and writes it to -out: logs; pods; loop_started_pods, each pod that logged
"`+upkeepLoopLine+`"; rebuilder_started, whether a "`+upkeepStartedLine+`" line started a
rebuild; started, each such line (at, pod, table, statement, index), and rebuilds, each "`+upkeepRebuildLine+`"
line (at, pod, table, index, outcome), in time order; refused, by guard, the count of "`+upkeepRefusedLine+`"
lines and the last one's fields; no_gauge_pods, each pod that logged "`+upkeepNoGaugeLine+`";
and gauge, its last state: read (at and reading, the gauge's fields of the last started or refused line that
carries them, `+strings.Join(upkeepGaugeFields, ", ")+`), failing (failing_since, the last
"`+upkeepGaugeFailing+`" line's last_good_at, else its first_pass_at, and last_error) where that line is
later than the last reading, else never_read; and coverage_passes, each "`+coveragePassLine+`"
line that counts what it repaired (at, pod, repaired), in time order. A log line is JSON or logfmt with its own time.`)
	out := fs.String("out", "", "the summary's file (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("-out is required: the summary's file")
	}
	s, err := summarizeUpkeep(fs.Args())
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, s); err != nil {
		return err
	}
	newLogger("upkeep-lines").Printf("wrote %s: %d logs, the loop started in %d pods, %d statements started, %d rebuilds ended, the rebuilder started %t, the gauge %s",
		*out, s.Logs, len(s.LoopStartedPods), len(s.Started), len(s.Rebuilds), s.RebuilderStarted, s.Gauge.State)
	return nil
}
