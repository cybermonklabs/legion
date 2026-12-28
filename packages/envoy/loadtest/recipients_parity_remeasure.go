package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	parityFigureWrites       = "writes"
	parityFigureAnswers      = "answers"
	parityLatencyInvalid     = "invalid"
	parityLatencyMissing     = "missing"
	parityLatencyUnconfirmed = "unconfirmed"
)

var parityAnswersRoutes = []routeKey{{"GET", "/api/v1/agents/{session_id}/answers"}, {"GET", "/api/v2/agents/{session_id}/answers"}}

type parityRemeasureRow struct {
	Family           string
	BaseP95, BaseP99 []int64
	HeadP95, HeadP99 []int64
	Pass             bool
}

func parityRemeasure(figure string, base, head []latencyLog) []parityRemeasureRow {
	in := func(k routeKey) bool {
		if figure == parityFigureAnswers {
			return slices.Contains(parityAnswersRoutes, k)
		}
		return slices.Contains(parityWriteMethods, k.method)
	}
	families := map[routeKey]bool{}
	for _, l := range append(slices.Clone(base), head...) {
		for k := range l.routes {
			if in(k) {
				families[k] = true
			}
		}
	}
	var out []parityRemeasureRow
	for _, k := range slices.SortedFunc(maps.Keys(families), func(a, b routeKey) int { return strings.Compare(a.String(), b.String()) }) {
		row := parityRemeasureRow{Family: k.String()}
		held := true
		read := func(logs []latencyLog, p95, p99 *[]int64) {
			for _, l := range logs {
				rl := l.routes[k]
				if rl == nil || len(rl.elapsed) == 0 {
					held = false
					continue
				}
				*p95 = append(*p95, nearestRank(rl.elapsed, 95))
				*p99 = append(*p99, nearestRank(rl.elapsed, 99))
			}
		}
		read(base, &row.BaseP95, &row.BaseP99)
		read(head, &row.HeadP95, &row.HeadP99)
		row.Pass = held && slices.Min(row.HeadP95) <= slices.Max(row.BaseP95) && slices.Min(row.HeadP99) <= slices.Max(row.BaseP99)
		out = append(out, row)
	}
	return out
}

func writeRemeasure(w io.Writer, figure string, rows []parityRemeasureRow) error {
	fmt.Fprintf(w, "figure %s measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest\n", figure)
	var failed []string
	for _, r := range rows {
		verdict := "pass"
		if !r.Pass {
			verdict = "FAIL"
			failed = append(failed, r.Family)
		}
		fmt.Fprintf(w, "  %s: base p95 %v p99 %v; head p95 %v p99 %v; %s\n", r.Family, r.BaseP95, r.BaseP99, r.HeadP95, r.HeadP99, verdict)
	}
	switch {
	case len(rows) == 0:
		fmt.Fprintln(w, "FAIL: the runs hold no request of the figure")
		return fmt.Errorf("figure %s: the runs hold no request of it", figure)
	case len(failed) > 0:
		fmt.Fprintf(w, "FAIL: %s\n", strings.Join(failed, ", "))
		return fmt.Errorf("figure %s fails: %s", figure, strings.Join(failed, ", "))
	}
	fmt.Fprintln(w, "PASS")
	return nil
}

