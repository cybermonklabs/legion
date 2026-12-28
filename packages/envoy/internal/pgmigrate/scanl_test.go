package pgmigrate

import (
	"strings"
	"testing"
)

// If this test fails because it is brittle, delete it.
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

func TestLexSQLReadsAUnicodeEscapedNameOrStringAsOneToken(t *testing.T) {
	t.Parallel()
	for _, text := range []string{`U&"r\006fute"`, `u&"r\006fute"`, `U&'r\006fute'`, `u&'r\006fute'`} {
		t.Run(text, func(t *testing.T) {
			var tokens []sqlToken
			if failure := lexSQL(text, true, func(token sqlToken) { tokens = append(tokens, token) }, nil); failure != -1 {
				t.Fatalf("lexSQL(%q) failed at byte %d", text, failure)
			}
			if len(tokens) != 1 || tokens[0].kind != sqlUnicodeEscape || tokens[0].start != 0 || tokens[0].end != len(text) {
				t.Errorf("lexSQL(%q) read %+v, want one Unicode-escaped token over all bytes", text, tokens)
			}
		})
	}
}

func TestLexSQLReportsWhereMalformedTextStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text    string
		failure int
	}{
		{`"route`, 0},
		{` "route`, 1},
		{`""`, 0},
		{`U&"route`, 0},
		{`route /* unfinished`, 6},
		{`"route" /* unfinished`, 8},
		{`"route"`, -1},
		{`"r""oute"`, -1},
		{` /* complete */ "route" -- complete`, -1},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if failure := lexSQL(tc.text, true, func(sqlToken) {}, nil); failure != tc.failure {
				t.Errorf("lexSQL(%q) failed at byte %d, want %d", tc.text, failure, tc.failure)
			}
		})
	}
}
