package pgmigrate

import (
	"strings"
	"testing"
)

// Reading a run of {op_chars} costs the run's length once, not once per byte of it. Flex asks
// {operator} and {xcstart} about every byte of such a run while their actions take one or two
// bytes of it at a time (yyless), so a reading that measures the run on every byte measures it
// once per byte of itself, and the cost is the text's length squared. opRun's two readers hold
// the run last measured, which is what keeps it linear: opRunTo answers from it for every
// position inside the run, and opRunAt for every position inside it the run's stop has not
// passed. Merging the two leaves a reading that is green on every other test in this package and
// reads thousands of times the length of a text pg_stat_activity can hold, which the counts below
// are what bound.
//
// What this test reads is the work itself - every byte a scan asked isOpChar about, which is
// where <xc>'s own matchOpChar probes enter the count too, plus what each of measureOpRun's two
// searches and two backward loops read - and not the time that work took. A time is a statement
// about the machine: a bound on the ratio between two sizes that linear code keeps near 10 was
// passed by linear code under load, and a wall-clock ceiling beside it failed every run under
// -race while the code was right. A count cannot do either, and the counts below are the same on
// any machine.
//
// What the count does not see, said here and nowhere else, since the two hooks point at this
// header for it: a scan that asks isOpChar nothing. An inline byte test over the run's extent, or
// a strings call that answers the same question, is work this test charges nobody for - measured,
// a re-scan written as an inline loop READS about 13,110 times the text's length, as the same
// work written through isOpChar does, and this test COUNTED it at 4.40, the figure the run below
// read without it when that was measured. The hooks are where a scan written the way this file
// writes them is counted, not a proof that no other scan exists.
//
// The three texts are the three shapes the reading has. "+-" is one run measured once and then
// answered from; "/*+*/" opens a comment at the start of each run, so each is measured afresh;
// and "+/**/" opens one inside a run, which is the shape that takes measureOpRun's reuse branch,
// where the extent is taken from the run before it and only the searches run again. Each count
// below is this reading's own passes over those bytes, so it is the same on every machine and
// every run, and each bound is the measurement with room above it:
//
//	+-      655,358 bytes over 65,536  10.00 times its length
//	/*+*/   262,160 bytes over 65,535   4.00
//	+/**/   262,140 bytes over 65,535   4.00
//
// The two texts with a comment read 4.80 and 4.40 times their length while the driver asked every
// rule of <xc> at every byte of it. <xc>{op_chars}, which matches one byte, is now asked only
// where no rule before it has matched (lexCandidate.mayWin), so the bytes {xcinside} and {xcstop}
// read are no longer asked about through isOpChar as well; the runs measureOpRun reads are the
// same.
//
// A reading that measures a run once per byte of itself examines a multiple of the text's own
// length instead: with the two readers merged, "/*+*/" reads thousands of times its length; with
// the reuse branch taken out, and with a re-scan planted inside it that asks isOpChar, "+/**/"
// reads 13,110 times its length - the same work either way, since the branch is the only thing
// between them.
func TestOperatorRunLexingIsLinear(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		piece    string
		multiple int
	}{
		{"+-", 16},
		{"/*+*/", 8},
		{"+/**/", 8},
	} {
		text := strings.Repeat(c.piece, 64<<10/len(c.piece))
		scanned := lexingWork(text)
		t.Logf("%q: %d bytes read over %d bytes of text, %.2f times its length",
			c.piece, scanned, len(text), float64(scanned)/float64(len(text)))
		if scanned > c.multiple*len(text) {
			t.Errorf("%q: this reading examined %d bytes over a text of %d, %.1f times its length and past the %d it needs: a run is being read more than once",
				c.piece, scanned, len(text), float64(scanned)/float64(len(text)), c.multiple)
		}
	}
}

// lexingWork is the bytes this reading examined while redactedQuery read text: every byte it
// asked isOpChar about, plus what each of measureOpRun's two searches and two backward loops
// read. The scan is counted at isOpChar rather than reported by measureOpRun because a function's
// own report of its work is a claim about which of its branches ran: a re-scan planted inside the
// reuse branch read 858,901,710 bytes of a 64 KiB text while the count built on measureOpRun's
// own report came to 262,140 - its extent loop and the searches together, the extent loop's own
// share of that being 131,070 - and the test passed on it. What that moves is where the claim
// sits, not whether one is made. Both hooks belong to this one reading (lexHooks), so no other
// reading counts anything, nor does this count hold another test's reading beside it.
func lexingWork(text string) int {
	scanned := 0
	hooks := &lexHooks{opCharRead: func() { scanned++ }}
	hooks.opRunScanned = func(run opRun, slash, dash int) {
		at := run.from
		if slash >= 0 {
			scanned += slash + 2
		} else {
			scanned += run.to - at
		}
		dashEnd := run.to
		if slash >= 0 {
			dashEnd = at + slash
		}
		if dash >= 0 {
			scanned += dash + 2
		} else {
			scanned += dashEnd - at
		}
		scanned += run.stop - run.plus
		switch {
		case run.qualify >= 0:
			scanned += run.stop - 1 - run.qualify
		case run.stop-1 > at:
			scanned += run.stop - 1 - at
		}
	}
	redactedQueryWith(text, hooks)
	return scanned
}

// A reading given one hook and not the other calls the one it was given, and reads as a reading
// given none: a nil hook is not called. The text holds an operator run and a comment inside it,
// so both hooks' call sites are reached. Control: drop the nil check on either hook in scanl.go
// and the row given only the other one panics with a nil func.
func TestALexingGivenOneHookCallsItAndSkipsTheOther(t *testing.T) {
	t.Parallel()
	const text = "select 1 +/* a comment */- 2 -- and a line comment"
	want := redactedQueryWith(text, nil)
	for _, c := range []struct {
		name  string
		hooks func(called *int) *lexHooks
	}{
		{"opCharRead alone", func(called *int) *lexHooks { return &lexHooks{opCharRead: func() { *called++ }} }},
		{"opRunScanned alone", func(called *int) *lexHooks {
			return &lexHooks{opRunScanned: func(opRun, int, int) { *called++ }}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			called := 0
			if got := redactedQueryWith(text, c.hooks(&called)); got != want {
				t.Errorf("the reading with %s answers %q; want %q, as with no hooks", c.name, got, want)
			}
			if called == 0 {
				t.Errorf("the reading with %s never called it: the text reaches no call site, so the test is blind", c.name)
			}
		})
	}
}