func readStepLatencies(dirs []string) ([]latencyLog, error) {
	var out []latencyLog
	for _, dir := range dirs {
		var meta struct {
			WindowStart time.Time `json:"window_start"`
		}
		if err := readJSONFile(filepath.Join(dir, "meta.json"), &meta); err != nil {
			return nil, fmt.Errorf("step %s: %w", dir, err)
		}
		l, err := readParityLatency(parityStep{Dir: dir, WindowStart: meta.WindowStart})
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

type parityLatencyJudgment struct {
	Version             int                        `json:"version"`
	Base                string                     `json:"base"`
	Head                string                     `json:"head"`
	Rate                string                     `json:"rate"`
	Window              string                     `json:"window"`
	Figure              string                     `json:"figure"`
	SourceRevision      string                     `json:"source_revision"`
	PriorClassification string                     `json:"prior_classification"`
	OriginalEvidence    []string                   `json:"original_evidence"`
	EvidenceSizes       map[string]int64           `json:"evidence_sizes"`
	Report              string                     `json:"report"`
	Families            []parityLatencyFamilyState `json:"families"`
	Verdict             string                     `json:"verdict"`
}

type parityLatencyFamilyState struct {
	Family      string              `json:"family"`
	Initial     string              `json:"initial"`
	InitialHead *parityPercentiles  `json:"initial_head"`
	Trigger     *parityPercentiles  `json:"trigger"`
	Samples     *parityRemeasureRow `json:"samples"`
	Unresolved  string              `json:"unresolved"`
	Verdict     string              `json:"verdict"`
}

type parityLatencyJudgeOptions struct {
	figure, base, head, rate, window, source, initial, report, parity, answers, out string
}

type parityLatencyObservation struct {
	Family     string
	Head       *parityPercentiles
	Samples    *parityRemeasureRow
	Unresolved string
}

func parityLatencyLimits(figure string) (int64, int64) {
	if figure == parityFigureAnswers {
		return latencyP95LimitMs, latencyP99LimitMs
	}
	return parityWriteP95LimitMs, parityWriteP99LimitMs
}

func parityLatencyFamily(figure, family string) bool {
	method, route, ok := strings.Cut(family, " ")
	if !ok || !strings.HasPrefix(route, "/") || strings.ContainsAny(route, " \t\r\n") {
		return false
	}
	if figure == parityFigureAnswers {
		return slices.Contains(parityAnswersRoutes, routeKey{method, route})
	}
	return slices.Contains(parityWriteMethods, method)
}

func parityLatencyAbsolute(figure string, p *parityPercentiles) string {
	if p == nil {
		return parityLatencyUnjudged
	}
	p95, p99 := parityLatencyLimits(figure)
	if p.P95 > p95 || p.P99 > p99 {
		return parityLatencyOver
	}
	return parityLatencyWithin
}

func validParityPercentiles(p *parityPercentiles) bool {
	return p == nil || p.Count > 0 && p.P95 >= 0 && p.P99 >= p.P95
}

func parityLatencyRawPass(r parityRemeasureRow) bool {
	return slices.Min(r.HeadP95) <= slices.Max(r.BaseP95) && slices.Min(r.HeadP99) <= slices.Max(r.BaseP99)
}

func validParityRemeasureRow(r parityRemeasureRow) bool {
	if len(r.BaseP95) != 3 || len(r.BaseP99) != 3 || len(r.HeadP95) != 3 || len(r.HeadP99) != 3 {
		return false
	}
	for i := range 3 {
		if r.BaseP95[i] < 0 || r.BaseP99[i] < r.BaseP95[i] || r.HeadP95[i] < 0 || r.HeadP99[i] < r.HeadP95[i] {
			return false
		}
	}
	return r.Pass == parityLatencyRawPass(r)
}

func parityLatencySampleTrigger(figure string, r parityRemeasureRow) *parityPercentiles {
	for i := range r.HeadP95 {
		p := &parityPercentiles{Count: 1, P95: r.HeadP95[i], P99: r.HeadP99[i]}
		if parityLatencyAbsolute(figure, p) == parityLatencyOver {
			return p
		}
	}
	return nil
}

func parityLatencyFamilyVerdict(f parityLatencyFamilyState) string {
	if f.Unresolved != "" {
		return parityLatencyUnjudged
	}
	if f.Samples != nil {
		if f.Trigger == nil || f.Samples.Pass {
			return "pass"
		}
		return "fail"
	}
	if f.Trigger != nil {
		return parityLatencyOver
	}
	if f.Initial == parityLatencyWithin {
		return "pass"
	}
	return parityLatencyUnjudged
}

func (j *parityLatencyJudgment) verdict() string {
	verdict := "pass"
	if len(j.Families) == 0 {
		return parityLatencyUnjudged
	}
	for _, f := range j.Families {
		switch f.Verdict {
		case "fail":
			return "fail"
		case parityLatencyOver:
			verdict = parityLatencyOver
		case parityLatencyUnjudged:
			if verdict == "pass" {
				verdict = parityLatencyUnjudged
			}
		}
	}
	return verdict
}

func readParityLatencyJSON(path string, value any, strict bool) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(b)) == 0 || bytes.TrimSpace(b)[0] != '{' {
		return fmt.Errorf("%s: expected one whole JSON object", path)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if strict {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			return err
		}
		for _, name := range []string{"version", "base", "head", "rate", "window", "figure", "source_revision", "prior_classification", "original_evidence", "evidence_sizes", "report", "families", "verdict"} {
			if len(fields[name]) == 0 || string(fields[name]) == "null" {
				return fmt.Errorf("%s: saved classification lacks %s", path, name)
			}
		}
		var families []map[string]json.RawMessage
		if err := json.Unmarshal(fields["families"], &families); err != nil {
			return err
		}
		for _, family := range families {
			for _, name := range []string{"family", "initial", "initial_head", "trigger", "samples", "unresolved", "verdict"} {
				if len(family[name]) == 0 || name == "unresolved" && bytes.Equal(bytes.TrimSpace(family[name]), []byte("null")) {
					return fmt.Errorf("%s: saved family lacks %s", path, name)
				}
			}
			if string(family["samples"]) != "null" {
				var sample map[string]json.RawMessage
				if err := json.Unmarshal(family["samples"], &sample); err != nil {
					return err
				}
				for _, cell := range []string{"Family", "BaseP95", "BaseP99", "HeadP95", "HeadP99", "Pass"} {
					if len(sample[cell]) == 0 || string(sample[cell]) == "null" {
						return fmt.Errorf("%s: saved comparative samples lack %s", path, cell)
					}
				}
				for _, cell := range []string{"BaseP95", "BaseP99", "HeadP95", "HeadP99"} {
					var values []json.RawMessage
					if err := json.Unmarshal(sample[cell], &values); err != nil || len(values) != 3 {
						return fmt.Errorf("%s: saved comparative samples have invalid %s", path, cell)
					}
					for _, v := range values {
						if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
							return fmt.Errorf("%s: saved comparative samples have a null %s element", path, cell)
						}
					}
				}
			}
			for _, name := range []string{"initial_head", "trigger"} {
				if string(family[name]) == "null" {
					continue
				}
				var sample map[string]json.RawMessage
				if err := json.Unmarshal(family[name], &sample); err != nil {
					return err
				}
				for _, cell := range []string{"count", "p95_ms", "p99_ms"} {
					if len(sample[cell]) == 0 || string(sample[cell]) == "null" {
						return fmt.Errorf("%s: saved %s lacks %s", path, name, cell)
					}
				}
			}
		}
		d.DisallowUnknownFields()
	}
	if err := d.Decode(value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("%s: expected one whole JSON object", path)
	}
	return nil
}

