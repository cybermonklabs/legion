package specgraph

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	maxOutput   = 64 << 10
	outputStart = 4 << 10
	outputEnd   = maxOutput - outputStart
)

type TestOutcome struct {
	Package, Test, Outcome, Output string
}

type event struct {
	Action, Package, Test, Output, OutputType string
}

type run struct {
	outcome TestOutcome
	ends    int
	lines   endKinds
	counted bool
	overlap bool
	size    int
	start   []byte
	end     []byte
	pkg     *pkgRun
}

type pkgRun struct {
	ended bool
	line  []byte
	open  bool
	frame bool
	keep  int
	owner *run
}

func (p *pkgRun) output(out string, frame bool, owner *run) {
	if out == "" {
		return
	}
	if p.open && p.frame != frame {
		p.open = false
	}
	for {
		text, rest, ended := strings.Cut(out, "\n")
		switch {
		case !p.open && ended:
			p.read(text, owner)
		case !p.open:
			p.open, p.frame, p.owner = true, frame, owner
			p.keep = p.lineKeep(owner)
			p.line = append(p.line[:0], text[:min(len(text), p.keep)]...)
		default:
			p.line = append(p.line, text[:min(len(text), p.keep-len(p.line))]...)
			if ended {
				p.open = false
				p.read(string(p.line), p.owner)
			}
		}
		if !ended || rest == "" {
			return
		}
		out = rest
	}
}

func (p *pkgRun) read(line string, owner *run) {
	if owner != nil {
		owner.lines |= endLine(line, owner.outcome.Test)
	}
}

func (p *pkgRun) lineKeep(owner *run) int {
	if owner == nil {
		return 0
	}
	return len("--- PASS: ") + len(owner.outcome.Test) + len(" (")
}

type endKinds uint8

const (
	passEnd endKinds = 1 << iota
	failEnd
	skipEnd
)

func endKind(action string) endKinds {
	switch action {
	case "pass":
		return passEnd
	case "fail":
		return failEnd
	case "skip":
		return skipEnd
	}
	return 0
}

func endLine(out, name string) endKinds {
	rest, ok := strings.CutPrefix(out, "--- ")
	if !ok {
		return 0
	}
	kind, rest, ok := strings.Cut(rest, ": ")
	if rest, found := strings.CutPrefix(rest, name); !ok || !found || !strings.HasPrefix(rest, " (") {
		return 0
	}
	switch kind {
	case "PASS":
		return passEnd
	case "FAIL":
		return failEnd
	case "SKIP":
		return skipEnd
	}
	return 0
}

type nameRuns struct {
	latest *run
	open   int
}

func (r *run) write(out string) {
	r.size += len(out)
	n := min(outputStart-len(r.start), len(out))
	r.start = append(r.start, out[:n]...)
	r.end = append(r.end, out[n:]...)
	if len(r.end) > 2*outputEnd {
		r.end = append(r.end[:0], r.end[len(r.end)-outputEnd:]...)
	}
}

func (r *run) output() string {
	if r.size <= maxOutput {
		return string(r.start) + string(r.end)
	}
	start := r.start
	last := len(start) - 1
	for last > 0 && !utf8.RuneStart(start[last]) {
		last--
	}
	if !utf8.FullRune(start[last:]) {
		start = start[:last]
	}
	end := r.end[len(r.end)-outputEnd:]
	for len(end) > 0 && !utf8.RuneStart(end[0]) {
		end = end[1:]
	}
	return fmt.Sprintf("%s\n[The middle of the output is cut here: %d of its %d bytes.]\n%s", start, r.size-len(start)-len(end), r.size, end)
}

func ReadGoTestJSON(r io.Reader) ([]TestOutcome, error) {
	var runs []*run
	names := map[[2]string]*nameRuns{}
	packages := map[string]*pkgRun{}
	framed := false
	decoder := json.NewDecoder(r)
	for {
		var e event
		if err := decoder.Decode(&e); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("specgraph: the go test report holds no event at byte %d: %w", decoder.InputOffset(), err)
		}
		if e.Action == "" {
			return nil, fmt.Errorf("specgraph: the go test report holds no event at byte %d: a value with no Action", decoder.InputOffset())
		}
		frame := e.OutputType == "frame"
		framed = framed || frame
		p := packages[e.Package]
		if p == nil || (e.Test == "" && e.Action == "start") {
			p = &pkgRun{}
			packages[e.Package] = p
		}
		if e.Test == "" {
			switch e.Action {
			case "output":
				p.output(e.Output, frame, nil)
			case "pass", "fail", "skip":
				p.ended = true
				delete(packages, e.Package)
			}
			continue
		}
		top, _, sub := strings.Cut(e.Test, "/")
		key := [2]string{e.Package, top}
		name := names[key]
		if e.Action == "run" && !sub {
			if name == nil {
				name = &nameRuns{}
				names[key] = name
			}
			this := &run{outcome: TestOutcome{Package: e.Package, Test: top}, pkg: p}
			if name.open > 0 {
				name.latest.overlap = true
				this.overlap = true
			}
			name.open++
			name.latest = this
			runs = append(runs, this)
			continue
		}
		if e.Action == "output" {
			var owner *run
			if frame && !sub && name != nil {
				owner = name.latest
			}
			p.output(e.Output, frame, owner)
		}
		if name == nil {
			continue
		}
		this := name.latest
		switch e.Action {
		case "output":
			this.write(e.Output)
		case "pass", "fail", "skip":
			if !sub {
				this.ends++
				this.counted = this.lines&endKind(e.Action) != 0
				this.outcome.Outcome = e.Action
				name.open = max(name.open-1, 0)
			}
		}
	}
	if len(runs) > 0 && !framed {
		return nil, errors.New("specgraph: the go test report holds a run of a test and no frame, as a converter of a Go before 1.27 writes: the report needs Go 1.27 or later")
	}
	outcomes := make([]TestOutcome, 0, len(runs))
	for _, this := range runs {
		if !this.pkg.ended || this.ends != 1 || !this.counted || this.overlap {
			this.outcome.Outcome = "could_not_run"
		}
		this.outcome.Output = this.output()
		outcomes = append(outcomes, this.outcome)
	}
	return outcomes, nil
}
