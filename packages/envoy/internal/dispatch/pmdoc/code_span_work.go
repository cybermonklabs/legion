package pmdoc

import (
	"log/slog"
)

// codeLineReadBudget bounds the work spent reading code span lines back in one render. Each
// parse, including the paragraph head and both CRLF readings, costs 1+floor(sourceBytes/C) units,
// with C=codeLineReadBytes. Long lines therefore spend more of the budget than short ones. Past
// the limit the safe rule replaces the probe; no clock or cache moves that boundary.
//
// Calibration (TestCodeSpanReadCalibration) read 655 probe inputs of the generated procedures and
// the long-line spans 2,000 times each, in six passes on 2-CPU gVisor builds-linux runners at
// GOMAXPROCS=2, two of them over the 12 fixed rows alone. The largest mean per unit was 4,712.5 ns,
// for the one-byte head `|` (9,425 ns a read in 2 units), about twice its median; every other
// input stayed at or below 2,778 ns, and the largest median per unit was 2,205 ns. Each pass reads
// `|` first in a fresh process, which may put the process's first reads and their garbage
// collection on that 2-unit read; that cause is not isolated. B leaves each unit
// 0.5 s / 70,000 = 7,142.9 ns, 1.52 times that largest mean. These are finite calibration figures,
// not a timing bound for every input or machine.
var codeLineReadBudget = 70_000

// codeLineReadBytes is C in the read budget's 1+floor(bytes/C) units. C=1 directly bounds both
// calls and parsed bytes: total units equal reads+bytes, so even one very long line cannot hide
// arbitrarily much parsing behind a single charged read.
const codeLineReadBytes = 1

// codeLineWritingBudget bounds the writings of runs again across the render, with the decision
// pass after each, in units: each costs 1+floor(runBytes/Cw), with Cw=codeLineWritingBytes and
// runBytes the bytes of the run's writing before it. A try of a line ending as it is again
// (codeLineRun.restore) is such a writing. Reads are charged separately. The final safe writing is
// outside this count and happens at most once for each run.
//
// Calibration in a 2-CPU gVisor pod at GOMAXPROCS=2 timed each writing of a run with the decision
// pass after it, less the time inside Go's reader there, which the read budget counts: 529,652
// passes of the generated procedures and of the long-line spans once, then the slowest of them and
// a seeded sample of 2,000 more inputs again, 2,000 times for each short run and 3 and 10 times
// for each 1 MiB span. With Cw=1024 the largest mean per unit was 48.231 us, for a 1,048,094-byte
// run of `- ` lines of 1 KB with CRLF in a footnote, 49.4 ms in 1,024 units; the largest for a
// short run was 26.236 us in one unit. W leaves each unit 0.25 s / 2,591 = 96.49 us, twice the
// largest mean per unit, for the same variance between machines as the read budget's. These are
// finite calibration figures, not a timing bound for every input or machine.
var codeLineWritingBudget = 2_591

// codeLineWritingBytes is Cw in the writing budget's 1+floor(runBytes/Cw) units: a short run's
// writing and decision pass cost about what 1 KB of a long run's do.
const codeLineWritingBytes = 1024

// codeLinePosition locates a decision in the render. run counts runs across both writings of a
// browser-only empty code block and all bodies of an exchange; lineBreak is -1 for a whole run.
type codeLinePosition struct {
	run, lineBreak, offset int
}

type codeLineLimit struct {
	kind string
	at   codeLinePosition
}

// codeLineWork records all reads and rewritings of this render, and the first operation that
// would exceed a limit. All runs share it; a stopped rendering makes no further probe reads.
type codeLineWork struct {
	readUnits, reads, bytes, writingUnits, writings, runs int
	spent                                                 bool
	limit                                                 codeLineLimit
}

// spendCodeLineWork charges before work. A failed charge changes no count, records where it
// stopped, and warns once; every later decision in this render uses the safe rule.
func (r *renderer) spendCodeLineWork(spent *int, units, budget int, what string, at codeLinePosition) bool {
	work := r.codeWork
	if !work.spent && units <= budget-*spent {
		*spent += units
		return true
	}
	if !work.spent {
		work.spent = true
		work.limit = codeLineLimit{kind: what, at: at}
		slog.Warn("pmdoc: code span decision budget reached; using the safe line-ending rule",
			"bound", what, "read_units", work.readUnits, "read_budget", codeLineReadBudget,
			"reads", work.reads, "bytes", work.bytes, "writing_units", work.writingUnits,
			"writings", work.writings, "writing_budget", codeLineWritingBudget,
			"run", at.run, "break", at.lineBreak, "offset", at.offset)
	}
	return false
}

// spendCodeLineWriting spends the units of a writing again of a run whose writing before it holds
// runBytes bytes, with the decision pass after it, before it is written.
func (r *renderer) spendCodeLineWriting(runBytes int) {
	at := codeLinePosition{run: r.codeWork.runs - 1, lineBreak: -1, offset: r.b.Len() - runBytes}
	if r.spendCodeLineWork(&r.codeWork.writingUnits, 1+runBytes/codeLineWritingBytes, codeLineWritingBudget, "writings", at) {
		r.codeWork.writings++
	}
}

// read spends the units of a read of source bytes, or reports false once too few are left.
func (p *codeLineProbe) read(source int) bool {
	if !p.render.spendCodeLineWork(&p.render.codeWork.readUnits, 1+source/codeLineReadBytes, codeLineReadBudget, "reads", p.position) {
		return false
	}
	p.render.codeWork.reads++
	p.render.codeWork.bytes += source
	return true
}