func validateParityLatencyJudgment(j parityLatencyJudgment, o parityLatencyJudgeOptions) error {
	if j.Version != 1 || j.Base != o.base || j.Head != o.head || j.Rate != o.rate || j.Window != o.window || j.Figure != o.figure ||
		!regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(j.SourceRevision) || j.Families == nil || j.OriginalEvidence == nil || j.EvidenceSizes == nil {
		return errors.New("saved latency classification has an invalid version or base/head/rate/window/figure identity")
	}
	for path, size := range j.EvidenceSizes {
		if path == "" || size <= 0 {
			return errors.New("saved latency classification has an invalid evidence reference")
		}
	}
	for _, path := range j.OriginalEvidence {
		if j.EvidenceSizes[path] <= 0 {
			return errors.New("saved latency classification lacks an original evidence reference")
		}
	}
	if j.Report != "" && j.EvidenceSizes[j.Report] <= 0 {
		return errors.New("saved latency classification lacks its comparative evidence reference")
	}
	seen := map[string]bool{}
	for _, f := range j.Families {
		if !parityLatencyFamily(j.Figure, f.Family) || seen[f.Family] || !validParityPercentiles(f.InitialHead) || !validParityPercentiles(f.Trigger) ||
			f.Initial != parityLatencyAbsolute(j.Figure, f.InitialHead) ||
			f.Unresolved != "" && f.Unresolved != parityLatencyInvalid && f.Unresolved != parityLatencyMissing && f.Unresolved != parityLatencyUnconfirmed {
			return fmt.Errorf("invalid saved latency classification for %q", f.Family)
		}
		seen[f.Family] = true
		if f.Trigger != nil && parityLatencyAbsolute(j.Figure, f.Trigger) != parityLatencyOver ||
			f.Initial == parityLatencyOver && f.Trigger == nil {
			return fmt.Errorf("invalid saved latency breach for %s", f.Family)
		}
		if f.Samples != nil && (f.Samples.Family != f.Family || !validParityRemeasureRow(*f.Samples) ||
			parityLatencySampleTrigger(j.Figure, *f.Samples) != nil && f.Trigger == nil) {
			return fmt.Errorf("invalid saved latency samples for %s", f.Family)
		}
		if f.Verdict != parityLatencyFamilyVerdict(f) {
			return fmt.Errorf("invalid saved latency verdict for %s", f.Family)
		}
	}
	if j.Verdict != j.verdict() {
		return errors.New("saved latency classification has an invalid verdict")
	}
	return nil
}

func readParityRemeasureReport(path, figure string) ([]parityLatencyObservation, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	header := fmt.Sprintf("figure %s measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest", figure)
	if len(lines) < 2 || lines[0] != header {
		return nil, fmt.Errorf("%s: invalid raw comparative report", path)
	}
	familyPattern := regexp.MustCompile(`^  ([A-Z]+ /[^ ]+):`)
	rowPattern := regexp.MustCompile(`^  ([A-Z]+ /[^ ]+): base p95 \[([0-9 -]*)\] p99 \[([0-9 -]*)\]; head p95 \[([0-9 -]*)\] p99 \[([0-9 -]*)\]; (pass|FAIL)$`)
	var out []parityLatencyObservation
	var failed []string
	seen := map[string]int{}
	footer := ""
	confirmed := true
	for _, line := range lines[1:] {
		if line == "PASS" || strings.HasPrefix(line, "FAIL: ") {
			if footer != "" {
				confirmed = false
			}
			footer = line
			continue
		}
		if footer != "" {
			confirmed = false
		}
		family := familyPattern.FindStringSubmatch(line)
		if family == nil || !parityLatencyFamily(figure, family[1]) {
			confirmed = false
			continue
		}
		name := family[1]
		if at, duplicate := seen[name]; duplicate {
			out[at] = parityLatencyObservation{Family: name, Unresolved: parityLatencyInvalid}
			confirmed = false
			continue
		}
		seen[name] = len(out)
		observation := parityLatencyObservation{Family: name, Unresolved: parityLatencyInvalid}
		m := rowPattern.FindStringSubmatch(line)
		if m != nil {
			row := parityRemeasureRow{Family: name, Pass: m[6] == "pass"}
			if !row.Pass {
				failed = append(failed, name)
			}
			valid := true
			for i, target := range []*[]int64{&row.BaseP95, &row.BaseP99, &row.HeadP95, &row.HeadP99} {
				for _, text := range strings.Fields(m[i+2]) {
					n, err := strconv.ParseInt(text, 10, 64)
					if err != nil {
						valid = false
						break
					}
					*target = append(*target, n)
				}
			}
			if valid && validParityRemeasureRow(row) {
				observation.Samples = &row
				observation.Unresolved = ""
			}
		} else {
			confirmed = false
		}
		out = append(out, observation)
	}
	want := "PASS"
	if len(failed) > 0 {
		want = "FAIL: " + strings.Join(failed, ", ")
	}
	if !confirmed || footer != want {
		for i := range out {
			if out[i].Unresolved == "" {
				out[i].Unresolved = parityLatencyUnconfirmed
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no recognized comparative family", path)
	}
	return out, nil
}

func initialParityLatencyRows(o parityLatencyJudgeOptions) ([]parityLatencyObservation, error) {
	if o.answers != "" {
		return readParityAnswersReport(o.answers)
	}
	if o.parity == "" {
		return nil, nil
	}
	var report struct {
		Latency *[]json.RawMessage `json:"latency"`
	}
	if err := readParityLatencyJSON(o.parity, &report, false); err != nil {
		return nil, err
	}
	if report.Latency == nil {
		return nil, errors.New("initial parity report has no latency array")
	}
	var out []parityLatencyObservation
	seen := map[string]int{}
	for _, raw := range *report.Latency {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, fmt.Errorf("%s: invalid original row: %w", o.parity, err)
		}
		var family string
		if err := json.Unmarshal(fields["family"], &family); err != nil || !parityLatencyFamily(o.figure, family) {
			return nil, fmt.Errorf("%s: unrecognized original family %q", o.parity, family)
		}
		if at, duplicate := seen[family]; duplicate {
			out[at] = parityLatencyObservation{Family: family, Unresolved: parityLatencyInvalid}
			continue
		}
		seen[family] = len(out)
		observation := parityLatencyObservation{Family: family, Unresolved: parityLatencyInvalid}
		var row parityLatency
		valid := json.Unmarshal(raw, &row) == nil
		for _, side := range []string{"base", "head"} {
			sample, present := fields[side]
			if !present {
				valid = false
				continue
			}
			if bytes.Equal(bytes.TrimSpace(sample), []byte("null")) {
				continue
			}
			var cells map[string]json.RawMessage
			if err := json.Unmarshal(sample, &cells); err != nil {
				valid = false
				continue
			}
			for _, name := range []string{"count", "p95_ms", "p99_ms"} {
				if len(cells[name]) == 0 || bytes.Equal(bytes.TrimSpace(cells[name]), []byte("null")) {
					valid = false
				}
			}
		}
		if valid && validParityPercentiles(row.Base) && validParityPercentiles(row.Head) &&
			row.Verdict == parityLatencyAbsolute(o.figure, row.Head) {
			observation.Head = row.Head
			observation.Unresolved = ""
		}
		out = append(out, observation)
	}
	return out, nil
}

func readParityAnswersReport(path string) ([]parityLatencyObservation, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []parityLatencyObservation
	seen := map[string]int{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		cells := strings.Split(sc.Text(), "|")
		if len(cells) < 2 {
			continue
		}
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		family := cells[1]
		if !parityLatencyFamily(parityFigureAnswers, family) {
			continue
		}
		if at, duplicate := seen[family]; duplicate {
			out[at] = parityLatencyObservation{Family: family, Unresolved: parityLatencyInvalid}
			continue
		}
		seen[family] = len(out)
		observation := parityLatencyObservation{Family: family, Unresolved: parityLatencyInvalid}
		if len(cells) == 19 {
			var values [3]int64
			valid := true
			for i, index := range []int{2, 4, 5} {
				n, err := strconv.ParseInt(strings.ReplaceAll(cells[index], ",", ""), 10, 64)
				if err != nil {
					valid = false
					break
				}
				values[i] = n
			}
			p := &parityPercentiles{Count: int(values[0]), P95: values[1], P99: values[2]}
			reasons := latencyLimitReasons(nil, p.P95, p.P99)
			want := "pass"
			if len(reasons) > 0 {
				want = "FAIL: " + strings.Join(reasons, "; ")
			}
			if valid && validParityPercentiles(p) && cells[17] == want {
				observation.Head = p
				observation.Unresolved = ""
			}
		}
		out = append(out, observation)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no answers measurement", path)
	}
	return out, nil
}

func (j *parityLatencyJudgment) family(name string) *parityLatencyFamilyState {
	at := slices.IndexFunc(j.Families, func(f parityLatencyFamilyState) bool { return f.Family == name })
	if at < 0 {
		j.Families = append(j.Families, parityLatencyFamilyState{Family: name, Initial: parityLatencyUnjudged})
		at = len(j.Families) - 1
	}
	return &j.Families[at]
}

func (j *parityLatencyJudgment) observe(observation parityLatencyObservation) {
	f := j.family(observation.Family)
	if observation.Head != nil {
		if f.Unresolved == parityLatencyUnconfirmed {
			f.Samples = nil
		}
		if f.InitialHead == nil {
			f.InitialHead = observation.Head
			f.Initial = parityLatencyAbsolute(j.Figure, observation.Head)
		}
		if f.Trigger == nil && parityLatencyAbsolute(j.Figure, observation.Head) == parityLatencyOver {
			f.Trigger = observation.Head
			f.Samples = nil
		}
	}
	if observation.Samples != nil {
		f.Samples = observation.Samples
		if f.Trigger == nil {
			f.Trigger = parityLatencySampleTrigger(j.Figure, *observation.Samples)
		}
	}
	if observation.Unresolved != "" {
		f.Unresolved = observation.Unresolved
		if observation.Samples == nil {
			f.Samples = nil
		}
	} else if observation.Head != nil || observation.Samples != nil {
		f.Unresolved = ""
	}
	f.Verdict = parityLatencyFamilyVerdict(*f)
}

func runParityLatencyJudgment(stdout io.Writer, o parityLatencyJudgeOptions) error {
	sha := regexp.MustCompile(`^[0-9a-f]{40}$`)
	rate, err := strconv.ParseFloat(o.rate, 64)
	if o.figure != parityFigureWrites && o.figure != parityFigureAnswers || !sha.MatchString(o.base) || !sha.MatchString(o.head) ||
		!sha.MatchString(o.source) || err != nil || !finite(rate) || rate <= 0 || rate > 1 || o.out == "" {
		return errors.New("-judge-latency needs writes|answers, full base/head/source revisions, a rate in (0,1], and -out")
	}
	if o.parity != "" && o.figure != parityFigureWrites || o.answers != "" && o.figure != parityFigureAnswers {
		return errors.New("use the figure's original evidence")
	}
	for _, input := range []string{o.initial, o.report, o.parity, o.answers} {
		if input == "" {
			continue
		}
		a, _ := filepath.Abs(input)
		b, _ := filepath.Abs(o.out)
		inInfo, inErr := os.Stat(input)
		outInfo, outErr := os.Stat(o.out)
		if a == b || inErr == nil && outErr == nil && os.SameFile(inInfo, outInfo) {
			return errors.New("-out must not overwrite latency evidence")
		}
	}
	if _, err := os.Lstat(o.out); err == nil {
		return errors.New("-out already exists; pass it as -latency-initial and write the new judgment to another file")
	} else if !os.IsNotExist(err) {
		return err
	}
	j := parityLatencyJudgment{Version: 1, Base: o.base, Head: o.head, Rate: o.rate, Window: o.window,
		Figure: o.figure, SourceRevision: o.source, OriginalEvidence: []string{}, EvidenceSizes: map[string]int64{}, Families: []parityLatencyFamilyState{}}
	if o.initial != "" {
		j = parityLatencyJudgment{}
		if err := readParityLatencyJSON(o.initial, &j, true); err != nil {
			return err
		}
		if err := validateParityLatencyJudgment(j, o); err != nil {
			return err
		}
		j.PriorClassification = o.initial
		j.SourceRevision = o.source
	}
	if o.initial == "" || o.parity != "" || o.answers != "" {
		rows, err := initialParityLatencyRows(o)
		if err != nil {
			return err
		}
		for _, path := range []string{o.parity, o.answers} {
			if path != "" && !slices.Contains(j.OriginalEvidence, path) {
				j.OriginalEvidence = append(j.OriginalEvidence, path)
			}
			if path != "" {
				info, err := os.Stat(path)
				if err != nil {
					return err
				}
				j.EvidenceSizes[path] = info.Size()
			}
		}
		for _, observation := range rows {
			j.observe(observation)
		}
	}
	if o.report != "" {
		rows, err := readParityRemeasureReport(o.report, o.figure)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, observation := range rows {
			seen[observation.Family] = true
			j.observe(observation)
		}
		for _, f := range j.Families {
			if !seen[f.Family] {
				j.observe(parityLatencyObservation{Family: f.Family, Unresolved: parityLatencyMissing})
			}
		}
		j.Report = o.report
		info, err := os.Stat(o.report)
		if err != nil {
			return err
		}
		j.EvidenceSizes[o.report] = info.Size()
	}
	slices.SortFunc(j.Families, func(a, b parityLatencyFamilyState) int { return strings.Compare(a.Family, b.Family) })
	j.Verdict = j.verdict()
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(o.out), "."+filepath.Base(o.out)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), o.out); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "figure %s conditional judgment: %s (%s)\n", o.figure, j.Verdict, o.out)
	if j.Verdict == "fail" {
		return fmt.Errorf("figure %s fails its conditional latency rule", o.figure)
	}
	for _, f := range j.Families {
		if f.Unresolved != "" {
			return fmt.Errorf("figure %s has unresolved evidence for %s; valid family obligations were saved", o.figure, f.Family)
		}
	}
	return nil
}
