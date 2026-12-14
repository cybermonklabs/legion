package pmdoc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/reearth/ygo/crdt"
)

// mathPropertySources holds fixed sources, 600 character draws, and 150 token draws with nested
// groups and control words beside comments. Each family keeps its own fixed seed.
func mathPropertySources() []string {
	sources := []string{
		"x", "x ", " x", " x ", "x\\", "x\\\\", "a$b", "$", "$$", "a\\$b", "a\\\\$b", "\\", " ", "\t",
		"x\n", "\nx", "a\nb", "$$\nx", "x\n$$", "a\n$$$\nb", "a\n  $$  \nb", "x$", "$x", "{", "}", "\\{",
		"a b", "😀", "\u00a0x\u00a0", "a`b", "a|b", "<b>", "&amp;", "a\\\nb", "x\\ ", "$1", "a $$ b",
		"a $$$ b", "$$ a", "a $$", "x\n a $$$$ b\ny", "a\n$$$$\nb", "\\$", "\\\\",
		// A line of two or more dollars, and runs of dollars inside lines, of a display source.
		"$$\n", "\n$$$", "x\n$$$$$\ny", "a$$b\n$$$ c $$$$\nd", "\n\n$$\n\n",
		// Each line ending both parsers read, with whitespace around it, and a CR that ends the
		// source, which a display source keeps though the writer's line feed after it makes a CR LF.
		"a\r\nb", "a\rb", "a \n\t b", "a\n\nb", "a\r", "\\verb\r$\\text{$x$}\r",
		// Pipes after an even run of backslashes and after an odd one.
		"|x|", "\\|x\\|", "a\\|b", "a\\\\|b", "a\\\\\\|b", "a\\|", "\\|b", "\\|1",
		// A `%` a line feed follows, a CR inside or after it, a `%` on the last line, an escaped one.
		"a % b", "50% off", "x%", "a % note\nb", "a%c\nb", "x\n%c", "%c\nx", "x %c\n", "%\n",
		"a%c\r\nb", "a%c\rb", "a\\%\nb", "a\\\\%c\nb", "x %c\\\ny", "%$\nx$", "a\\|b % c\nd",
		"\\text{a%c\nb}", "\\alpha%c\nb", "\\\\alpha%c\nb", "\\alpha%c\r\n@b",
		// Dollars paired in a text group and in math, and one left over.
		"\\text{if $x>0$}", "\\text{$a$ and $b$}", "\\text{$a\\$b$}", "a$b$c", "$a$ $b$ $",
		// A control space that ends the source, after an odd run of backslashes and an even one.
		"\\\t", "x\\\\\\ ", "x\\\\ ", "x\\   ", "x\\ %c\n", "a\n\\\n",
		// Named drawing cases: two control-space lines, and a verb delimiter moving a held boundary,
		// whose dollar spelling reads back, and the same after a space, which only the editor makes.
		"\\text{a\\\n\nb}", "\\text{\\\n\n\\$%c\nb\\verb=/;}=}|a\\\\",
		"\\text{\\text{b}\\verb\\}$b;b+=\\b}", " \\text{\\text{b}\\verb\\}$b;b+=\\b}",
		// The character `\char` takes after its backtick: an escaped pipe, which a cell writes as
		// the pipe alone, and whitespace or a control space that ends the source, which is written
		// as the character's number; then a control space and a control word's whitespace after it.
		"\\char`\\|", "\\char`|", "\\char`\\|\\|b", "\\char` ", "\\char`\\ ", "\\char`\t", "\\char`\n",
		"\\char` \\ ", "\\char`\\alpha ",
	}
	random := rand.New(rand.NewSource(2768))
	alphabet := []string{"a", "x", "1", " ", "\\", "$", "{", "}", "_", "^", "\n", "`", "|", "*", "&", "\t"}
	for range 600 {
		var source strings.Builder
		// The bound is drawn again at each step, so the sources are the ones this seed has drawn
		// since the property was first measured.
		for step := 0; step < 1+random.Intn(8); step++ {
			source.WriteString(alphabet[random.Intn(len(alphabet))])
		}
		sources = append(sources, source.String())
	}
	for _, row := range mathGroupedCanonicalRows() {
		if row.Source != "\\text{\\LaTeX%c\n b}" && row.Source != `\verb|$|` {
			sources = append(sources, row.Source)
		}
	}
	random = rand.New(rand.NewSource(7244))
	tokens := []string{`\text{`, `\textbf{`, "{", "}", "$", `\$`, `\{`, `\}`, `\alpha`, `\LaTeX`, "%c\nb", "a", " ", `\verb|%|`, `\verb|{|`, `\\`}
	for range 150 {
		var source strings.Builder
		steps := 1 + random.Intn(16)
		for range steps {
			source.WriteString(tokens[random.Intn(len(tokens))])
		}
		sources = append(sources, source.String())
	}
	return sources
}

// writeMathFilesEnv names the variable that has TestMathPropertySourcesAreTheBrowsersToo,
// TestMathCanonicalSourceRowsAreTheBrowsersToo and TestQuestionBlocksReadADollarFenceAsTheMathReadDoes
// write their files rather than compare them.
const writeMathFilesEnv = "PMDOC_WRITE_MATH_FILES"

// holdBrowsersFile holds the file at path to value, written as JSON with two-space indents and no
// HTML escapes, byte for byte. With PMDOC_WRITE_MATH_FILES set it writes the file instead.
func holdBrowsersFile(t *testing.T, path string, value any) {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		t.Fatal(err)
	}
	if os.Getenv(writeMathFilesEnv) != "" {
		if err := os.WriteFile(path, encoded.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", path)
		return
	}
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(committed, encoded.Bytes()) {
		t.Fatalf("%s is not what this package holds: run this test with %s=1 to write it, and read the diff", path, writeMathFilesEnv)
	}
}

// mathPropertyRow holds one property source and Go's canonical forms outside and inside a cell.
type mathPropertyRow struct {
	Source        string `json:"source"`
	Canonical     string `json:"canonical"`
	CellCanonical string `json:"cell_canonical"`
}

// The browser reads each property source and both of Go's canonical forms from this file.
func TestMathPropertySourcesAreTheBrowsersToo(t *testing.T) {
	var rows []mathPropertyRow
	for _, source := range mathPropertySources() {
		rows = append(rows, mathPropertyRow{source, CanonicalInlineSource(source, false), CanonicalInlineSource(source, true)})
	}
	holdBrowsersFile(t, filepath.Join("testdata", "math-property-sources.json"), rows)
}

// mathCanonicalRow is a source, whether it stands in a table cell, and its canonical form
// (CanonicalInlineSource).
type mathCanonicalRow struct {
	Source    string `json:"source"`
	Cell      bool   `json:"cell"`
	Canonical string `json:"canonical"`
}

// mathCanonicalRows is the rows TestMathCanonicalInlineSource holds CanonicalInlineSource to.
func mathCanonicalRows() []mathCanonicalRow {
	rows := append([]mathCanonicalRow{
		{"x", false, "x"},
		{"x ", false, "x"},
		{" x", false, "x"},
		{"\tx\u00a0", false, "x"},
		{"x\n", false, "x"},
		{"x\\", false, "x"},
		{"x\\\\", false, "x\\\\"},
		{"x\\\\\\", false, "x\\\\"},
		{"x \\", false, "x"},
		{"x\\\\ ", false, "x\\\\"},
		// A control space that ends the source, a backslash ending an odd run and then a space, a
		// tab or a line ending, is written `\space`; a backslash then other whitespace is not one.
		{"x\\ ", false, "x\\space"},
		{" \\ ", false, "\\space"},
		{"\\\t", false, "\\space"},
		{"\t\\\t", false, "\\space"},
		{"x\\   ", false, "x\\space"},
		{"x\\\r", false, "x\\space"},
		{"xx\\\n", false, "xx\\space"},
		{"a\n\\\n", false, "a \\space"},
		{"x\\\\\\ ", false, "x\\\\\\space"},
		{"x\\ \\", false, "x\\space"},
		{"x\\\u00a0", false, "x"},
		{"\\text{x\\ }", false, "\\text{x\\ }"},
		{"a$b", false, "a\\$b"},
		{"a\\$b", false, "a\\$b"},
		{"a\\\\$b", false, "a\\\\\\$b"},
		{"$", false, "\\$"},
		{"$$", false, "\\(\\)"},
		{"$1", false, "\\$1"},
		{"\\$", false, "\\$"},
		{"\\", false, ""},
		{" ", false, ""},
		{"\\ x", false, "\\ x"},
		{"\\\\", false, "\\\\"},
		{"a b", false, "a b"},
		{"\ufeffx\u200b", false, "\ufeffx\u200b"},
		{"a\nb", false, "a b"},
		{"a\r\nb", false, "a b"},
		{"a\rb", false, "a b"},
		{"a \n\t b", false, "a b"},
		{"a\n\nb", false, "a b"},
		{"a\u00a0\n b", false, "a b"},
		{"a\u2028b", false, "a\u2028b"},
		{"a\\\nb", false, "a\\ b"},
		{"$\n$", false, "\\( \\)"},
		// A `%` on the source's only line is kept, a `%` at its end among them.
		{"a % b", false, "a % b"},
		{"50% off", false, "50% off"},
		{"x%", false, "x%"},
		// A `%` that a line feed follows is dropped with everything up to that line feed and the
		// line feed, a CR inside it included; the next line's leading whitespace stays.
		{"a % note\nb", false, "a b"},
		{"a%c\nb", false, "ab"},
		{"a%c\r\nb", false, "ab"},
		{"a%c\n\nb", false, "a b"},
		{"a%c\n  b", false, "a  b"},
		{"a%1\nb%2\nc", false, "abc"},
		{"%c\nx", false, "x"},
		{"x %c\n", false, "x"},
		{"%\n", false, ""},
		{"x %c\\\ny", false, "x y"},
		{"x\\ %c\ny", false, "x\\ y"},
		{"x\\ %c\n", false, "x\\space"},
		{"%$\nx$", false, "x\\$"},
		{"\\text{a%c\nb}", false, "\\text{ab}"},
		{"\\text{%c\nx}", false, "\\text{x}"},
		{"\\text{%\n}", false, "\\text{}"},
		{"\\text{a %c\n b}", false, "\\text{a  b}"},
		// The same comments in arguments KaTeX reads in text mode beside `\text`'s: `\fbox`'s,
		// `\colorbox`'s second, `\fcolorbox`'s third, `\raisebox`'s second and `\underbar`'s.
		{"\\fbox{a %c\n b}", false, "\\fbox{a  b}"},
		{"\\colorbox{red}{a %c\n b}", false, "\\colorbox{red}{a  b}"},
		{"\\fcolorbox{red}{blue}{a %c\n b}", false, "\\fcolorbox{red}{blue}{a  b}"},
		{"\\raisebox{1pt}{a %c\n b}", false, "\\raisebox{1pt}{a  b}"},
		{"\\underbar{a %c\n b}", false, "\\underbar{a  b}"},
		{"\\fbox{\\LaTeX%c\n b}", false, "\\fbox{\\LaTeX b}"},
		// The first and the third exception together: a comment's line ending in a text group
		// with a line ending before the comment and a space after it, and a dollar in a verb.
		{"%c\nb\\text{\\\\verb*\n%}\\/%\n \\verb{${\\\\}\\verb*\r:/\r\\verb b ", false, `b\text{\\verb* \verb|\$|\\}\verb*|:/|\verb|b|`},
		{"%c\nb\\text{\\\\verb*\n%}\\/%\n \\verb{${\\\\}\\verb*\r:/\r\\verb b ", true, `b\text{\\verb* \verb|\$|\\}\verb*|:/|\verb|b|`},
		// A control word the comment's line ending would join to a letter keeps a space before it.
		{"\\alpha%c\nb", false, "\\alpha b"},
		{"\\alpha%c\r\n@b", false, "\\alpha @b"},
		{"\\alpha%c\n b", false, "\\alpha b"},
		{"\\alpha%1\n%2\nb", false, "\\alpha b"},
		{"\\alpha%c\n1", false, "\\alpha1"},
		{"\\\\alpha%c\nb", false, "\\\\alphab"},
		// A `%` that no line feed follows is kept, and a CR after it is folded.
		{"x\n%c", false, "x %c"},
		{"a%1\nb%2", false, "ab%2"},
		{"a%c\rb", false, "a%c b"},
		// A `%` after an odd run of backslashes is escaped and kept; one after an even run is not.
		{"a\\%\nb", false, "a\\% b"},
		{"a\\%c\nb", false, "a\\%c b"},
		{"a\\%b%c\nd", false, "a\\%bd"},
		{"\\text{a\\%b%c\nd}", false, "\\text{a\\%bd}"},
		{"a\\\\%c\nb", false, "a\\\\b"},
		{"\\text{a\\\\%c\nb}", false, "\\text{a\\\\b}"},
		// Dollars at the same brace depth in the same group pair from left to right.
		{"a$b$c", false, "a\\(b\\)c"},
		{"x+$y$", false, "x+\\(y\\)"},
		{"$a$ $b$", false, "\\(a\\) \\(b\\)"},
		{"$a$b$", false, "\\(a\\)b\\$"},
		{"$a\\$b$", false, "\\(a\\$b\\)"},
		{"a\\\\$b$", false, "a\\\\\\(b\\)"},
		{"a$b\nc$d", false, "a\\(b c\\)d"},
		{`\text{if $x>0$}`, false, `\text{if $x>0$}`},
		{`\text{$a$ and $b$}`, false, `\text{$a$ and $b$}`},
		{`\text{$a\$b$}`, false, `\text{$a\$b$}`},
		{"\\|x\\|", false, "\\|x\\|"},
		{"|x|", true, "|x|"},
		{"\\|x\\|", true, "\\Vert x\\Vert"},
		{"a\\|b", true, "a\\Vert b"},
		{"a\\|1", true, "a\\Vert1"},
		{"a\\| b", true, "a\\Vert b"},
		{"a\\|", true, "a\\Vert"},
		{"a\\\\|b", true, "a\\\\|b"},
		{"a\\\\\\|b", true, "a\\\\\\Vert b"},
		{"\\|$", true, "\\Vert\\$"},
		{"a\\|@b", true, "a\\Vert @b"},
		{"$|x|$", true, "\\(|x|\\)"},
		{"a % |b|", true, "a % |b|"},
		{"|x| %c\n+1", true, "|x| +1"},
		{"a\\|b % c\nd", true, "a\\Vert b d"},
		{"a\\|%c\nb", true, "a\\Vert b"},
	}, mathGroupedCanonicalRows()...)
	rows = append(rows, mathCrossHeldDollarRows()...)
	rows = append(rows, mathCharCharacterRows()...)
	rows = append(rows, mathCharVerbSplitRows()...)
	return append(rows, mathReadBackIdentityRows()...)
}

// mathReadBackIdentityRows are dollar spellings whose verb delimiters, cell pipes and held dollars
// stay intact, the named sources of mathNamedTextRows among them.
func mathReadBackIdentityRows() []mathCanonicalRow {
	var rows []mathCanonicalRow
	sources := []string{`\verb?a?`, `\verb.a.`, `\verb#a#`, `\verb-x-`, `\verb!a|b!`}
	for _, source := range append(sources, mathNamedReadBackSources...) {
		for _, cell := range []bool{false, true} {
			rows = append(rows, mathCanonicalRow{source, cell, source})
		}
	}
	return rows
}

// mathCrossHeldDollarRows holds pairs that KaTeX reads across a Markdown-held group's boundary,
// and the nested control whose outer held group still holds the whole pair. In the nested-brace
// case the verb's brace moves that boundary to a brace after the verb; in the fbox case the held
// group starts inside the verb and holds only the pair's second dollar.
// A dollar that `\char` consumes is data rather than a member of a pair. A token `\char` consumes
// after its backtick, another `\char` or another control word, is data too, read as no command,
// so a dollar after the next backtick is a member of a pair. A row whose dollar spelling reads
// back keeps its bytes.
func mathCrossHeldDollarRows() []mathCanonicalRow {
	return []mathCanonicalRow{
		{` \text{ $\verb*%}|ab}\$\verb|;}%;$|}`, false, `\text{ \(\verb*!}|ab}\$\verb|;}!;\)|}`},
		{` \text{ $\verb*%}|ab}\$\verb|;}%;$|}`, true, `\text{ \(\verb*!}|ab}\$\verb|;}!;\)|}`},
		{`\def\a{} \text{ $\verb*%}|ab}\$\verb|;}%;$|}`, false, `\def\a{} \text{ \(\verb*!}|ab}\$\verb|;}!;\)|}`},
		{`\def\a{} \text{ $\verb*%}|ab}\$\verb|;}%;$|}`, true, `\def\a{} \text{ \(\verb*!}|ab}\$\verb|;}!;\)|}`},
		{`\text{$\verb|}|$}`, false, `\text{\(\verb|}|\)}`},
		{`\text{$\verb|}|$}`, true, `\text{\(\verb|}|\)}`},
		{`\text{$\verb*%}%$}`, false, `\text{\(\verb*|}|\)}`},
		{`\text{$\verb*%}%$}`, true, `\text{\(\verb*|}|\)}`},
		{`\text{$x{\verb|}|a}y$}`, false, `\text{\(x{\verb|}|a}y\)}`},
		{`\text{$x{\verb|}|a}y$}`, true, `\text{\(x{\verb|}|a}y\)}`},
		{`\fbox{$\verb|\text{|x$}`, false, `\fbox{\(\verb|\text{|x\)}`},
		{`\fbox{$\verb|\text{|x$}`, true, `\fbox{\(\verb|\text{|x\)}`},
		{`\text{$\verb!a\|b}!$}`, false, `\text{\(\verb!a\|b}!\)}`},
		{`\text{$\verb!a\|b}!$}`, true, `\text{\(\verb!a\!\verb!|b}!\)}`},
		{`\text{\text{$\verb|}|x$}}`, false, `\text{\text{$\verb|}|x$}}`},
		{`\text{\text{$\verb|}|x$}}`, true, `\text{\text{$\verb|}|x$}}`},
		{"\\text{\\char`$\\verb|}|$x$}", false, "\\text{\\char`$\\verb|}|\\(x\\)}"},
		{"\\text{\\char`$\\verb|}|$x$}", true, "\\text{\\char`$\\verb|}|\\(x\\)}"},
		{"\\text{\\char`$\\verb|}|\\char`$}", false, "\\text{\\char`$\\verb|}|\\char`\\$}"},
		{"\\text{\\char`$\\verb|}|\\char`$}", true, "\\text{\\char`$\\verb|}|\\char`\\$}"},
		{`\text{$\verb|}|\verb|\text{|x$}`, false, `\text{$\verb|}|\verb|\text{|x$}`},
		{`\text{$\verb|}|\verb|\text{|x$}`, true, `\text{$\verb|}|\verb|\text{|x$}`},
		{`\text{$\\{}$}`, false, `\text{\(\\{}\)}`},
		{`\text{$\\{}$}`, true, `\text{\(\\{}\)}`},
		{"\\char`$x\\char`$", false, "\\char`\\$x\\char`\\$"},
		{"\\char`$x\\char`$", true, "\\char`\\$x\\char`\\$"},
		{"\\text{\\char \t`$\\verb|}|$x$}", false, "\\text{\\char \t`$\\verb|}|\\(x\\)}"},
		{"\\text{\\char \t`$\\verb|}|$x$}", true, "\\text{\\char \t`$\\verb|}|\\(x\\)}"},
		{"\\text{\\char` $\\verb|}|$}", false, "\\text{\\char` \\(\\verb|}|\\)}"},
		{"\\text{\\char` $\\verb|}|$}", true, "\\text{\\char` \\(\\verb|}|\\)}"},
		{"\\text{\\char``$\\verb|}|$}", false, "\\text{\\char``\\(\\verb|}|\\)}"},
		{"\\text{\\char``$\\verb|}|$}", true, "\\text{\\char``\\(\\verb|}|\\)}"},
		{"\\text{\\char`\\char`$\\verb|}|$}", false, "\\text{\\char`\\char`\\(\\verb|}|\\)}"},
		{"\\text{\\char`\\alpha`$\\verb|}|$}", false, "\\text{\\char`\\alpha`\\(\\verb|}|\\)}"},
		{"\\char`\\$x\\char`$", false, "\\char`\\$x\\char`\\$"},
		{"\\char`\\$x\\char`$", true, "\\char`\\$x\\char`\\$"},
	}
}

func TestMathCanonicalDollarPairsAcrossHeldGroupsReadBack(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	for _, row := range mathCrossHeldDollarRows() {
		requireCanonicalReadsBack(t, row.Source, row.Canonical, row.Cell)
	}
}

// mathCharCharacterRows holds sources whose `\char` takes, after its backtick, a token that a pass
// would otherwise respell as another character, each outside a cell and in one. An escaped pipe
// stays as it is outside a cell, where its dollar spelling reads back, and is the pipe alone in a
// cell, where only an escaped pipe that is a command is written `\Vert`. Whitespace or a control
// space that ends the source is written as the character's number, 32, and a no-break space as
// 160. The next two rows are controls: a control space after the character `\char` takes is a
// command, written `\space`, and whitespace after a control word `\char` takes is trimmed, since
// the character is that word's first letter.
//
// The rows after them hold a verb, or the control word `\verb` whose delimiter closes nothing on
// its line, that a `\char` takes: it is written `v`, the character `\char` reads from it, and the
// rest stays source of its own, a group that delimiter opens or closes among it. A dollar
// spelling that reads back keeps its bytes outside a cell. They are the closed verb a cell would
// split; the sources a seeded generator found drawing otherwise, or not at all, once that token
// was respelled as a verb, closed by the line a comment's removal or the fold joins, or split in
// a cell; a closed `\verb*`; a `\verb` whose space delimiter closes nothing; and a `\char` that
// takes `\char`, so that the verb after the next backtick is taken by nothing and kept.
func mathCharCharacterRows() []mathCanonicalRow {
	var rows []mathCanonicalRow
	for _, row := range []struct{ source, canonical, cellCanonical string }{
		{"\\char`\\|", "\\char`\\|", "\\char`|"},
		{"\\char`|", "\\char`|", "\\char`|"},
		{"\\char`\\|\\|b", "\\char`\\|\\|b", "\\char`|\\Vert b"},
		{"\\char` ", "\\char32", "\\char32"},
		{"\\char`\\ ", "\\char32", "\\char32"},
		{"\\char`\t", "\\char32", "\\char32"},
		{"\\char`\n", "\\char32", "\\char32"},
		{"\\char`\\\n", "\\char32", "\\char32"},
		{"\\char`\u00a0", "\\char160", "\\char160"},
		{"\\char` \\ ", "\\char` \\space", "\\char` \\space"},
		{"\\char`\\alpha ", "\\char`\\alpha", "\\char`\\alpha"},
		{"\\char`\\verb!a\\|b!", "\\char`\\verb!a\\|b!", "\\char`v"},
		{"\\$\\char`\\verb{\r\\alpha\\char`\\alpha}|\\$", "\\$\\char`v{ \\alpha\\char`\\alpha}|\\$", "\\$\\char`v{ \\alpha\\char`\\alpha}|\\$"},
		{"\\char`\\text{%c\nb\\char`\\verb}", "\\char`\\text{b\\char`v}", "\\char`\\text{b\\char`v}"},
		{"a\n{\\LaTeX\\verb|;|\\alpha\\char`\\verb}", "a {\\LaTeX\\verb|;|\\alpha\\char`v}", "a {\\LaTeX\\verb|;|\\alpha\\char`v}"},
		{"\n\\char`\\verb{\\ \n}", "\\char`v{\\ }", "\\char`v{\\ }"},
		{"%c\nb\\char`\\verb{\\char`\\text}%c\nb\\verb¡a{\\¡", "b\\char`v{\\char`\\text}b\\verb|a{\\|", "b\\char`v{\\char`\\text}b\\verb!a{\\!"},
		{"{x}\\text{\\char`\\verb*V:;;}\\}%c\nb", "{x}\\text{\\char`v*V:;;}\\}b", "{x}\\text{\\char`v*V:;;}\\}b"},
		{"\\text{$x$}\\text{\\char`\\verb*+b}ab!\\|+{}}", "\\text{$x$}\\text{\\char`\\verb*+b}ab!\\|+{}}", "\\text{$x$}\\text{\\char`v{}}"},
		{"a\\char`\\verb*\ra|", "a\\char`v* a|", "a\\char`v* a|"},
		{"\\char`\\verb*|a b|x ", "\\char`vx", "\\char`vx"},
		{" {\\char`\\verb x}", "{\\char`vx}", "{\\char`vx}"},
		{"\\char`\\char`\\verb|a|", "\\char`\\char`\\verb|a|", "\\char`\\char`\\verb|a|"},
	} {
		rows = append(rows,
			mathCanonicalRow{row.source, false, row.canonical},
			mathCanonicalRow{row.source, true, row.cellCanonical},
		)
	}
	return rows
}

// Each of those canonical forms is its own and reads back as the one formula of a paragraph or a
// cell, and Render writes a formula holding the row's source so that it reads back as that form.
// A no-break space, White_Space that the trim takes and KaTeX reads as a character of its own, is
// written as its own number.
func TestMathCharCharactersAreFixedReadBackAndAreWrittenAsTheirCanonicalForm(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	for _, row := range mathCharCharacterRows() {
		requireCanonicalReadsBack(t, row.Source, row.Canonical, row.Cell)
		template, err := Parse(inlineFormulaMarkdown("X", row.Cell))
		if err != nil {
			t.Fatal(err)
		}
		written, err := Render(withFormulaSource(t, template, "math_inline", row.Source))
		if err != nil {
			t.Fatalf("%q cell=%t: %v", row.Source, row.Cell, err)
		}
		back, err := Parse(written)
		if err != nil {
			t.Fatalf("%q cell=%t: %q does not read: %v", row.Source, row.Cell, written, err)
		}
		if sources := formulaSources(back, "math_inline"); !slices.Equal(sources, []string{row.Canonical}) {
			t.Errorf("%q cell=%t writes %q, which reads %q, want one formula %q", row.Source, row.Cell, written, sources, row.Canonical)
		}
	}
	for _, cell := range []bool{false, true} {
		if got := CanonicalInlineSource("\\char`\u00a0", cell); got != "\\char160" {
			t.Errorf("CanonicalInlineSource(%q, %t) = %q, want %q", "\\char`\u00a0", cell, got, "\\char160")
		}
	}
}

// mathCharVerbSplitRows are table-cell sources a seeded generator found, each holding a verb that
// a `\char` takes, which the canonical form writes `v`, beside another verb that the cell splits at
// an escaped pipe or that keeps its dollar, whose canonical form writes it `\$`. KaTeX draws each
// canonical form as its source but for the split exception, and for the second, fifth and ninth
// the verb-dollar exception too: the taken verb draws as the character `v` both before and after,
// and is no verb either exception reads.
func mathCharVerbSplitRows() []mathCanonicalRow {
	return []mathCanonicalRow{
		{"\\char`\\text{\\char`\\verb$|  \\$\\\\verb }!\\| \\verb*{+/\\|+\\char` {\\LaTeX", true, "\\char`\\text{\\char`v\\\\verb }!\\Vert \\verb*!+/\\!\\verb*!|+\\char` !\\LaTeX"},
		{"\\char`\\verb$\\verb{+%|b:${|a}\\char`\\verb{}\\$%c\nb\\verb¡\\|$b¡", true, "\\char`v{|a}\\char`v{}\\$b\\verb!\\!\\verb!|\\$b!"},
		{"\\char`\\verb$\\char`\\text{\\char`\\char`}\\char`\\text$\\verb*\t\\|:;\t \\verb*V\\|V\\verb*!b:!\n", true, "\\char`v\\verb*!\\!\\verb*!|:;! \\verb*!\\!\\verb*!|!\\verb*!b:!"},
		{"\r\\alpha\n\\char`\\verb{a\\char` {%c\nb\\verb}+a}\\verb\t+\\|\\|}\t\n", true, "\\alpha \\char`vb\\verb|+a|\\verb!+\\!\\verb!|\\!\\verb!|}!"},
		{"\\verb\r\\|${\r\\char`\\verb}}\n", true, "\\verb!\\!\\verb!|\\${!\\char`v"},
		{"\\verb$a|$|\\char`\\verb{$\\verb*+{:+\\verb¡;b}:\\|\\|¡\\verb*¡a;¡a\\verb*|}ba/=|", true, "\\verb!a|!|\\char`v:+\\verb!;b}:\\!\\verb!|\\!\\verb!|!\\verb*|a;|a\\verb*|}ba/=|"},
		{"\\verb*$\\||;%{a$%c\nb\\char`\\verb$}\\char`\\text$\\LaTeX\\$", true, "\\verb*!\\!\\verb*!||;%{a!b\\char`v\\LaTeX\\$"},
		{"\\char`\\verb{{\\\\\\verb*%!=}%\\alpha\\verb\r!b\\|\r", true, "\\char`v\\\\\\verb*|!=}|\\alpha\\verb+!b\\+\\verb+|+"},
		{"\\char`\\verb{\\char`\\verb{\\verb!/=;\\|;!\\verb*\t!$}\\=;\t|", true, "\\char`v\\verb!/=;\\!\\verb!|;!\\verb*|!\\$}\\=;||"},
		{"a\\verb/\\|/\\verb*V+%}a%V\n%c\nb\\char`\\verb$\\char`\\verb$\\LaTeX%c\nb%c\nb ", true, "a\\verb/\\/\\verb/|/\\verb*|+%}a%| b\\char`v\\LaTeX bb"},
		{"\\char`\\verb{\\verb=/=\\text{%c\nb\\verb*;\\||\\%/;", true, "\\char`vb\\verb*;\\;\\verb*;||\\%/;"},
	}
}

// mathDollarMacroRows holds typed sources whose macro takes, copies or redefines a bare `$`, or
// that redefine `\(`. KaTeX expands the macro before it reads the dollar the canonical form
// rewrites, so the rewrite can change what such a formula draws, a KaTeX error among them. Their
// drawing is an open case that no test here compares; both writers still agree on them, each
// canonical form is its own, and it reads back.
func mathDollarMacroRows() []mathCanonicalRow {
	return []mathCanonicalRow{
		{`\def\a#1{}\text{\a$\verb|}|$x$}`, false, `\def\a#1{}\text{\a\(\verb|}|\)x\$}`},
		{`\def\a#1{}\text{\a$\verb|}|$x$}`, true, `\def\a#1{}\text{\a\(\verb|}|\)x\$}`},
		{`\newcommand{\a}[1]{}\text{\a$\verb|}|$x$}`, false, `\newcommand{\a}[1]{}\text{\a\(\verb|}|\)x\$}`},
		{`\newcommand{\a}[1]{}\text{\a$\verb|}|$x$}`, true, `\newcommand{\a}[1]{}\text{\a\(\verb|}|\)x\$}`},
		{`\def\a#1{\text{#1x#1}}\a$\a$`, false, `\def\a#1{\text{#1x#1}}\a\(\a\)`},
		{`\def\a#1{\text{#1x#1}}\a$\a$`, true, `\def\a#1{\text{#1x#1}}\a\(\a\)`},
		{`\text{\@secondoftwo$\verb|}|$x$}`, false, `\text{\@secondoftwo\(\verb|}|\)x\$}`},
		{`\text{\@secondoftwo$\verb|}|$x$}`, true, `\text{\@secondoftwo\(\verb|}|\)x\$}`},
		{`\def\({}\fbox{$x$}`, false, `\def\({}\fbox{\(x\)}`},
		{`\def\({}\fbox{$x$}`, true, `\def\({}\fbox{\(x\)}`},
	}
}

func TestMathDollarMacroRowsAreFixedAndReadBack(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	for _, row := range mathDollarMacroRows() {
		if got := CanonicalInlineSource(row.Source, row.Cell); got != row.Canonical {
			t.Errorf("CanonicalInlineSource(%q, %t) = %q, want %q", row.Source, row.Cell, got, row.Canonical)
		}
		requireCanonicalReadsBack(t, row.Source, row.Canonical, row.Cell)
	}
}

// mathCellVerbArgumentRow declares the sole verb of a named test-domain source as a macro or
// accent argument. Only its cell form has the widened split exception; outside a cell it is strict.
type mathCellVerbArgumentRow struct {
	mathCanonicalRow
	Name          string `json:"name"`
	AcceptedScope string `json:"accepted_scope"`
}

func mathCellVerbArgumentRows() []mathCellVerbArgumentRow {
	var rows []mathCellVerbArgumentRow
	for _, row := range []struct{ name, source, cellCanonical string }{
		{"user macro", `\def\a#1{}\a\verb!a\|b!x`, `\def\a#1{}\a\verb!a\!\verb!|b!x`},
		{"accent", `\text{\=\verb!a\|b!}`, `\text{\=\verb!a\!\verb!|b!}`},
		{"forwarding with braces", `\def\b#1{}\def\a#1{\b#1}\a{\verb!a\|b!}x`, `\def\b#1{}\def\a#1{\b#1}\a{\verb!a\!\verb!|b!}x`},
	} {
		rows = append(rows,
			mathCellVerbArgumentRow{mathCanonicalRow{row.source, false, row.source}, row.name, "strict"},
			mathCellVerbArgumentRow{mathCanonicalRow{row.source, true, row.cellCanonical}, row.name, "cell-verb-argument"},
		)
	}
	return rows
}

func TestMathCellVerbArgumentsAgreeAreFixedAndReadBackAsOneFormula(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	for _, row := range mathCellVerbArgumentRows() {
		t.Run(fmt.Sprintf("%s/cell=%t", row.Name, row.Cell), func(t *testing.T) {
			if got := CanonicalInlineSource(row.Source, row.Cell); got != row.Canonical {
				t.Fatalf("%q cell=%t gives %q, want %q", row.Source, row.Cell, got, row.Canonical)
			}
			requireCanonicalReadsBack(t, row.Name, row.Canonical, row.Cell)
			markdown := inlineFormulaMarkdown("X", row.Cell)
			template, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			written, err := Render(withFormulaSource(t, template, "math_inline", row.Source))
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(written)
			if err != nil {
				t.Fatal(err)
			}
			if sources := formulaSources(back, "math_inline"); !slices.Equal(sources, []string{row.Canonical}) {
				t.Fatalf("%q writes %q, which reads %q, want one formula %q", row.Source, written, sources, row.Canonical)
			}
		})
	}
}

// mathGroupedCanonicalRows holds nested groups, verb tokens and control words beside comments.
func mathGroupedCanonicalRows() []mathCanonicalRow {
	return []mathCanonicalRow{
		{`\text{$\text{$b$}$}`, false, `\text{$\text{$b$}$}`},
		{`\text{$a$ and $\text{$b$}$}`, false, `\text{$a$ and $\text{$b$}$}`},
		{`\text{$\text{$b$}$ and $c$}`, false, `\text{$\text{$b$}$ and $c$}`},
		{`\text{a $b$} + \text{$c$}`, false, `\text{a $b$} + \text{$c$}`},
		{`\text{$\{x$ and $y\}$}`, false, `\text{$\{x$ and $y\}$}`},
		{`\text{\$ and $x$}`, false, `\text{\$ and $x$}`},
		{`\text{$a}$`, false, `\text{$a}\$`},
		{`\text{$|x|$}`, true, `\text{$|x|$}`},
		{`\textbf{$\textbf{$b$}$}`, false, `\textbf{\(\textbf{\(b\)}\)}`},
		{`\mbox{if $x>0$}`, false, `\mbox{if \(x>0\)}`},
		{`\textrm{$a$ and $b$}`, false, `\textrm{\(a\) and \(b\)}`},
		{`\text {$x$}`, false, `\text {\(x\)}`},
		{`{$x$}`, false, `{\(x\)}`},
		{`\text{a\\}$x$`, false, `\text{a\\}\(x\)`},
		{`$a\text{$b$}c$`, false, `\(a\text{$b$}c\)`},
		{`\\text{$x$}`, false, `\\text{\(x\)}`},
		{`\\\text{$x$}`, false, `\\\text{$x$}`},
		{`$a{b$}c$`, false, `\(a{b\$}c\)`},
		{`{$a}{$b}`, false, `{\$a}{\$b}`},
		{`}$a$`, false, `}\(a\)`},
		{`\verb|%|` + "\nx", false, `\verb|%| x`},
		{`\verb*|%|` + "\nx", false, `\verb*|%| x`},
		{`\verb%a%` + "\nx", false, `\verb|a| x`},
		{"a\\verb|x|%c\nb", false, `a\verb|x|b`},
		{`\\verb|%|` + "\nx", false, `\\verb|x`},
		{`\\\verb|%|` + "\nx", false, `\\\verb|%| x`},
		{`\verb|%|`, false, `\verb|%|`},
		{`\text{\verb|{| $a$}`, false, `\text{\verb|{| \(a\)}`},
		{`\verb*b\ab%c` + "\nd", false, `\verb*|\a|d`},
		{`\verb*b\ab%c` + "\n@d", false, `\verb*|\a|@d`},
		{`\verb😀%😀` + "\nx", false, `\verb|%| x`},
		{`\verb*😀%😀` + "\nx", false, `\verb*|%| x`},
		{`\verb|%` + "\nx", false, `\verb|x`},
		{`\verbx%c` + "\nb", false, `\verbx b`},
		{`\verb|a` + "\u2028%|\nx", false, "\\verb|a\u2028x"},
		{`\verb|a` + "\u2029%|\nx", false, "\\verb|a\u2029x"},
		// A comment ends only at a line feed, as KaTeX reads it: a CR inside it is dropped with it,
		// and so is a `\verb` after that CR.
		{"a%c\rb\nd", false, "ad"},
		{"a%\r\\verb\nb", false, "ab"},
		{"%=\\verb*\r\\verb\n", false, ""},
		{"\\text{\\LaTeX%c\n b}", false, `\text{\LaTeX b}`},
		{`\text{\verb|$| $a$}`, false, `\text{\verb|$| $a$}`},
		{`\verb|$|`, false, `\verb|\$|`},
		// A verb that starts inside a held group and ends past it, where a `}` of its content closes
		// the group, holds each dollar after the group as any verb region does.
		{`\text{\verb|}$a$|}`, false, `\text{\verb|}\$a\$|}`},
		{`\text{\verb|}$a$|}`, true, `\text{\verb|}\$a\$|}`},
		{`\text{\verb}+{$$x}}`, false, `\text{\verb|+{\$\$x|}`},
		{`\text{\verb}+{$$x}}`, true, `\text{\verb|+{\$\$x|}`},
		{`\text{\verb|}$|}`, false, `\text{\verb|}\$|}`},
		{`\text{\verb|}$|}`, true, `\text{\verb|}\$|}`},
		// A `\text{` whose group balances is held where it opens inside a verb's content too, as
		// Markdown's dollar rule, which knows no verbs, reads it, so its dollars stay as they are
		// while the verb's other dollars are written `\$`: in a verb delimited by a CR that starts in
		// an earlier held group, whose region goes on past both groups and ends before a formula; in
		// a verb that holds nested groups; and where a star verb's new delimiter moves the group's
		// closing brace past the verb's end.
		{"\\text{\\verb\r}\\text{$a$}$\r$y$}", false, `\text{\verb|}\text{$a$}\$|\(y\)}`},
		{`\verb|$\text{\text{$x$}a}|`, false, `\verb|\$\text{\text{$x$}a}|`},
		{`\text{\verb*}$\text{$x$}}`, false, `\text{\verb*|\$\text{$x$|}`},
		{`\text {if $x$}`, false, `\text {if \(x\)}`},
		{`\textrm{if $x$}`, false, `\textrm{if \(x\)}`},
		{`a\\text{b$c$}`, false, `a\\text{b\(c\)}`},
		{`\text{\}$x$}`, false, `\text{\}$x$}`},
		{`\text{a{b}$c$}`, false, `\text{a{b}$c$}`},
		{`\text{a$b}`, false, `\text{a$b}`},
		{`\text{a $b$`, false, `\text{a \(b\)`},
		// A verb's closing backslash escapes nothing after it, so a comment or a `\verb` follows.
		{`\verb\x\%c` + "\nb", false, `\verb|x|b`},
		{`\verb*\x\%c` + "\nb", false, `\verb*|x|b`},
		{`\verb\x\\verb|%|c` + "\nb", false, `\verb|x|\verb|%|c b`},
		{`\verb*\x\\verb*|%|c` + "\nb", false, `\verb*|x|\verb*|%|c b`},
		// Every verb takes a listed delimiter, including one whose delimiter ends the source or
		// stands before a backslash, a dollar or a cell bar, but where its dollar spelling reads
		// back, which keeps its own delimiter.
		{`\verb\a\`, false, `\verb|a|`},
		{`\verb*\a\`, false, `\verb*|a|`},
		{`\verb\a\ `, false, `\verb|a|`},
		{`\verb*\a\ `, false, `\verb*|a|`},
		{`\verb a `, false, `\verb|a|`},
		{`\verb* a `, false, `\verb*|a|`},
		{"\\verb\ta\t", false, `\verb|a|`},
		{`\verb\\`, false, `\verb\\`},
		{`\verb\a\\\`, false, `\verb|a|\\`},
		{`\verb\a\\`, false, `\verb\a\\`},
		{`\verb\a\\ `, false, `\verb|a|\space`},
		{`\verb\a\\$`, false, `\verb|a|\$`},
		{`\verb*\a\\$`, false, `\verb*|a|\$`},
		{`\verb\\$`, false, `\verb||\$`},
		{`\verb\a\|b`, true, `\verb|a||b`},
		{`\verb*\a\|b`, true, `\verb*|a||b`},
		{`\verb\a\|b`, false, `\verb\a\|b`},
		// A fold leaves the verb's content intact, and its whitespace delimiter is respelled.
		{`\verb a ` + "\nb", false, `\verb|a| b`},
		{`\verb  ` + "\nb", false, `\verb|| b`},
		// KaTeX reads a line terminator after `\verb` or `\verb*` as its delimiter. Every such
		// delimiter is respelled, but a U+2028 where its dollar spelling reads back; LF and CR
		// outside verb regions fold to spaces.
		{"\\verb*\na\n", false, `\verb*|a|`},
		{"\\verb\na\nb", false, `\verb|a|b`},
		{"\\verb\u2028)\u2028", false, `\verb|)|`},
		{"\\verb\u2028)\u2028x", false, "\\verb\u2028)\u2028x"},
		{"\\verb\n{\\verb*\r\t\r\n)", false, "\\verb!{\\verb*|\t|!)"},
		// No delimiter the fold takes is that of a `\verb` earlier on the joined line that no
		// delimiter closes on its own line, up to a U+2028 or U+2029 the joined line keeps.
		{"\\verb|x\n\\verb\na\n", false, `\verb|x \verb!a!`},
		{"\\verb|x\n\\verb\na\n", true, `\verb|x \verb!a!`},
		{"\\verb|x\u2028\\verb\na\n", false, "\\verb|x\u2028\\verb|a|"},
		{"\\verb|x\u2028\n\\verb\na\n", false, `\verb|x \verb!a!`},
		{"\\verb|x\\verb\u2028b\u2028\n\\verb\na\n", false, `\verb!x\verb|b| \verb|a|`},
		// A dollar left in a verb's content is written `\$`; where the content holds all seven
		// listed delimiters it takes the first code point from U+00A1 on.
		{`\verb\a$b\`, false, `\verb|a\$b|`},
		{`\verb*\a$b\`, false, `\verb*|a\$b|`},
		{`\verb$a$`, false, `\verb|a|`},
		{`\verb*$a$`, false, `\verb*|a|`},
		{`\verb$|$`, false, `\verb!|!`},
		{`\verb$|!$`, false, `\verb+|!+`},
		{`\verb$|!+$`, false, `\verb/|!+/`},
		{`\verb$|!+/$`, false, `\verb:|!+/:`},
		{`\verb$|!+/:$`, false, `\verb;|!+/:;`},
		{`\verb$|!+/:;$`, false, `\verb=|!+/:;=`},
		{`\verb$|!+/:;=$`, false, "\\verb\u00a1|!+/:;=\u00a1"},
		{`\verb\|!$\`, false, `\verb+|!\$+`},
		// In a table cell a content that ends in an odd run of backslashes takes no `|`, which the
		// cell would read with that backslash as a double bar.
		{`\verb$a\$`, false, `\verb|a\|`},
		{`\verb$a\$`, true, `\verb!a\!`},
		// In a table cell no delimiter puts a backslash right before a `|`.
		{`\verb\|x\`, true, `\verb!|x!`},
		{`\verb*\|x\`, true, `\verb*!|x!`},
		{`\verb\|x\`, false, `\verb!|x!`},
		{`\verb|a\|`, true, `\verb!a\!`},
		{`\verb*|a\|`, true, `\verb*!a\!`},
		{`\verb|a\|`, false, `\verb|a\|`},
		// There a verb whose content holds a backslash right before a `|` is split between the
		// two, and each part takes a delimiter by the same rules.
		{`\verb!a\|b!`, true, `\verb!a\!\verb!|b!`},
		{`\verb!a\|b\|c!`, true, `\verb!a\!\verb!|b\!\verb!|c!`},
		{`\verb!a\|b!`, false, `\verb!a\|b!`},
		// An unclosed verb takes a listed delimiter too, so a cell's `\Vert` cannot close it.
		{`\verb a\|b`, true, `\verb!a\Vert b`},
		{`\verb*Va\|b`, true, `\verb*!a\Vert b`},
		// A `\verb` that no delimiter closes on its line takes one its line does not hold after it.
		{`\verb$a\b`, false, `\verb|a\b`},
		{`\verb\a$b`, false, `\verb|a\$b`},
		{`\verb\text{$}$`, false, `\verb|text{\$}\$`},
		{`\verb*\text{$}$`, false, `\verb*|text{\$}\$`},
		// No delimiter taken closes a `\verb` earlier on its line that no delimiter closes.
		{`\verb|a \verb$b$`, false, `\verb|a \verb!b!`},
		{`\verb(\text{$x$}$y$`, false, `\verb|\text{$x$}\(y\)`},
		// A formula after a backslash-delimited verb pairs outside the verb's region, even where
		// a brace in that region ends a held text group.
		{`\text{\verb\a}a\$y$}`, false, `\text{\verb|a}a|\(y\)}`},
		{`\text{\verb\a}a\$y$}`, true, `\text{\verb|a}a|\(y\)}`},
		{`\text{ \verb\a{\$y$}`, false, `\text{ \verb|a{|\(y\)}`},
		{`\text{ \verb\a{\$y$}`, true, `\text{ \verb|a{|\(y\)}`},
		{`\text{a\verb\%{\$y$}`, false, `\text{a\verb|%{|\(y\)}`},
		{`\text{a\verb\%{\$y$}`, true, `\text{a\verb|%{|\(y\)}`},
		{`\text{$x$\verb\}{{\$y$}`, false, `\text{$x$\verb|}{{|\(y\)}`},
		{`\text{$x$\verb\}{{\$y$}`, true, `\text{$x$\verb|}{{|\(y\)}`},
		{`\text{\text{b}\verb\{a{\$y$}`, false, `\text{\text{b}\verb|{a{|\(y\)}`},
		{`\text{\text{b}\verb\{a{\$y$}`, true, `\text{\text{b}\verb|{a{|\(y\)}`},
		{`\text{\verb\a}}{\$y$}`, false, `\text{\verb|a}}{|\(y\)}`},
		{`\text{\verb\a}}{\$y$}`, true, `\text{\verb|a}}{|\(y\)}`},
		// Closed fallbacks are settled before open fallbacks on the same written line; a line whose
		// U+2028 delimiters read back from its dollar spelling keeps its bytes.
		{`\verb¥\verb$|!+/:;=$\verb |!+/:;=`, false, `\verb¢\verb¡|!+/:;=¡\verb¡|!+/:;=`},
		{`\verb¥\verb$|!+/:;=$\verb |!+/:;=`, true, `\verb¢\verb¡|!+/:;=¡\verb¡|!+/:;=`},
		{"\\verb|\\verb\u2028|!+/:;=\u2028\\verb#|!+/:;=", false, "\\verb|\\verb\u2028|!+/:;=\u2028\\verb#|!+/:;="},
		{"\\verb|\\verb\u2028|!+/:;=\u2028\\verb#|!+/:;=", true, "\\verb|\\verb\u2028|!+/:;=\u2028\\verb#|!+/:;="},
		{"\\verb \\verb\u2028!+/:;=|\u2028\\verb£|!+/:;=", false, "\\verb \\verb\u2028!+/:;=|\u2028\\verb£|!+/:;="},
		{"\\verb \\verb\u2028!+/:;=|\u2028\\verb£|!+/:;=", true, "\\verb \\verb\u2028!+/:;=|\u2028\\verb£|!+/:;="},
	}
}

// mathLargeCanonicalRows are verbs whose content holds the seven listed delimiters and every
// fallback, once and then three times over, and then U+10001, which holds only two surrogates:
// each closed by a backslash, and each with no closing delimiter, in a cell and out of one. The
// content splits right before each code point that would complete the set in a piece, so piece k
// takes U+FFFF-k and the last piece, which holds no listed delimiter, takes `|`; in a cell the
// unclosed verb is closed at its line's end and splits the same way, while out of one its dollar
// spelling reads back, so it keeps its bytes. Last, a verb closed by `#` holds the seven and every
// fallback once, U+0532 and U+0678 last: its dollar spelling reads back, so it keeps its bytes,
// and after a space, which only the editor makes, its one split falls between those two, which
// KaTeX draws in different font spans, and its first piece takes U+0678. Each row is in a cell
// and out of one. testdata/math-canonical-source.json holds them as literals and ranges of
// consecutive code points (mathSourceParts), which the browser decodes, so this function is their
// one definition.
func mathLargeCanonicalRows() []mathCanonicalRow {
	bmp := mathExpandParts(mathFallbackRanges())
	var rows []mathCanonicalRow
	for _, copies := range []int{1, 3} {
		body := strings.Repeat(verbDelimiters+bmp, copies) + "\U00010001"
		var canonical strings.Builder
		for index := range copies {
			delimiter := rune(0xffff - index)
			canonical.WriteString(`\verb`)
			canonical.WriteRune(delimiter)
			for high := delimiter + 1; high <= 0xffff; high++ {
				canonical.WriteRune(high)
			}
			canonical.WriteString(verbDelimiters)
			canonical.WriteString(bmp[:len(bmp)-3*(index+1)])
			canonical.WriteRune(delimiter)
		}
		canonical.WriteString(`\verb|`)
		for high := rune(0x10000 - copies); high <= 0xffff; high++ {
			canonical.WriteRune(high)
		}
		canonical.WriteString("\U00010001|")
		for _, cell := range []bool{false, true} {
			rows = append(rows, mathCanonicalRow{`\verb\` + body + `\`, cell, canonical.String()})
		}
		unclosed := `\verb\` + body
		rows = append(rows, mathCanonicalRow{unclosed, false, unclosed}, mathCanonicalRow{unclosed, true, canonical.String()})
	}
	first := verbDelimiters + strings.NewReplacer("\u0532", "", "\u0678", "").Replace(bmp) + "\u0532"
	closed := `\verb#` + first + "\u0678#"
	for _, cell := range []bool{false, true} {
		rows = append(rows, mathCanonicalRow{closed, cell, closed})
	}
	for _, cell := range []bool{false, true} {
		rows = append(rows, mathCanonicalRow{" " + closed, cell, "\\verb\u0678" + first + "\u0678\\verb|\u0678|"})
	}
	return rows
}

// mathSourceParts losslessly encodes a large source as literals and inclusive code-point ranges.
func mathSourceParts(source string) []any {
	chars := []rune(source)
	var parts []any
	var literal strings.Builder
	for index := 0; index < len(chars); {
		end := index + 1
		for end < len(chars) && chars[end] == chars[end-1]+1 {
			end++
		}
		if end-index < 3 {
			for _, char := range chars[index:end] {
				literal.WriteRune(char)
			}
		} else {
			if literal.Len() > 0 {
				parts = append(parts, literal.String())
				literal.Reset()
			}
			parts = append(parts, [2]rune{chars[index], chars[end-1]})
		}
		index = end
	}
	if literal.Len() > 0 {
		parts = append(parts, literal.String())
	}
	return parts
}

// mathFallbackRanges is every fallback delimiter (mathFallbackCandidate) as inclusive ranges of
// consecutive code points.
func mathFallbackRanges() []any {
	var candidates strings.Builder
	for char := rune(0xa1); char <= 0xffff; char++ {
		if mathFallbackCandidate(char) {
			candidates.WriteRune(char)
		}
	}
	return mathSourceParts(candidates.String())
}

// mathFallbackCandidate reports whether char, from U+00A1 to U+FFFF, is a fallback delimiter,
// found without the code under test: no White_Space and no surrogate.
func mathFallbackCandidate(char rune) bool {
	return !unicode.IsSpace(char) && !(0xd800 <= char && char <= 0xdfff)
}

// mathEachPart is a part of a shared source that writes before and then the code point, for each
// code point from Each[0] to Each[1].
type mathEachPart struct {
	Each   [2]rune `json:"each"`
	Before string  `json:"before"`
}

// mathExpandParts is the source that parts encode: literals, inclusive ranges of code points
// (mathSourceParts) and mathEachPart. The browser's math-testdata.ts decodes them the same way.
func mathExpandParts(parts []any) string {
	var source strings.Builder
	for _, part := range parts {
		switch part := part.(type) {
		case string:
			source.WriteString(part)
		case [2]rune:
			for char := part[0]; char <= part[1]; char++ {
				source.WriteRune(char)
			}
		case mathEachPart:
			for char := part.Each[0]; char <= part.Each[1]; char++ {
				source.WriteString(part.Before)
				source.WriteRune(char)
			}
		}
	}
	return source.String()
}

// mathTakenDelimiterRow is a shared source as parts, whether it stands in a cell, and the
// SHA-256 of its canonical form, which Go writes and the browser's form must match.
type mathTakenDelimiterRow struct {
	Source          []any  `json:"source"`
	Cell            bool   `json:"cell"`
	CanonicalSHA256 string `json:"canonical_sha256"`
}

// mathTakenDelimiterSource is the smallest source whose joined line leaves a verb whose delimiter
// is a line feed one delimiter at most: an unclosed `\verb` with each listed delimiter and each
// fallback but U+FFFF on the first line, 63,316 in all, then a verb delimited by line feeds that
// holds U+FFFF. Every delimiter it could take on the joined line would close an earlier verb.
func mathTakenDelimiterSource() []any {
	parts := []any{`\verb|\verb!\verb+\verb/\verb:\verb;\verb=`}
	for _, part := range mathFallbackRanges() {
		run, ok := part.([2]rune)
		if !ok {
			panic("mathFallbackRanges holds a literal")
		}
		run[1] = min(run[1], 0xfffe)
		parts = append(parts, mathEachPart{Each: run, Before: `\verb`})
	}
	return append(parts, "\\verb\n\uffff\n")
}

// mathTakenDelimiterRows is mathTakenDelimiterSource in a cell and out of one, with Go's canonical
// form's SHA-256.
func mathTakenDelimiterRows() []mathTakenDelimiterRow {
	parts := mathTakenDelimiterSource()
	source := mathExpandParts(parts)
	var rows []mathTakenDelimiterRow
	for _, cell := range []bool{false, true} {
		sum := sha256.Sum256([]byte(CanonicalInlineSource(source, cell)))
		rows = append(rows, mathTakenDelimiterRow{parts, cell, hex.EncodeToString(sum[:])})
	}
	return rows
}

// requireCanonicalReadsBack fails unless canonical, an inline formula's canonical form, is its own
// canonical form and reads back as the one formula of a paragraph, in a cell where cell says.
func requireCanonicalReadsBack(t *testing.T, name, canonical string, cell bool) {
	t.Helper()
	if again := CanonicalInlineSource(canonical, cell); again != canonical {
		t.Fatalf("%s cell=%t: the canonical form (%d bytes) is not its own: %d bytes", name, cell, len(canonical), len(again))
	}
	markdown := inlineFormulaMarkdown(canonical, cell)
	tree, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if sources := formulaSources(tree, "math_inline"); len(sources) != 1 || sources[0] != canonical {
		t.Fatalf("%s cell=%t: the formula's source does not read back", name, cell)
	}
	back, err := ReadBack(tree)
	if err != nil || !back.Equal(tree) {
		t.Fatalf("%s cell=%t: the tree does not read back: %v", name, cell, err)
	}
}

// requireOneClosure fails unless the first canonical pass over source closes a verb that no
// delimiter could keep unclosed, and the second, over the first pass's form, closes none.
func requireOneClosure(t *testing.T, name, source string, cell bool) {
	t.Helper()
	first, closed := canonicalInlinePass(source, cell)
	if !closed {
		t.Fatalf("%s cell=%t: the source did not reach a closure", name, cell)
	}
	if _, closedAgain := canonicalInlinePass(first, cell); closedAgain {
		t.Fatalf("%s cell=%t: the second run closed another verb", name, cell)
	}
}

// These shared probes require splitting, and hold both canonical bytes and read-back. The
// unclosed ones are closed at their line's end, so the rule runs a second time on them.
func TestMathLargeCanonicalVerbsAreFixedAndReadBack(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for index, row := range mathLargeCanonicalRows() {
		if strings.HasSuffix(row.Source, "\U00010001") {
			requireOneClosure(t, fmt.Sprintf("large row %d", index), row.Source, row.Cell)
		}
		got := CanonicalInlineSource(row.Source, row.Cell)
		if got != row.Canonical {
			t.Fatalf("large row %d cell=%t: canonical bytes differ (got %d, want %d)", index, row.Cell, len(got), len(row.Canonical))
		}
		requireCanonicalReadsBack(t, fmt.Sprintf("large row %d", index), got, row.Cell)
	}
}

// A verb delimited by line feeds whose joined line leaves it no delimiter that no earlier
// unclosed verb has is written so that no earlier verb closes at it, and the canonical form, in
// which the line's first unclosed verb is closed at the line's end, is its own and reads back.
func TestMathTakenDelimiterLineIsFixedAndReadsBack(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	source := mathExpandParts(mathTakenDelimiterSource())
	if len(source) != 504_637 {
		t.Fatalf("taken-delimiter source is %d bytes, want 504637", len(source))
	}
	// The final U+FFFF was content of the source's line-feed-delimited verb. It must still be
	// content, never ordinary math after an earlier verb closed at that verb's taken delimiter.
	joined := oneLineSource(source)
	last := strings.LastIndex(joined, "\uffff")
	held := false
	eachVerb(joined, func(verb verbToken) {
		if verb.end >= 0 && verb.at+verb.width <= last && last < verb.end-verb.width {
			held = true
		}
	})
	if !held {
		t.Fatal("the line-feed-delimited verb's content escaped its verb on the joined line")
	}
	for _, cell := range []bool{false, true} {
		requireOneClosure(t, "taken delimiters", source, cell)
		canonical := CanonicalInlineSource(source, cell)
		if strings.ContainsAny(canonical, "\u2028\u2029") {
			t.Fatalf("cell=%t: a temporary terminator delimiter reached the canonical form", cell)
		}
		requireCanonicalReadsBack(t, "taken delimiters", canonical, cell)
	}
}

// mathCanonicalEdges is the characters TestMathCanonicalInlineSource holds the canonical form's
// trimmed ends and Go's dollar rule to unicode.IsSpace with.
func mathCanonicalEdges() []rune {
	return []rune{'\t', '\v', '\f', ' ', '\u0085', '\u00a0', '\u1680', '\u2000', '\u2028', '\u202f', '\u3000', '\u200b', '\ufeff', 'x'}
}

// mathDollarRow is a markdown of one paragraph holding dollars, the inline content that paragraph
// reads as, and what Render writes of it.
type mathDollarRow struct {
	markdown string
	want     []*Node
	written  string
}

// mathDollarRows is the rows TestMathEscapedDollarBeforeAFormulaReadsAsPandocReadsIt holds the
// parse and Render to: a dollar written as an escape or a reference before a formula, and the
// tries of Pandoc's dollar reading, each `$` that can open trying the line from there to its first
// `$` outside a held `\text{…}` group.
func mathDollarRows() []mathDollarRow {
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	formula := func(source string, marks ...Mark) *Node {
		return &Node{Type: "math_inline", Marks: marks, Children: mathText(source)}
	}
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("u"), Title: Null[string]()}}}
	return []mathDollarRow{
		{"a\\$$y$\n", []*Node{text("a$"), formula("y")}, "a\\$$y$\n"},
		{"&#36;$x$\n", []*Node{text("$"), formula("x")}, "\\$$x$\n"},
		{"[&#36;$x$](u)\n", []*Node{text("$", link), formula("x", link)}, "[\\$$x$](u)\n"},
		{"a\\\\\\$$y$\n", []*Node{text("a\\$"), formula("y")}, "a\\\\\\$$y$\n"},
		{"a\\\\$$y$\n", []*Node{text("a\\$$y$")}, "a\\\\\\$\\$y\\$\n"},
		// A try whose first `$` stands after whitespace or before a digit fails, its opener is
		// text, and a later `$` may open.
		{"$a $b$\n", []*Node{text("$a "), formula("b")}, "\\$a $b$\n"},
		{"$x$5 y$\n", []*Node{text("$x"), formula("5 y")}, "\\$x$5 y$\n"},
		// A `$` inside a held `\text{…}` group ends no try: the group closes where its braces
		// balance, and an escaped brace counts nothing.
		{"$\\text{if $x>0$}$\n", []*Node{formula("\\text{if $x>0$}")}, "$\\text{if $x>0$}$\n"},
		{"$\\text{a $b$} + 1$\n", []*Node{formula("\\text{a $b$} + 1")}, "$\\text{a $b$} + 1$\n"},
		{"$\\text{\\}$x$}$\n", []*Node{formula("\\text{\\}$x$}")}, "$\\text{\\}$x$}$\n"},
		{"$\\text{a{b}$c$}$\n", []*Node{formula("\\text{a{b}$c$}")}, "$\\text{a{b}$c$}$\n"},
		{"$\\text{a$b}$\n", []*Node{formula("\\text{a$b}")}, "$\\text{a$b}$\n"},
		// No group is held after another control word, a space before the brace, an escaped
		// backslash, or where the braces do not balance on the line (`\\}` closes nothing).
		{"$\\textbf{if $x>0$}$\n", []*Node{text("$\\textbf{if "), formula("x>0"), text("}$")}, "\\$\\textbf{if $x>0$}\\$\n"},
		{"$\\textrm{if $x$}$\n", []*Node{text("$\\textrm{if "), formula("x"), text("}$")}, "\\$\\textrm{if $x$}\\$\n"},
		{"$\\text {if $x$}$\n", []*Node{text("$\\text {if "), formula("x"), text("}$")}, "\\$\\text {if $x$}\\$\n"},
		{"$a\\\\text{b$c$}$\n", []*Node{formula("a\\\\text{b"), text("c"), formula("}")}, "$a\\\\text{b$c$}$\n"},
		{"$\\text{a\\\\}$x$\n", []*Node{formula("\\text{a\\\\}"), text("x$")}, "$\\text{a\\\\}$x\\$\n"},
		{"$\\text{a $b$$\n", []*Node{text("$\\text{a "), formula("b"), text("$")}, "\\$\\text{a $b$\\$\n"},
		// A try that fails leaves the dollars inside the groups it held to open.
		{"$\\text{$x$}\n", []*Node{text("$\\text{"), formula("x"), text("}")}, "\\$\\text{$x$}\n"},
	}
}

// inlineReading is how the browser's test reads inline content: each text as ["text", its text]
// and each inline formula as ["formula", its source], in order, marks and the nodes around them
// left out.
func inlineReading(nodes []*Node) [][2]string {
	var reading [][2]string
	for _, node := range nodes {
		Walk(node, func(node *Node) bool {
			switch node.Type {
			case "text":
				reading = append(reading, [2]string{"text", node.Text})
			case "math_inline":
				reading = append(reading, [2]string{"formula", MathSource(node)})
				return false
			}
			return true
		})
	}
	return reading
}

// mathEdgeRow is a character and unicode.IsSpace's answer for it.
type mathEdgeRow struct {
	Edge  string `json:"edge"`
	Space bool   `json:"space"`
}

// mathDollarReading is a mathDollarRow as the browser's test reads it: the paragraph's inline
// content as inlineReading gives it.
type mathDollarReading struct {
	Markdown string      `json:"markdown"`
	Reads    [][2]string `json:"reads"`
	Written  string      `json:"written"`
}

type mathBoundaryReading struct {
	Name             string    `json:"name"`
	Tree             *jsonNode `json:"tree"`
	Canonical        *jsonNode `json:"canonical"`
	Written          string    `json:"written"`
	BrowserWritten   string    `json:"browser_written,omitempty"`
	BrowserCanonical *jsonNode `json:"browser_canonical,omitempty"`
}

type mathFootnoteGrammarRow struct {
	Math     bool   `json:"math"`
	Markdown string `json:"markdown"`
	Written  string `json:"written"`
}

func mathFootnoteGrammarRows() []mathFootnoteGrammarRow {
	const markdown = "See $ [^a}].\n\n[^a}]: Note.\n"
	return []mathFootnoteGrammarRow{
		{false, markdown, markdown},
		{true, markdown, "See \\$ [^a\\}].\n\n[^a\\}]: Note.\n"},
	}
}

// mathCanonicalSourceFile is testdata/math-canonical-source.json: the rows of
// TestMathCanonicalInlineSource and of TestMathEscapedDollarBeforeAFormulaReadsAsPandocReadsIt.
type mathCanonicalSourceFile struct {
	Canonical                         []mathCanonicalRow               `json:"canonical"`
	DollarMacros                      []mathCanonicalRow               `json:"dollar_macros"`
	Edges                             []mathEdgeRow                    `json:"edges"`
	DollarsBeforeAFormula             []mathDollarReading              `json:"dollars_before_a_formula"`
	Boundaries                        []mathBoundaryReading            `json:"boundaries"`
	LargeCanonical                    []mathLargeCanonicalRow          `json:"large_canonical"`
	TakenDelimiters                   []mathTakenDelimiterRow          `json:"taken_delimiters"`
	LineEndings                       []mathFormulaReading             `json:"line_endings"`
	NulFormulas                       []mathWrittenTree                `json:"nul_formulas"`
	TrailingBackslashes               []mathWrittenTree                `json:"trailing_backslashes"`
	FinalBreaks                       []mathWrittenTree                `json:"final_breaks"`
	FusedDelimiterRuns                []mathWrittenTree                `json:"fused_delimiter_runs"`
	AttentionWithoutLosslessReference []mathWrittenTree                `json:"attention_without_lossless_reference"`
	AttentionMarkers                  []mathWrittenTree                `json:"attention_markers"`
	AttentionUnmarked                 []mathWrittenTree                `json:"attention_unmarked"`
	AttentionMarkerRefusals           []mathWrittenTree                `json:"attention_marker_refusals"`
	AttentionStrikes                  []mathWrittenTree                `json:"attention_strikes"`
	AttentionLinkLabels               []mathWrittenTree                `json:"attention_link_labels"`
	AttentionReferences               []mathWrittenTree                `json:"attention_references"`
	MarkEdgeSpaces                    []mathWrittenTree                `json:"mark_edge_spaces"`
	AttentionCells                    []mathWrittenTree                `json:"attention_cells"`
	AttentionMarkOrders               []mathWrittenTree                `json:"attention_mark_orders"`
	AutolinkAddresses                 []mathWrittenTree                `json:"autolink_addresses"`
	NamedTexts                        []mathNamedTextRow               `json:"named_texts"`
	CellVerbArguments                 []mathCellVerbArgumentRow        `json:"cell_verb_arguments"`
	FenceEndings                      []mathFenceEndingRow             `json:"fence_endings"`
	KeptFormulaTexts                  []mathKeptFormulaText            `json:"kept_formula_texts"`
	KeptFormulaSources                []mathFormulaReading             `json:"kept_formula_sources"`
	FootnoteGrammars                  []mathFootnoteGrammarRow         `json:"footnote_grammars"`
	DisplayLineEndingContainers       []mathDisplayLineEndingContainer `json:"display_line_ending_containers"`
}

// mathLargeCanonicalRow is a mathLargeCanonicalRows row as the shared file holds it: its source and
// canonical form as literals and inclusive ranges of code points (mathSourceParts).
type mathLargeCanonicalRow struct {
	Source    []any `json:"source"`
	Cell      bool  `json:"cell"`
	Canonical []any `json:"canonical"`
}

// The browser editor's test of the canonical form and of a dollar before a formula (proof-editor's
// tests/math-canonical-source.test.ts) reads their rows from testdata/math-canonical-source.json,
// which holds them as this package's tests hold them: each edge with unicode.IsSpace's answer, and
// each dollar row's inline content as that test reads it (inlineReading).
func TestMathCanonicalSourceRowsAreTheBrowsersToo(t *testing.T) {
	file := mathCanonicalSourceFile{
		Canonical: mathCanonicalRows(), DollarMacros: mathDollarMacroRows(),
		TakenDelimiters: mathTakenDelimiterRows(), LineEndings: mathLineEndingRows(),
		NamedTexts: mathNamedTextRows(), CellVerbArguments: mathCellVerbArgumentRows(),
		FenceEndings: mathFenceEndingRows(), KeptFormulaTexts: mathKeptFormulaTexts(),
		KeptFormulaSources:          mathKeptFormulaSources(),
		FootnoteGrammars:            mathFootnoteGrammarRows(),
		DisplayLineEndingContainers: mathDisplayLineEndingContainers,
	}
	file.NulFormulas = sharedWrittenTrees(mathNulFormulaRows())
	file.TrailingBackslashes = sharedWrittenTrees(mathTrailingBackslashRows())
	file.FinalBreaks = sharedWrittenTrees(mathFinalBreakRows())
	file.FusedDelimiterRuns = sharedWrittenTrees(mathFusedDelimiterRunRows())
	file.AttentionWithoutLosslessReference = sharedWrittenTrees(mathAttentionWithoutLosslessReferenceRows())
	file.AttentionMarkers = sharedWrittenTrees(mathAttentionMarkerRows())
	file.AttentionUnmarked = sharedWrittenTrees(mathAttentionUnmarkedRows())
	file.AttentionMarkerRefusals = sharedWrittenTrees(mathAttentionMarkerRefusalRows())
	file.AttentionStrikes = sharedWrittenTrees(mathAttentionStrikeRows())
	file.AttentionLinkLabels = sharedWrittenTrees(mathAttentionLinkLabelRows())
	file.AttentionReferences = sharedWrittenTrees(mathAttentionReferenceRows())
	file.MarkEdgeSpaces = sharedWrittenTrees(mathMarkEdgeSpaceRows())
	file.AttentionCells = sharedWrittenTrees(mathAttentionCellRows())
	file.AttentionMarkOrders = sharedWrittenTrees(mathAttentionMarkOrderRows())
	file.AutolinkAddresses = sharedWrittenTrees(mathAutolinkAddressRows())
	for _, row := range mathLargeCanonicalRows() {
		file.LargeCanonical = append(file.LargeCanonical, mathLargeCanonicalRow{mathSourceParts(row.Source), row.Cell, mathSourceParts(row.Canonical)})
	}
	for _, edge := range mathCanonicalEdges() {
		file.Edges = append(file.Edges, mathEdgeRow{string(edge), unicode.IsSpace(edge)})
	}
	for _, row := range mathDollarRows() {
		file.DollarsBeforeAFormula = append(file.DollarsBeforeAFormula, mathDollarReading{row.markdown, inlineReading(row.want), row.written})
	}
	for _, row := range mathBoundaryRows(t) {
		shared := mathBoundaryReading{Name: row.name, Tree: row.tree.toJSON(), Canonical: row.canonical.toJSON(), Written: row.written, BrowserWritten: row.browserWritten}
		if row.browserCanonical != nil {
			shared.BrowserCanonical = row.browserCanonical.toJSON()
		}
		file.Boundaries = append(file.Boundaries, shared)
	}
	holdBrowsersFile(t, filepath.Join("testdata", "math-canonical-source.json"), file)
}

// mathContainer is a document holding one formula whose source is X, read by a build that
// creates math, so each source is held in each place a formula stands.
type mathContainer struct{ name, markdown string }

var (
	inlineMathContainers = []mathContainer{
		{"top level", inlineFormulaMarkdown("X", false)},
		{"tight list item", "- Item $X$ after\n- Next\n"},
		{"quote", "> Before $X$ after.\n"},
		{"table cell", "| h |\n| --- |\n| Before $X$ after |\n"},
	}
	displayMathContainers = []mathContainer{
		{"top level", "Above.\n\n$$\nX\n$$\n\nBelow.\n"},
		{"tight list item", "- Item\n  $$\n  X\n  $$\n- Next\n"},
		{"quote", "> $$\n> X\n> $$\n"},
	}
)

// withFormulaSource is template, a document holding one formula of nodeType whose source is X,
// with source in its place.
func withFormulaSource(t *testing.T, template *Node, nodeType, source string) *Node {
	t.Helper()
	tree := cloneNode(template)
	found := 0
	Walk(tree, func(node *Node) bool {
		if node.Type == nodeType && MathSource(node) == "X" {
			node.Children = mathText(source)
			found++
		}
		return true
	})
	if found != 1 {
		t.Fatalf("the template holds %d %s formulas whose source is X, want one", found, nodeType)
	}
	return tree
}

// formulaSources is the source of each formula of nodeType in tree, in document order.
func formulaSources(tree *Node, nodeType string) []string {
	var sources []string
	Walk(tree, func(node *Node) bool {
		if node.Type == nodeType {
			sources = append(sources, MathSource(node))
		}
		return true
	})
	return sources
}

// sourcePropertyFailure is how tree, written with Update by a build that creates math and read
// with Read, fails the source property, or "" where it holds: the tree Read gives holds want, the
// sources of its formulas of nodeType, and reads back from its rendering as itself.
func sourcePropertyFailure(tree *Node, nodeType string, want []string) string {
	EnsureBlockIDs(tree)
	doc := crdt.New(crdt.WithClientID(9))
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) }); err != nil {
		return fmt.Sprintf("Update refuses the tree: %v", err)
	}
	got, err := Read(fragment)
	if err != nil {
		return fmt.Sprintf("Read refuses the written tree: %v", err)
	}
	rendered, err := Render(got)
	if err != nil {
		return fmt.Sprintf("Render refuses the read tree: %v", err)
	}
	if sources := formulaSources(got, nodeType); strings.Join(sources, "\x00") != strings.Join(want, "\x00") || len(sources) != len(want) {
		return fmt.Sprintf("Read gives the sources %q, want %q (rendered %q)", sources, want, rendered)
	}
	back, err := ReadBack(got)
	if err != nil {
		return fmt.Sprintf("the rendering %q does not read back: %v", rendered, err)
	}
	if !back.Equal(got) {
		gotJSON, _ := got.JSON()
		backJSON, _ := back.JSON()
		return fmt.Sprintf("the rendering %q reads back as\n%s\nwant\n%s", rendered, backJSON, gotJSON)
	}
	return ""
}

// Every generated source reads back, written in each place a formula stands by a build that creates
// math: the tree Go's read of the written document gives reads back from its rendering as itself.
// An inline source reads as its canonical form (CanonicalInlineSource), a cell's in a table cell,
// and as no formula where that is empty, a source holding line endings and pipes included; a
// display source reads as it was written, a blank line, a whitespace line, a line of dollars and a
// line feed at either end included, in a tight list item too.
func TestMathSourcePropertyReadsBackInEveryContainer(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	sources := mathPropertySources()
	for _, family := range []struct {
		nodeType   string
		containers []mathContainer
	}{
		{"math_inline", inlineMathContainers},
		{"math_block", displayMathContainers},
	} {
		for _, container := range family.containers {
			t.Run(family.nodeType+"/"+container.name, func(t *testing.T) {
				template, err := Parse(container.markdown)
				if err != nil {
					t.Fatal(err)
				}
				failures := 0
				for _, source := range sources {
					want := []string{source}
					if family.nodeType == "math_inline" {
						want = nil
						if canonical := CanonicalInlineSource(source, container.name == "table cell"); canonical != "" {
							want = []string{canonical}
						}
					}
					tree := withFormulaSource(t, template, family.nodeType, source)
					if failure := sourcePropertyFailure(tree, family.nodeType, want); failure != "" {
						failures++
						if failures <= 8 {
							t.Errorf("source %q: %s", source, failure)
						}
					}
				}
				if failures > 0 {
					t.Errorf("%d of %d sources fail", failures, len(sources))
				}
			})
		}
	}
}

// eachInlineFormula calls visit with the source of each inline formula of node, in order, and
// whether it stands in a table cell.
func eachInlineFormula(node *Node, cell bool, visit func(source string, cell bool)) {
	if node.Type == "math_inline" {
		visit(MathSource(node), cell)
		return
	}
	cell = cell || tableCellNode(node.Type)
	for _, child := range node.Children {
		eachInlineFormula(child, cell, visit)
	}
}

// Every shared, large and property source is written between dollars, in a one-column cell and
// outside one, and read by the math reader. Each inline formula it gives keeps its bytes in its
// canonical form, whether the spelling holds the whole source as one formula or splits it into
// several or none. The reader holds the whole source as one formula exactly where
// readsBackAsItself says so. The spellings the reader refuses give no formula, and are counted.
func TestMathCanonicalInlineSourceKeepsReadableSources(t *testing.T) {
	rows := append(mathCanonicalRows(), mathDollarMacroRows()...)
	rows = append(rows, mathLargeCanonicalRows()...)
	taken := mathExpandParts(mathTakenDelimiterSource())
	for _, cell := range []bool{false, true} {
		rows = append(rows, mathCanonicalRow{Source: taken, Cell: cell})
	}
	for _, source := range mathPropertySources() {
		for _, cell := range []bool{false, true} {
			rows = append(rows, mathCanonicalRow{Source: source, Cell: cell})
		}
	}
	clip := func(text string) string {
		if len(text) > 160 {
			return text[:160] + "…"
		}
		return text
	}
	formulas, whole, refused := 0, 0, 0
	for index, row := range rows {
		markdown := inlineFormulaMarkdown(row.Source, row.Cell)
		var read []string
		tree, err := ParseRendered(markdown, true)
		if err != nil {
			refused++
			if refused <= 5 {
				t.Logf("row %d cell=%t: the reader refuses %q: %v", index, row.Cell, clip(markdown), err)
			}
		} else {
			eachInlineFormula(tree, false, func(source string, cell bool) {
				read = append(read, source)
				formulas++
				if got := CanonicalInlineSource(source, cell); got != source {
					t.Errorf("row %d cell=%t: the formula %q read from %q became %q", index, cell, clip(source), clip(markdown), clip(got))
				}
			})
		}
		one := len(read) == 1 && read[0] == row.Source
		if one {
			whole++
		}
		if readable := readsBackAsItself(row.Source, row.Cell); readable != one {
			t.Errorf("row %d cell=%t: readsBackAsItself(%q) = %t, but the reader gives %d formulas", index, row.Cell, clip(row.Source), readable, len(read))
		}
	}
	if formulas == 0 || whole == 0 {
		t.Fatalf("the reader gives %d formulas, %d of them a whole source: the property holds nothing", formulas, whole)
	}
	t.Logf("%d spellings: %d read as their whole source, %d formulas kept their bytes, %d refused by the reader", len(rows), whole, formulas, refused)
}

// Each readable verb spelling is read from Markdown and written back between the same dollars,
// byte for byte, in a table cell and outside one; a table's padding may change around it.
func TestMathReadableVerbDollarSpellingsAreWrittenUnchanged(t *testing.T) {
	for _, row := range mathReadBackIdentityRows() {
		spelling := "$" + escapeTablePipes(row.Source, row.Cell) + "$"
		markdown := inlineFormulaMarkdown(row.Source, row.Cell)
		if !readsBackAsItself(row.Source, row.Cell) {
			t.Fatalf("cell=%t: the reader did not hold %q", row.Cell, markdown)
		}
		tree, err := ParseRendered(markdown, true)
		if err != nil {
			t.Fatal(err)
		}
		if sources := formulaSources(tree, "math_inline"); len(sources) != 1 || sources[0] != row.Source {
			t.Fatalf("cell=%t: %q reads the sources %q", row.Cell, markdown, sources)
		}
		written, err := Render(tree)
		if err != nil || !strings.Contains(written, spelling) {
			t.Fatalf("cell=%t: %q writes %q, want it to hold %q: %v", row.Cell, markdown, written, spelling, err)
		}
		if back, err := ReadBack(tree); err != nil || !back.Equal(tree) {
			t.Fatalf("cell=%t: %q does not read back: %v", row.Cell, written, err)
		}
	}
}

// The shared rows and property sources hold the canonical form to its output and fixed point.
func TestMathCanonicalInlineSource(t *testing.T) {
	for _, row := range mathCanonicalRows() {
		if got := CanonicalInlineSource(row.Source, row.Cell); got != row.Canonical {
			t.Errorf("CanonicalInlineSource(%q, %t) = %q, want %q", row.Source, row.Cell, got, row.Canonical)
		}
		if again := CanonicalInlineSource(row.Canonical, row.Cell); again != row.Canonical {
			t.Errorf("CanonicalInlineSource(%q, %t) = %q, want the canonical form unchanged", row.Canonical, row.Cell, again)
		}
	}
	for _, source := range mathPropertySources() {
		for _, cell := range []bool{false, true} {
			canonical := CanonicalInlineSource(source, cell)
			if again := CanonicalInlineSource(canonical, cell); again != canonical {
				t.Errorf("CanonicalInlineSource(%q, %t) = %q, whose canonical form is %q", source, cell, canonical, again)
			}
		}
	}
	restore := CreateStagedForTest()
	defer restore()
	for _, edge := range mathCanonicalEdges() {
		space := unicode.IsSpace(edge)
		if trimmed := CanonicalInlineSource(string(edge)+"y"+string(edge), false) == "y"; trimmed != space {
			t.Errorf("%U: the canonical form drops it %t, unicode.IsSpace says %t", edge, trimmed, space)
		}
		for _, markdown := range []string{"a $" + string(edge) + "y$ b\n", "a $y" + string(edge) + "$ b\n"} {
			tree, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			if opens := len(formulaSources(tree, "math_inline")) == 1; opens == space {
				t.Errorf("%U: %q reads a formula %t, but the canonical form drops it %t", edge, markdown, opens, space)
			}
		}
	}
}

// A dollar written as a backslash escape or a character reference keeps no following `$` from
// opening a formula, as Pandoc reads it, on a build that creates math: `a\$$y$` is the text `a$`
// and the formula `y`, and `&#36;$x$` the text `$` and the formula `x`. Go writes a text dollar
// right before a formula as the browser editor's writer does, `\$`, and the writing reads back. A
// dollar written bare still keeps the next from opening: an escaped backslash escapes no dollar.
// A try stops at its first dollar outside backslash pairs and held text groups. A dollar that
// cannot close fails the try instead of extending it, leaving its opener as text. Each row's
// writing preserves the reading, and preserves a formula's source wherever dollars can hold it.
func TestMathEscapedDollarBeforeAFormulaReadsAsPandocReadsIt(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, row := range mathDollarRows() {
		t.Run(row.markdown, func(t *testing.T) {
			got, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: row.want}}}
			if !got.Equal(want) {
				gotJSON, _ := got.JSON()
				wantJSON, _ := want.JSON()
				t.Fatalf("%q reads\n%s\nwant\n%s", row.markdown, gotJSON, wantJSON)
			}
			if rendered, err := Render(got); err != nil || rendered != row.written {
				t.Fatalf("Render = %q, %v; want %q", rendered, err, row.written)
			}
			if back, err := ReadBack(got); err != nil || !back.Equal(got) {
				t.Fatalf("%q does not read back: %v", row.written, err)
			}
		})
	}
}

// mathWrittenTreeRow is a live tree, the exact text both writers write of it, and the tree that
// text reads back as in both engines. The browser takes these rows from the shared canonical-source
// file (mathWrittenTree).
type mathWrittenTreeRow struct {
	name        string
	tree, reads *Node
	written     string
}

// mathWrittenTree is a mathWrittenTreeRow as the shared file holds it.
type mathWrittenTree struct {
	Name    string    `json:"name"`
	Tree    *jsonNode `json:"tree"`
	Written string    `json:"written"`
	Reads   *jsonNode `json:"reads,omitempty"`
}

func sharedWrittenTrees(rows []mathWrittenTreeRow) []mathWrittenTree {
	shared := make([]mathWrittenTree, 0, len(rows))
	for _, row := range rows {
		var reads *jsonNode
		if !row.reads.Equal(row.tree) {
			reads = row.reads.toJSON()
		}
		shared = append(shared, mathWrittenTree{Name: row.name, Tree: row.tree.toJSON(), Written: row.written, Reads: reads})
	}
	return shared
}

// mathKeptTreeRow is a mathWrittenTreeRow whose written text reads back as its own tree.
func mathKeptTreeRow(name string, tree *Node, written string) mathWrittenTreeRow {
	return mathWrittenTreeRow{name: name, tree: tree, reads: tree, written: written}
}

// requireWrittenTreeReadsBack fails t unless RenderWritingMath writes row's tree as row's text
// exactly, that text reads back in its writing grammar as row's tree read, and a second save is fixed.
func requireWrittenTreeReadsBack(t *testing.T, row mathWrittenTreeRow) {
	t.Helper()
	current := row.tree
	for save := 1; save <= 2; save++ {
		written, math, err := RenderWritingMath(current)
		if err != nil || written != row.written {
			t.Errorf("%s: save %d writes %q, %v; want %q", row.name, save, written, err, row.written)
			return
		}
		back, err := ParseRendered(written, math)
		if err != nil {
			t.Errorf("%s: save %d reads %q: %v", row.name, save, written, err)
			return
		}
		if !back.Equal(row.reads) {
			t.Errorf("%s: save %d reads %q back as %s, want %s", row.name, save, written, inlineJSON(back.Children), inlineJSON(row.reads.Children))
			return
		}
		current = back
	}
}

// mathFinalBreakRows end a textblock holding a text-group formula in a final run of breaks that
// ends in a soft break. Both writers write that soft break as the space it draws as, as in a
// textblock holding no formula, and the space at the block's end as its reference: the browser's
// text-group writing must turn the soft break into that space before it writes, where its base
// writer would end the line. A hard break before it in a heading is left out: the two writers
// underline the setext heading it makes at different widths.
func mathFinalBreakRows() []mathWrittenTreeRow {
	formula := &Node{Type: "math_inline", Children: mathText(`\text{a}`)}
	text := &Node{Type: "text", Text: " b"}
	hard := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	soft := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}
	paragraph := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	}
	heading := func(children ...*Node) *Node {
		attrs := Attrs{Core: HeadingAttrs{ID: Some(""), Level: Some(float64(1))}}
		return &Node{Type: "doc", Children: []*Node{{Type: "heading", Attrs: attrs, Children: children}}}
	}
	return []mathWrittenTreeRow{
		{
			name:    "paragraph ending in a soft break after a text-group formula",
			tree:    paragraph(formula, text, soft),
			reads:   paragraph(formula, &Node{Type: "text", Text: " b "}),
			written: "$\\text{a}$ b&#32;\n",
		},
		{
			name:    "heading ending in a soft break after a text-group formula",
			tree:    heading(formula, text, soft),
			reads:   heading(formula, &Node{Type: "text", Text: " b "}),
			written: "# $\\text{a}$ b&#32;\n",
		},
		{
			name:    "paragraph ending in a hard then a soft break after a text-group formula",
			tree:    paragraph(formula, text, hard, soft),
			reads:   paragraph(formula, text, hard, &Node{Type: "text", Text: " "}),
			written: "$\\text{a}$ b\\\n&#32;\n",
		},
	}
}

func TestMathTextGroupFinalSoftBreaksAreWrittenAsSpaces(t *testing.T) {
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				defer CreateStagedForTest()()
			}
			for _, row := range mathFinalBreakRows() {
				t.Run(row.name, func(t *testing.T) {
					requireWrittenTreeReadsBack(t, row)
				})
			}
		})
	}
}

// mathTrailingBackslashRows is a text ending in a backslash right before a formula: both writers
// write that backslash escaped, since a bare one would escape the formula's opening dollar, and the
// writing reads back as the same text and formula.
func mathTrailingBackslashRows() []mathWrittenTreeRow {
	tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: `a\`},
		{Type: "math_inline", Children: mathText("y")},
	}}}}
	return []mathWrittenTreeRow{{name: "text ending in a backslash", tree: tree, written: "a\\\\$y$\n", reads: tree}}
}

func mathAttentionMark(kind string) Mark {
	switch kind {
	case "strong":
		return Mark{Type: kind, Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	case "emphasis":
		return Mark{Type: kind, Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}}
	default:
		return Mark{Type: kind}
	}
}

func mathAttentionText(value string, kinds ...string) *Node {
	node := &Node{Type: "text", Text: value}
	for _, kind := range kinds {
		node.Marks = append(node.Marks, mathAttentionMark(kind))
	}
	sortMarks(node.Marks)
	return node
}

const mathAttentionBlockBody = "**a&#97;***&#101;***.** and **word**\n"

// mathAttentionBlockRow keeps a formula in a block separate from the marks it makes the writer flank.
func mathAttentionBlockRow() mathWrittenTreeRow {
	afterFormula, _ := mathAttentionMarkerTrees()
	tree := afterFormula(
		mathAttentionText("aa", "strong"), mathAttentionText("e", "emphasis"),
		mathAttentionText(".", "strong"), mathAttentionText(" and "), mathAttentionText("word", "strong"),
	)
	return mathWrittenTreeRow{
		name: "a formula in another block selects only the necessary edges", tree: tree, reads: tree,
		written: "$x$\n\n" + mathAttentionBlockBody,
	}
}

func mathAttentionUnitContextRows() []mathWrittenTreeRow {
	text := mathAttentionText
	afterFormula, block := mathAttentionMarkerTrees()
	formula := func(strong bool) *Node {
		node := &Node{Type: "math_inline", Children: mathText("x")}
		if strong {
			node.Marks = []Mark{mathAttentionMark("strong")}
		}
		return node
	}
	return []mathWrittenTreeRow{
		mathKeptTreeRow("an interior FEFF keeps strong text before emphasized punctuation",
			afterFormula(text("\uFEFF"), text("\uFDD0a", "strong"), text(".", "emphasis")),
			"$x$\n\n\uFEFF**\uFDD0&#97;***.*\n"),
		mathKeptTreeRow("an interior FEFF keeps strong text before emphasized FEFF",
			afterFormula(text("\uFEFF"), text("\uFDD0a", "strong"), text("\uFEFF", "emphasis")),
			"$x$\n\n\uFEFF**\uFDD0&#97;***&#65279;*\n"),
		mathKeptTreeRow("an interior FEFF keeps emphasized text before strong punctuation",
			afterFormula(text("\uFEFF"), text("\uFDD0a", "emphasis"), text(".", "strong")),
			"$x$\n\n\uFEFF*\uFDD0&#97;***.**\n"),
		mathKeptTreeRow("an interior FEFF keeps emphasized text before strong FEFF",
			afterFormula(text("\uFEFF"), text("\uFDD0a", "emphasis"), text("\uFEFF", "strong")),
			"$x$\n\n\uFEFF*\uFDD0&#97;***&#65279;**\n"),
		mathKeptTreeRow("an interior FEFF keeps a common separator spelling",
			afterFormula(text("\uFEFF"), text("a", "strong"), text("\u0085", "emphasis")),
			"$x$\n\n\uFEFF"+mathSeparatedAttention("**", "a")+mathSeparatedAttention("*", "\u0085")+"\n"),
		mathKeptTreeRow("a leading FEFF stays text before separator-backed marks and a formula",
			block(text("\uFEFF"), text("\u0085", "strong"), text("\uFEFF", "emphasis"), formula(true)),
			"&#65279;"+mathSeparatedAttention("**", "\u0085")+mathSeparatedAttention("*", "\uFEFF")+mathSeparatedAttention("**", "$x$")+"\n"),
		mathKeptTreeRow("a leading FEFF stays text without an attention boundary",
			block(text("\uFEFF"), formula(false)), "&#65279;$x$\n"),
	}
}

func TestMathAttentionWholeSearchSharesReaderResults(t *testing.T) {
	// Not parallel: this observes the process-wide inline reader hook.
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				defer CreateStagedForTest()()
			}
			defer func() { readBackObserver = nil }()
			afterFormula, _ := mathAttentionMarkerTrees()
			tree := afterFormula(mathAttentionText("\u0085", "emphasis"))
			current := tree
			for range 2 {
				reads := make(map[inlineReadKey]int)
				readBackObserver = func(source string, reader inlineReader) {
					reads[inlineReadKey{source: source, reader: reader}]++
				}
				written, err := Render(current)
				readBackObserver = nil
				if err != nil {
					t.Fatal(err)
				}
				want := "$x$\n\n" + mathSeparatedAttention("*", "\u0085") + "\n"
				if written != want {
					t.Fatalf("single-span writing = %q; want %q", written, want)
				}
				currentReader, browserReader := false, false
				for key, count := range reads {
					if count != 1 {
						t.Errorf("reader parsed %q %d times; want once per effective source", key.source, count)
					}
					currentReader = currentReader || key.reader == inlineMarkdown
					browserReader = browserReader || key.reader == browserAttentionMarkdown
				}
				if !currentReader || !browserReader {
					t.Fatal("the writing was not checked under both attention readers")
				}
				back, err := ParseRendered(written, true)
				if err != nil || !back.Equal(tree) {
					t.Fatalf("%q reads as %v, %v; want the complete tree", written, back, err)
				}
				current = back
			}
		})
	}
}

// mathFusedDelimiterRunRows holds complete formula documents whose attention boundaries need
// references, including propagation through a one-code-point text and out through its other mark
// boundary. Letter classes must agree on both sides for each reader, even where Goldmark and
// micromark disagree on an astral symbol, and a digit written as a reference right after a formula
// is punctuation to both. Two equal masks and the browser reader's tilde-adjacent runs keep their
// ordinary spelling.
func mathFusedDelimiterRunRows() []mathWrittenTreeRow {
	mark, text := mathAttentionMark, mathAttentionText
	formulaSource := func(source, kind string) *Node {
		return &Node{Type: "math_inline", Children: mathText(source), Marks: []Mark{mark(kind)}}
	}
	formula := func(kind string) *Node { return formulaSource("x", kind) }
	apart := func(content ...*Node) []*Node {
		return append([]*Node{{Type: "math_inline", Children: mathText("x")}, text(" and ")}, content...)
	}
	var rows []mathWrittenTreeRow
	for _, row := range []struct {
		name    string
		content []*Node
		written string
	}{
		{"strong formula then emphasized text", []*Node{formula("strong"), text("e", "emphasis")}, "**$x$***&#101;*\n"},
		{"emphasized text then strong formula", []*Node{text("e", "emphasis"), formula("strong")}, "*&#101;***$x$**\n"},
		{"emphasized formula then strong text", []*Node{formula("emphasis"), text("e", "strong")}, "*$x$***&#101;**\n"},
		{"strong text then emphasized formula", []*Node{text("e", "strong"), formula("emphasis")}, "**&#101;***$x$*\n"},
		{"strong formula then emphasized formula", []*Node{formula("strong"), formula("emphasis")}, "**$x$***$x$*\n"},
		{"a digit referenced after a formula is punctuation beside a fused run", []*Node{formula("strong"), text("1", "strong"), text("a", "emphasis")}, "**$x$&#49;***&#97;*\n"},
		{"a formula apart from strong text ending in punctuation, emphasized text", apart(text("a.", "strong"), text("e", "emphasis")), "$x$ and **a.***&#101;*\n"},
		{"a reference propagates left through emphasis", []*Node{text("a", "strong"), text("e", "emphasis"), formula("strong")}, "**&#97;***&#101;***$x$**\n"},
		{"a reference propagates right through emphasis", []*Node{formula("strong"), text("e", "emphasis"), text("a", "strong")}, "**$x$***&#101;***&#97;**\n"},
		{"a reference propagates left through strong", []*Node{text("a", "emphasis"), text("e", "strong"), formula("emphasis")}, "*&#97;***&#101;***$x$*\n"},
		{"a reference propagates right through strong", []*Node{formula("emphasis"), text("e", "strong"), text("a", "emphasis")}, "*$x$***&#101;***&#97;*\n"},
		{"a reference propagates left through four texts", []*Node{text("a", "strong"), text("e", "emphasis"), text("b", "strong"), text("i", "emphasis"), formula("strong")}, "**&#97;***&#101;***&#98;***&#105;***$x$**\n"},
		{"a reference propagates right through four texts", []*Node{formula("strong"), text("i", "emphasis"), text("b", "strong"), text("e", "emphasis"), text("a", "strong")}, "**$x$***&#105;***&#98;***&#101;***&#97;**\n"},
		{"two strong letters before an emphasized formula", []*Node{text("ee", "strong"), formula("emphasis")}, "**e&#101;***$x$*\n"},
		{"two strong letters after an emphasized formula", []*Node{formula("emphasis"), text("ee", "strong")}, "*$x$***&#101;e**\n"},
		{"two emphasized letters before a strong formula", []*Node{text("ee", "emphasis"), formula("strong")}, "*e&#101;***$x$**\n"},
		{"two emphasized letters after a strong formula", []*Node{formula("strong"), text("ee", "emphasis")}, "**$x$***&#101;e*\n"},
		{"longer text and an unrelated word before a formula", []*Node{text("aa", "strong"), text("e", "emphasis"), formula("strong"), text(" and "), text("word", "strong")}, "**a&#97;***&#101;***$x$** and **word**\n"},
		{"longer text and an unrelated word after a formula", []*Node{text("word", "strong"), text(" and "), formula("strong"), text("e", "emphasis"), text("aa", "strong")}, "**word** and **$x$***&#101;***&#97;a**\n"},
		{"an astral letter after a strong formula", []*Node{formula("strong"), text("𠀡", "emphasis")}, "**$x$***&#131105;*\n"},
		{"an astral letter before a strong formula", []*Node{text("𠀡", "emphasis"), formula("strong")}, "*&#131105;***$x$**\n"},
		{"an astral letter is not truncated punctuation after a letter", apart(text("a", "strong"), text("𠀡", "emphasis")), "$x$ and **a***𠀡*\n"},
		{"an astral letter is not truncated punctuation before a letter", apart(text("𠀡", "emphasis"), text("a", "strong")), "$x$ and *𠀡***a**\n"},
		{"an astral letter is not truncated whitespace before a letter", apart(text("𓀀", "emphasis"), text("a", "strong")), "$x$ and *𓀀***a**\n"},
		{"an astral letter is not truncated whitespace after a letter", apart(text("a", "strong"), text("𓀀", "emphasis")), "$x$ and **a***𓀀*\n"},
		{"an astral symbol after a strong formula", []*Node{formula("strong"), text("😀", "emphasis")}, "**$x$***&#128512;*\n"},
		{"an astral symbol before a strong formula", []*Node{text("😀", "emphasis"), formula("strong")}, "*&#128512;***$x$**\n"},
		{"an astral symbol after an ASCII marked letter needs both references", apart(text("a", "strong"), text("😀", "emphasis")), "$x$ and **&#97;***&#128512;*\n"},
		{"an astral symbol before an ASCII marked letter needs both references", apart(text("😀", "emphasis"), text("a", "strong")), "$x$ and *&#128512;***&#97;**\n"},
		{"two astral symbols already agree in each reader", apart(text("😀", "strong"), text("𝄞", "emphasis")), "$x$ and **😀***𝄞*\n"},
		{"astral punctuation after an ASCII marked letter needs both references", apart(text("a", "strong"), text("𐄀", "emphasis")), "$x$ and **&#97;***&#65792;*\n"},
		{"a symbol reference propagates through the whole astral character to a symbol", []*Node{formula("strong"), text("😀", "emphasis"), text("𝄞", "strong")}, "**$x$***&#128512;***&#119070;**\n"},
		{"a symbol reference propagates to the outside following symbol", []*Node{formula("strong"), text("😀", "emphasis"), text("𝄞")}, "**$x$***&#128512;*&#119070;\n"},
		{"a symbol reference propagates to the outside preceding symbol", []*Node{text("𝄞"), text("😀", "emphasis"), formula("strong")}, "&#119070;*&#128512;***$x$**\n"},
		{"a raw astral symbol needs only the outside following reference", apart(text("😀", "emphasis"), text("a")), "$x$ and *😀*&#97;\n"},
		{"a raw astral symbol needs only the outside preceding reference", []*Node{{Type: "math_inline", Children: mathText("x")}, text(" and a"), text("😀", "emphasis")}, "$x$ and &#97;*😀*\n"},
		{"a tilde before a fused run needs no reference", apart(text("a", "strong"), text("x", "strong", "strike_through"), text("e", "emphasis")), "$x$ and **a~~x~~***e*\n"},
		{"a tilde after a fused run needs no reference", apart(text("e", "emphasis"), text("x", "strong", "strike_through"), text("a", "strong")), "$x$ and *e***~~x~~a**\n"},
		{"a reference propagates to the outside following letter", []*Node{formula("strong"), text("e", "emphasis"), text("x")}, "**$x$***&#101;*&#120;\n"},
		{"a reference propagates to the outside preceding letter", []*Node{text("x"), text("e", "emphasis"), formula("strong")}, "&#120;*&#101;***$x$**\n"},
		{"only the outside following edge and no unrelated word changes", []*Node{formula("strong"), text("e", "emphasis"), text("xx and "), text("word", "strong")}, "**$x$***&#101;*&#120;x and **word**\n"},
		{"only the outside preceding edge and no unrelated word changes", []*Node{text("word", "strong"), text(" and xx"), text("e", "emphasis"), formula("strong")}, "**word** and x&#120;*&#101;***$x$**\n"},
		{
			"formula and raw HTML reference-looking bytes stay literal",
			[]*Node{formulaSource("&#x78;", "strong"), text("e", "emphasis"), text("x"), {Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<!-- &#x78; -->")}}}},
			"**$&#x78;$***&#101;*&#120;<!-- &#x78; -->\n",
		},
	} {
		tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: row.content}}}
		rows = append(rows, mathWrittenTreeRow{name: row.name, tree: tree, written: row.written, reads: tree})
	}
	rows = append(rows, mathAttentionBlockRow(), mathAttentionWhitespaceInsideRow(), mathAttentionWaitingRow())
	return append(rows, mathAttentionUnitContextRows()...)
}

// mathAttentionWhitespaceInsideRow holds U+FEFF, a letter to Goldmark and whitespace to
// micromark, just inside a strong run that stands after an emoji, in a paragraph apart from the
// formula. The closure by both readers' letters references only the emoji, which leaves
// punctuation outside that run and whitespace inside it to micromark: the run would not open in
// micromark, and the browser's base writer would spell U+FEFF as a hexadecimal reference of its
// own. The completed closure references U+FEFF as well, and the run's end, beside that same
// character, is read once it does.
func mathAttentionWhitespaceInsideRow() mathWrittenTreeRow {
	afterFormula, _ := mathAttentionMarkerTrees()
	text := mathAttentionText
	tree := afterFormula(text(".", "strong"), text("😀"), text("\uFEFF", "strong"))
	return mathWrittenTreeRow{
		name: "a reference to U+FEFF just inside a strong run completes the emoji's closure", tree: tree, reads: tree,
		written: "$x$\n\n**.**&#128512;**&#65279;**\n",
	}
}

// mathAttentionWaitingRow holds one strong span over two components, in a paragraph apart from the
// formula: U+FEFF, a letter to Goldmark and whitespace to micromark, ends the text before the span,
// and an emphasized U+FEFF ends the span and the run. ".a" is two code points, so the span's
// opener and the emphasis's opener are two components. The opener's component references the
// U+FEFF before it and then reads the run's end, which fails while the emphasized U+FEFF, which
// only the later component references, stands raw beside it; so that transaction waits until every
// component has settled, and stands then, beside the later component's references to "a" and to
// the emphasized U+FEFF.
func mathAttentionWaitingRow() mathWrittenTreeRow {
	afterFormula, _ := mathAttentionMarkerTrees()
	text := mathAttentionText
	tree := afterFormula(text("p\uFEFF"), text(".a", "strong"), text("\uFEFF", "strong", "emphasis"))
	return mathWrittenTreeRow{
		name: "a component waits for the run's end until a later component references its character", tree: tree, reads: tree,
		written: "$x$\n\np&#65279;**.&#97;*&#65279;***\n",
	}
}

// A text that ends in a backslash right before a formula is written with that backslash escaped,
// `a\\$y$`, after the formula's canonical form is fixed: something follows the text in its block,
// so a bare backslash would escape the formula's opening dollar and read as the text `a$y$`. The
// writing reads back as the text `a\` and the formula `y`, and a second write is the first. The
// browser editor holds its writer to the same rows (testdata/math-canonical-source.json).
func TestMathBackslashEndingTheTextBeforeAFormulaIsWrittenEscapedAndReadsBack(t *testing.T) {
	defer CreateStagedForTest()()
	for _, row := range mathTrailingBackslashRows() {
		requireWrittenTreeReadsBack(t, row)
	}
}

func TestMathAttentionWrittenTreesReadBack(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, family := range []struct {
		name string
		rows func() []mathWrittenTreeRow
	}{
		{"fused-delimiters", mathFusedDelimiterRunRows},
		{"without-lossless-references", mathAttentionWithoutLosslessReferenceRows},
		{"alternate-markers", mathAttentionMarkerRows},
		{"unmarked", mathAttentionUnmarkedRows},
		{"marker-ownership", mathAttentionMarkerRefusalRows},
		{"strikethrough", mathAttentionStrikeRows},
		{"link-labels", mathAttentionLinkLabelRows},
		{"decimal-references", mathAttentionReferenceRows},
		{"mark-edge-spaces", mathMarkEdgeSpaceRows},
		{"cell-edge-spaces", mathAttentionCellRows},
		{"mark-orders", mathAttentionMarkOrderRows},
		{"autolink-addresses", mathAutolinkAddressRows},
	} {
		t.Run(family.name, func(t *testing.T) {
			for _, build := range mathBuilds {
				t.Run(build.name, func(t *testing.T) {
					if build.creating {
						defer CreateStagedForTest()()
					}
					for _, row := range family.rows() {
						t.Run(row.name, func(t *testing.T) {
							requireWrittenTreeReadsBack(t, row)
						})
					}
				})
			}
		})
	}
}

// mathSeparatedAttention is the last attention spelling: empty link labels add no
// inline nodes, and separate the delimiter from both its contents and its neighbours.
func mathSeparatedAttention(marker, value string) string {
	return "[]()" + marker + "[]()" + value + "[]()" + marker + "[]()"
}

// mathAttentionWithoutLosslessReferenceRows are textblocks whose attention cannot use a lossless
// reference everywhere it needs one, each written in the common spelling both readers retain:
// noncharacters and controls that numeric references cannot name, including components beside a
// formula's independently repairable attention.
func mathAttentionWithoutLosslessReferenceRows() []mathWrittenTreeRow {
	text := mathAttentionText
	afterFormula, block := mathAttentionMarkerTrees()
	apart := func(content ...*Node) *Node {
		children := append([]*Node{{Type: "math_inline", Children: mathText("x")}, text(" and ")}, content...)
		return block(children...)
	}
	formula := func() *Node {
		return &Node{Type: "math_inline", Children: mathText("x"), Marks: []Mark{mathAttentionMark("strong")}}
	}
	strong := func(value string) string { return mathSeparatedAttention("**", value) }
	emphasis := func(value string) string { return mathSeparatedAttention("*", value) }
	return []mathWrittenTreeRow{
		mathKeptTreeRow("a noncharacter after an emphasized astral symbol", apart(text("😀", "emphasis"), text("\uFDD0 end")), "$x$ and "+emphasis("😀")+"\uFDD0 end\n"),
		mathKeptTreeRow("a C0 control after an emphasized astral symbol", apart(text("😀", "emphasis"), text("\u0001 end")), "$x$ and "+emphasis("😀")+"\u0001 end\n"),
		mathKeptTreeRow("a C1 control beside adjacent strong and emphasis spans", apart(text("a", "strong"), text("\u0085", "emphasis")), "$x$ and "+strong("a")+emphasis("\u0085")+"\n"),
		mathKeptTreeRow(
			"a marked formula stays before an unnameable text edge",
			block(formula(), text("e", "emphasis"), text(" and "), text("😀", "emphasis"), text("\uFDD0 end")),
			strong("$x$")+emphasis("e")+" and "+emphasis("😀")+"\uFDD0 end\n",
		),
		mathKeptTreeRow(
			"a marked formula stays after an unnameable text edge",
			block(text("😀", "emphasis"), text("\uFDD0 and "), text("e", "emphasis"), formula()),
			emphasis("😀")+"\uFDD0 and "+emphasis("e")+strong("$x$")+"\n",
		),
		mathKeptTreeRow(
			"a longer text keeps its first letter and unnameable last edge",
			block(formula(), text("e", "emphasis"), text("x\uFDD0"), text("😀", "emphasis")),
			strong("$x$")+emphasis("e")+"x\uFDD0"+emphasis("😀")+"\n",
		),
		mathKeptTreeRow(
			"a longer text keeps its unnameable first edge and last letter",
			block(text("😀", "emphasis"), text("\uFDD0x"), text("e", "emphasis"), formula()),
			emphasis("😀")+"\uFDD0x"+emphasis("e")+strong("$x$")+"\n",
		),
		mathKeptTreeRow(
			"an adjacent attention pair stays before an unnameable text edge",
			apart(text("a", "strong"), text("😀", "emphasis"), text(" and "), text("😀", "emphasis"), text("\uFDD0 end")),
			"$x$ and "+strong("a")+emphasis("😀")+" and "+emphasis("😀")+"\uFDD0 end\n",
		),
		mathKeptTreeRow(
			"an adjacent attention pair stays after an unnameable text edge",
			apart(text("😀", "emphasis"), text("\uFDD0 and "), text("😀", "emphasis"), text("a", "strong")),
			"$x$ and "+emphasis("😀")+"\uFDD0 and "+emphasis("😀")+strong("a")+"\n",
		),
		mathKeptTreeRow(
			"a formula and adjacent emphasis spans retain an unnameable trailing edge",
			block(formula(), text("e", "emphasis"), text("a"), text("😀", "emphasis"), text("\uFDD0 end")),
			strong("$x$")+emphasis("e")+"a"+emphasis("😀")+"\uFDD0 end\n",
		),
		mathKeptTreeRow(
			"an emphasized FEFF before a noncharacter keeps every raw character",
			afterFormula(text("a", "strong"), text("\uFEFF", "emphasis"), text("\uFDD0")),
			"$x$\n\n"+strong("a")+emphasis("\uFEFF")+"\uFDD0\n",
		),
		mathKeptTreeRow(
			"an astral symbol and emphasized FEFF keep the plain letter between them",
			afterFormula(text("😀", "emphasis"), text("a"), text("\uFEFF", "emphasis"), text("\uFDD0")),
			"$x$\n\n"+emphasis("😀")+"a"+emphasis("\uFEFF")+"\uFDD0\n",
		),
		mathKeptTreeRow(
			"a marked formula stays before adjacent strong and FEFF emphasis spans",
			block(formula(), text("e", "emphasis"), text(" and "), text("a", "strong"), text("\uFEFF", "emphasis"), text("\uFDD0")),
			strong("$x$")+emphasis("e")+" and "+strong("a")+emphasis("\uFEFF")+"\uFDD0\n",
		),
		mathKeptTreeRow(
			"a marked formula stays after adjacent strong and FEFF emphasis spans",
			block(text("a", "strong"), text("\uFEFF", "emphasis"), text("\uFDD0 and "), text("e", "emphasis"), formula()),
			strong("a")+emphasis("\uFEFF")+"\uFDD0 and "+emphasis("e")+strong("$x$")+"\n",
		),
	}
}

// mathAttentionMarkerTrees is the paragraph after a formula, and a paragraph of its own, that the
// marker rows use.
func mathAttentionMarkerTrees() (afterFormula, block func(...*Node) *Node) {
	afterFormula = func(content ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{
			{Type: "paragraph", Children: []*Node{{Type: "math_inline", Children: mathText("x")}}},
			{Type: "paragraph", Children: content},
		}}
	}
	block = func(content ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: content}}}
	}
	return afterFormula, block
}

// mathAttentionMarkerRows holds components whose closure of references by both readers' letters
// would reference U+0085 or U+FDD0, which no numeric reference names, where the closure by
// micromark's letters alone leaves a run Goldmark misreads. Each takes the first palette of
// alternate markers that holds in both readers: strong written with `_`, or else emphasis written
// with `_` where a `__` would stand between letters to micromark, U+0085 being whitespace to
// Goldmark and a letter to micromark; each palette changes whole written spans, a span of strong
// shared by two texts and holding an emphasis among them; a `_` that closes before a letter takes
// that letter's reference; a formula's `$` beside the alternate run stays as it is; a neighbouring
// component keeps its own references; and a tilde text before the component is written in the
// spelling that escapes every tilde, as `\~`, as the browser writes it. A longer text's two ends
// are apart, so the same marks with one there keep the closure by both readers' letters and their
// markers. Where U+FEFF, whitespace to micromark, ends the run inside a strong written with `_`,
// the reference it takes at the junction before it lets the run's end close, so strong written
// with `_` holds though that end, read first, would not.
func mathAttentionMarkerRows() []mathWrittenTreeRow {
	text := mathAttentionText
	afterFormula, block := mathAttentionMarkerTrees()
	component := func() []*Node {
		return []*Node{text("a", "emphasis"), text("\uFDD0\u0085"), text("w", "emphasis"), text("x", "strong"), text("😀", "emphasis")}
	}
	formula := func(kind string) *Node {
		return &Node{Type: "math_inline", Children: mathText("x"), Marks: []Mark{mathAttentionMark(kind)}}
	}
	return []mathWrittenTreeRow{
		mathKeptTreeRow(
			"strong written with underscores separates both fused runs",
			afterFormula(component()...),
			"$x$\n\n*a*\uFDD0\u0085*w*__x__*😀*\n",
		),
		mathKeptTreeRow(
			"strong written with underscores after a tilde text in the spelling that escapes tildes",
			afterFormula(append([]*Node{text("~q~")}, component()...)...),
			"$x$\n\n\\~q\\~*a*\uFDD0\u0085*w*__x__*😀*\n",
		),
		mathKeptTreeRow(
			"emphasis written with underscores where strong's would stand between letters to micromark",
			afterFormula(text("a", "strong"), text("\uFDD0\u0085"), text("w", "strong"), text("x", "emphasis"), text("😀", "strong")),
			"$x$\n\n**a**\uFDD0\u0085**w**_x_**😀**\n",
		),
		mathKeptTreeRow(
			"a formula's reference stays beside a component written with underscores",
			block(formula("strong"), text("e", "emphasis"), text(" and "),
				text("a", "emphasis"), text("\uFDD0\u0085"), text("w", "emphasis"), text("x", "strong"), text("😀", "emphasis")),
			"**$x$***&#101;* and *a*\uFDD0\u0085*w*__x__*😀*\n",
		),
		mathKeptTreeRow(
			"a strong span shared by two texts is written with underscores at both its ends",
			afterFormula(text("a", "emphasis"), text("\uFDD0\u0085"), text("w", "emphasis"), text("x", "strong"), text("y", "strong", "emphasis"), text("😀", "emphasis")),
			"$x$\n\n*a*\uFDD0\u0085*w*__x*y*__*😀*\n",
		),
		mathKeptTreeRow(
			"an underscore run that closes before a letter takes the letter's reference",
			afterFormula(text("\uFDD0\u0085"), text("w", "emphasis"), text("😀", "strong"), text("y")),
			"$x$\n\n\uFDD0\u0085*w*__😀__&#121;\n",
		),
		mathKeptTreeRow(
			"a formula beside the underscore run keeps its syntax",
			block(text("a", "emphasis"), text("\uFDD0\u0085"), text("w", "emphasis"), text("x", "strong"), formula("emphasis")),
			"*a*\uFDD0\u0085*w*__x__*$x$*\n",
		),
		mathKeptTreeRow(
			"a longer text's other end keeps the closure by both readers' letters",
			afterFormula(text("a", "emphasis"), text("\uFDD0\u0085"), text("ww", "emphasis"), text("x", "strong"), text("😀", "emphasis")),
			"$x$\n\n*a*\uFDD0\u0085*w&#119;***&#120;***&#128512;*\n",
		),
		mathKeptTreeRow(
			"strong written with underscores holds once U+FEFF's reference lets the run's end close",
			afterFormula(text("a", "strong"), text("\uFDD0", "emphasis"), text("\uFEFF", "strong")),
			"$x$\n\n__a__*\uFDD0*__&#65279;__\n",
		),
	}
}

// In an attention writing of a document holding a formula, a tilde right before a strikethrough's
// `~~` is escaped `\~`, as the browser editor writes every tilde of phrasing: both readers read the
// `~~` after an escaped tilde as the strikethrough's. The emphasis makes the paragraph an attention
// writing.
func TestMathAttentionTildeBeforeAStrikethroughIsEscapedAsTheBrowserEscapesIt(t *testing.T) {
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				defer CreateStagedForTest()()
			}
			text := mathAttentionText
			afterFormula, _ := mathAttentionMarkerTrees()
			tree := afterFormula(text("x~"), text("b", "strike_through"), text("e", "emphasis"))
			requireWrittenTreeReadsBack(t, mathWrittenTreeRow{
				name: "a tilde before a strikethrough", tree: tree, reads: tree,
				written: "$x$\n\nx\\~~~b~~*e*\n",
			})
		})
	}
}

// These textblocks need more than a finite palette of attention markers. Whole-run
// readback rejects partial palettes and retains either a common base or separators.
func mathAttentionUnmarkedRows() []mathWrittenTreeRow {
	text := mathAttentionText
	afterFormula, block := mathAttentionMarkerTrees()
	apart := func(content ...*Node) *Node {
		children := append([]*Node{{Type: "math_inline", Children: mathText("x")}, text(" and ")}, content...)
		return block(children...)
	}
	strong := func(value string) string { return mathSeparatedAttention("**", value) }
	emphasis := func(value string) string { return mathSeparatedAttention("*", value) }
	formula := func() *Node {
		return &Node{Type: "math_inline", Children: mathText("x[]()"), Marks: []Mark{mathAttentionMark("strong")}}
	}
	return []mathWrittenTreeRow{
		mathKeptTreeRow(
			"an emphasized C1 control without a sibling attention boundary",
			afterFormula(text("\u0085", "emphasis")),
			"$x$\n\n"+emphasis("\u0085")+"\n",
		),
		mathKeptTreeRow(
			"an emphasized C1 control between strong letter and punctuation spans",
			apart(text("a", "strong"), text("\u0085", "emphasis"), text(".", "strong")),
			"$x$ and "+strong("a")+emphasis("\u0085")+strong(".")+"\n",
		),
		mathKeptTreeRow(
			"a strong C1 control after adjacent strong and emphasis spans",
			apart(text("a", "strong"), text(".", "emphasis"), text("\u0085", "strong")),
			"$x$ and "+strong("a")+emphasis(".")+strong("\u0085")+"\n",
		),
		mathKeptTreeRow(
			"a longer strong C1-control span after emphasized text",
			afterFormula(text(".", "strong"), text("a", "emphasis"), text("\uFDD0\u0085", "strong")),
			"$x$\n\n"+strong(".")+emphasis("a")+strong("\uFDD0\u0085")+"\n",
		),
		mathKeptTreeRow(
			"a longer noncharacter emphasis span between strong punctuation spans",
			afterFormula(text(".", "strong"), text("\uFDD0\u0085", "emphasis"), text(".", "strong")),
			"$x$\n\n"+strong(".")+emphasis("\uFDD0\u0085")+strong(".")+"\n",
		),
		mathKeptTreeRow(
			"a separator component before an exclamation and strikethrough",
			afterFormula(text(".", "strong"), text("\uFDD0\u0085", "emphasis"), text(".", "strong"), text(" q!"), text("r", "strike_through")),
			"$x$\n\n"+strong(".")+emphasis("\uFDD0\u0085")+strong(".")+" q\\!"+mathSeparatedAttention("~~", "r")+"\n",
		),
		mathKeptTreeRow(
			"a separator component before an exclamation and inline code",
			afterFormula(text(".", "strong"), text("\uFDD0\u0085", "emphasis"), text(".", "strong"), text(" q!"), text("r", "inlineCode")),
			"$x$\n\n"+strong(".")+emphasis("\uFDD0\u0085")+strong(".")+" q!`r`\n",
		),
		mathKeptTreeRow(
			"a separator component before an exclamation and a link",
			afterFormula(text(".", "strong"), text("\uFDD0\u0085", "emphasis"), text(".", "strong"), text(" q!"), &Node{
				Type: "text", Text: "r",
				Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("/target")}}}},
			}),
			"$x$\n\n"+strong(".")+emphasis("\uFDD0\u0085")+strong(".")+" q\\![r](/target)\n",
		),
		mathKeptTreeRow(
			"a longer noncharacter emphasis span before a strong C1 control",
			afterFormula(text(".", "strong"), text("\uFDD0a", "emphasis"), text("\u0085", "strong")),
			"$x$\n\n"+strong(".")+emphasis("\uFDD0a")+strong("\u0085")+"\n",
		),
		mathKeptTreeRow(
			"strong punctuation spans around longer noncharacter text",
			afterFormula(text(".", "strong"), text("a\uFDD0"), text(".", "strong")),
			"$x$\n\n"+strong(".")+"a\uFDD0"+strong(".")+"\n",
		),
		mathKeptTreeRow(
			"a marked formula before a longer noncharacter emphasis span",
			block(formula(), text("\uFDD0\u0085", "emphasis"), text(".", "strong")),
			strong("$x[]()$")+emphasis("\uFDD0\u0085")+strong(".")+"\n",
		),
		mathKeptTreeRow(
			"a marked formula after a longer noncharacter emphasis span",
			block(text(".", "strong"), text("\uFDD0\u0085", "emphasis"), formula()),
			strong(".")+emphasis("\uFDD0\u0085")+strong("$x[]()$")+"\n",
		),
	}
}

// These palettes would touch a text's underscore or change a span owned by another
// reference component. The common spelling retains every complete span instead.
func mathAttentionMarkerRefusalRows() []mathWrittenTreeRow {
	text := mathAttentionText
	afterFormula, _ := mathAttentionMarkerTrees()
	return []mathWrittenTreeRow{
		mathKeptTreeRow(
			"a text's own underscore beside an underscore run keeps the writer's markers",
			afterFormula(text("\uFDD0\u0085"), text("w", "emphasis"), text("😀", "strong"), text("_y")),
			"$x$\n\n\uFDD0\u0085"+mathSeparatedAttention("*", "w")+mathSeparatedAttention("**", "😀")+"\\_y\n",
		),
		mathKeptTreeRow(
			"a strong span closing at another component's boundary keeps the writer's markers",
			afterFormula(text("a", "emphasis"), text("\uFDD0\u0085"), text("w", "emphasis"), text("😀y", "strong"), text("😀", "emphasis")),
			"$x$\n\n"+mathSeparatedAttention("*", "a")+"\uFDD0\u0085"+mathSeparatedAttention("*", "w")+mathSeparatedAttention("**", "😀y")+mathSeparatedAttention("*", "😀")+"\n",
		),
	}
}

// mathAttentionLink is the link mark the link-label rows write their labels under.
func mathAttentionLink(node *Node) *Node {
	node.Marks = append(node.Marks, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("/target"), Title: Null[string]()}}})
	sortMarks(node.Marks)
	return node
}

// mathAttentionStrikeRows are strikethrough runs, which both writers plan as they plan strong and
// emphasis: a `~~` beside punctuation inside and a letter outside takes that letter's decimal
// reference; one beside U+0085, a letter to micromark and whitespace to Goldmark, or U+FEFF, the
// other way round, that no reference keeps as itself or that stands at a run's edge, is separated
// by empty links as strong and emphasis are, its neighbours with it.
func mathAttentionStrikeRows() []mathWrittenTreeRow {
	text := mathAttentionText
	afterFormula, _ := mathAttentionMarkerTrees()
	strike := func(value string) string { return mathSeparatedAttention("~~", value) }
	return []mathWrittenTreeRow{
		mathKeptTreeRow("a letter before a strikethrough over punctuation",
			afterFormula(text("a"), text(".", "strike_through")), "$x$\n\n&#97;~~.~~\n"),
		mathKeptTreeRow("letters around a strikethrough over punctuation",
			afterFormula(text("a"), text(".", "strike_through"), text("b")), "$x$\n\n&#97;~~.~~&#98;\n"),
		mathKeptTreeRow("a strikethrough over U+0085",
			afterFormula(text("\u0085", "strike_through")), "$x$\n\n"+strike("\u0085")+"\n"),
		mathKeptTreeRow("a strikethrough over punctuation before U+0085",
			afterFormula(text(".", "strike_through"), text("\u0085")), "$x$\n\n"+strike(".")+"\u0085\n"),
		mathKeptTreeRow("a strikethrough over U+FEFF",
			afterFormula(text("\uFEFF", "strike_through")), "$x$\n\n"+strike("\uFEFF")+"\n"),
		mathKeptTreeRow("a strong U+FEFF beside a strikethrough",
			afterFormula(text("\uFEFF", "strong"), text("a", "strike_through")),
			"$x$\n\n"+mathSeparatedAttention("**", "\uFEFF")+strike("a")+"\n"),
	}
}

// A link's opening must not split an attention span that already covers the preceding text.
// Milkdown keeps that span open before it opens the link, including when the link's marked text
// consists only of delimiter syntax. A label that cannot hold its own attention instead takes
// the links-inside candidate, splitting the link at the span's edges without changing its title.
func mathAttentionLinkLabelRows() []mathWrittenTreeRow {
	text, link := mathAttentionText, mathAttentionLink
	afterFormula, _ := mathAttentionMarkerTrees()
	rows := []mathWrittenTreeRow{
		mathKeptTreeRow("a strong U+0085 that is the whole label",
			afterFormula(link(text("\u0085", "strong"))), "$x$\n\n**[\u0085](/target)**\n"),
		mathKeptTreeRow("an emphasized U+0085 that opens the label",
			afterFormula(link(text("\u0085", "emphasis")), link(text("b"))), "$x$\n\n*[\u0085](/target)*[b](/target)\n"),
		mathKeptTreeRow("an emphasized U+FEFF that starts before the label",
			afterFormula(text("a", "emphasis"), link(text("\uFEFF", "emphasis")), link(text("b"))),
			"$x$\n\n*a[\uFEFF](/target)*[b](/target)\n"),
		mathKeptTreeRow("a strong U+0085 that ends after the label",
			afterFormula(link(text("a")), link(text("\u0085", "strong")), text("b", "strong")),
			"$x$\n\n[a](/target)**[\u0085](/target)b**\n"),
		mathKeptTreeRow("a strong span outlasts a link it opens inside",
			afterFormula(text("a", "strong"), link(text("~", "strong")), text("b", "strong")),
			"$x$\n\n**a[\\~](/target)b**\n"),
	}
	for _, kind := range []struct{ name, marker string }{{"strong", "**"}, {"emphasis", "*"}} {
		for _, symbol := range []struct{ name, text, escaped string }{
			{"tilde", "~", `\~`}, {"asterisk", "*", `\*`}, {"underscore", "_", `\_`},
			{"letter", "c", "c"}, {"punctuation", ".", "."},
		} {
			for _, titled := range []bool{false, true} {
				resource := "/target"
				title := Null[string]()
				if titled {
					resource += ` "label"`
					title = Some("label")
				}
				linked := func(node *Node) *Node {
					node.Marks = append(node.Marks, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("/target"), Title: title}}})
					sortMarks(node.Marks)
					return node
				}
				for _, quote := range []bool{false, true} {
					for _, position := range []string{"before", "after", "apart"} {
						content := []*Node{text("a", kind.name), linked(text(symbol.text, kind.name)), linked(text("b"))}
						body := kind.marker + "a[" + symbol.escaped + "](" + resource + ")" + kind.marker + "[b](" + resource + ")"
						formula := &Node{Type: "math_inline", Children: mathText("x")}
						switch position {
						case "before":
							content = append([]*Node{formula}, content...)
							body = "$x$" + body
						case "after":
							content = append(content, formula)
							body += "$x$"
						}
						block := &Node{Type: "paragraph", Children: content}
						if quote {
							block = &Node{Type: "blockquote", Children: []*Node{block}}
							body = "> " + body
						}
						tree := &Node{Type: "doc", Children: []*Node{block}}
						if position == "apart" {
							tree.Children = append([]*Node{{Type: "paragraph", Children: []*Node{formula}}}, tree.Children...)
							body = "$x$\n\n" + body
						}
						name := fmt.Sprintf("%s starts before %s link text/title=%t/quote=%t/formula=%s", kind.name, symbol.name, titled, quote, position)
						rows = append(rows, mathKeptTreeRow(name, tree, body+"\n"))
					}
				}
			}
		}
	}
	return rows
}

func TestMathAttentionLinkOrderWithoutAFormulaKeepsItsWriting(t *testing.T) {
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				defer CreateStagedForTest()()
			}
			text, link := mathAttentionText, mathAttentionLink
			tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				text("a", "strong"), link(text("~", "strong")), link(text("b")),
			}}}}
			requireWrittenTreeReadsBack(t, mathKeptTreeRow("a link crossing attention without a formula",
				tree, "**a**[**~**&#98;](/target)\n"))
		})
	}
}

// mathAttentionMarkOrderRows are texts whose marks both writers open as the browser editor's
// serializer does: a mark still open stays outside the marks a text opens, emphasis opens outside
// strong, a link split by the links-inside writing keeps a strikethrough open across it, and the
// planner reads the first text's marks in that order too, so a delimiter after a link's resource
// takes the reference the letter beside it needs. Where the links-inside writing splits two links
// of different destinations or titles, which marks continue is decided before either link moves.
func mathAttentionMarkOrderRows() []mathWrittenTreeRow {
	text, link := mathAttentionText, mathAttentionLink
	afterFormula, _ := mathAttentionMarkerTrees()
	code := func(value string, kinds ...string) *Node { return text(value, append(kinds, "inlineCode")...) }
	linkTo := func(node *Node, href string, title Attr[string]) *Node {
		node.Marks = append(node.Marks, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: title}}})
		sortMarks(node.Marks)
		return node
	}
	return []mathWrittenTreeRow{
		mathKeptTreeRow("strong emphasis before a strong link",
			afterFormula(text("a", "strong", "emphasis"), link(text("b", "strong"))), "$x$\n\n***a***[**b**](/target)\n"),
		mathKeptTreeRow("strong emphasis before an emphasized link",
			afterFormula(text("a", "strong", "emphasis"), link(text("b", "emphasis"))), "$x$\n\n***a**[b](/target)*\n"),
		mathKeptTreeRow("strong emphasis before a strong strikethrough",
			afterFormula(text("a", "strong", "emphasis"), text("b", "strong", "strike_through")), "$x$\n\n***a*****~~b~~**\n"),
		mathKeptTreeRow("strong emphasis before strong code",
			afterFormula(text("a", "strong", "emphasis"), code("b", "strong")), "$x$\n\n***&#97;*****`b`**\n"),
		mathKeptTreeRow("an emphasized link between strong emphasis and a letter",
			afterFormula(text("a", "strong", "emphasis"), link(text("b", "emphasis")), text("c")), "$x$\n\n***a**[b](/target)*&#99;\n"),
		mathKeptTreeRow("a strikethrough link around an emphasized one",
			afterFormula(link(text("a", "strike_through")), link(text("b", "emphasis", "strike_through")), link(text("c"))),
			"$x$\n\n~~[a](/target)*[b](/target)*~~[c](/target)\n"),
		mathKeptTreeRow("a strong U+0085 link before a strong emphasized link elsewhere",
			afterFormula(linkTo(text("\u0085", "strong"), "/a", Null[string]()), linkTo(text("b", "strong", "emphasis"), "/b", Null[string]())),
			"$x$\n\n**[\u0085](/a)*****[b](/b)***\n"),
		mathKeptTreeRow("a strong U+0085 link before a strong emphasized link with a title",
			afterFormula(linkTo(text("\u0085", "strong"), "/target", Null[string]()), linkTo(text("b", "strong", "emphasis"), "/target", Some("t"))),
			"$x$\n\n**[\u0085](/target)*****[b](/target \"t\")***\n"),
	}
}

// mathAutolinkAddressRows are URL links whose text is their address beside a formula: both writers
// write one in brackets where CommonMark's autolink takes its text, and as an explicit link with
// its destination between brackets where it holds an ASCII control or DEL, which no autolink takes,
// so that a literal dollar after it stays out of the link.
func mathAutolinkAddressRows() []mathWrittenTreeRow {
	row := func(name, url, after, written string) mathWrittenTreeRow {
		content := []*Node{{Type: "math_inline", Children: mathText("x")}, {Type: "text", Text: " "},
			{Type: "text", Text: url, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url), Title: Null[string]()}}}}}}
		if after != "" {
			content = append(content, &Node{Type: "text", Text: after})
		}
		return mathKeptTreeRow(name, &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: content}}}, written)
	}
	const control, del = "https://e.example/a\u0001b", "https://e.example/a\u007fb"
	return []mathWrittenTreeRow{
		row("an address", "https://e.example/a", "", "$x$ <https://e.example/a>\n"),
		row("an address holding a C0 control", control, "", "$x$ ["+control+"](<"+control+">)\n"),
		row("an address holding DEL", del, "", "$x$ ["+del+"](<"+del+">)\n"),
		row("an address holding a C0 control before a dollar", control, "$", "$x$ ["+control+"](<"+control+">)\\$\n"),
	}
}

// mathAttentionReferenceRows are attention runs beside U+FEFF, whitespace to micromark and a
// letter to Goldmark, where no planned junction stands: neither writer writes a reference of its
// own there, the browser's base writer none in hexadecimal, so each run is separated by empty
// links.
func mathAttentionReferenceRows() []mathWrittenTreeRow {
	text := mathAttentionText
	afterFormula, _ := mathAttentionMarkerTrees()
	autolink := &Node{Type: "text", Text: "https://e.example/a", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{
		Href: Some("https://e.example/a"), Title: Null[string](),
	}}}}}
	return []mathWrittenTreeRow{
		mathKeptTreeRow("an emphasized U+FEFF after a code span",
			afterFormula(text("a", "inlineCode"), text("\uFEFF", "emphasis")),
			"$x$\n\n`a`"+mathSeparatedAttention("*", "\uFEFF")+"\n"),
		mathKeptTreeRow("a strong U+FEFF after an autolink",
			afterFormula(autolink, text("\uFEFF", "strong")),
			"$x$\n\n<https://e.example/a>"+mathSeparatedAttention("**", "\uFEFF")+"\n"),
		mathKeptTreeRow("an emphasized underscore after a noncharacter shares the browser's escapes",
			afterFormula(text("\uFDD0"), text("_", "emphasis")),
			"$x$\n\n\uFDD0"+mathSeparatedAttention("*", "\\_")+"\n"),
		mathKeptTreeRow("an emphasized tilde after a noncharacter shares the browser's escapes",
			afterFormula(text("\uFDD0"), text("~", "emphasis")),
			"$x$\n\n\uFDD0"+mathSeparatedAttention("*", "\\~")+"\n"),
	}
}

// mathMarkEdgeSpaceRows are marks whose text is a space or ends in one, kept inside the mark in a
// document holding a formula: the space just inside a delimiter run is written as a decimal
// reference, which the plan reads as punctuation, and a link's space stays in its label. A mark
// over a tab alone beside a word mark of the other kind is written so too, and an astral character
// at either edge of that word mark is written as itself or as the plan's decimal reference: no
// writer gives the word mark the hexadecimal references the browser's base writer gives one beside
// a mark of spaces or tabs alone.
func mathMarkEdgeSpaceRows() []mathWrittenTreeRow {
	text, link := mathAttentionText, mathAttentionLink
	afterFormula, _ := mathAttentionMarkerTrees()
	rows := []mathWrittenTreeRow{
		mathKeptTreeRow("a letter before strong over a space",
			afterFormula(text("a"), text(" ", "strong")), "$x$\n\n&#97;**&#32;**\n"),
		mathKeptTreeRow("a link whose whole text is a space",
			afterFormula(link(text(" "))), "$x$\n\n[ ](/target)\n"),
		mathKeptTreeRow("strong over a text ending in a space before a letter",
			afterFormula(text("a ", "strong"), text("b")), "$x$\n\n**a&#32;**&#98;\n"),
	}
	for _, kinds := range []struct{ tab, word, tabRun, wordRun string }{
		{"strong", "emphasis", "**", "*"}, {"emphasis", "strong", "*", "**"},
	} {
		over := kinds.tab + " over a tab"
		tabbed := kinds.tabRun + "&#9;" + kinds.tabRun
		word := func(body string) string { return kinds.wordRun + body + kinds.wordRun }
		rows = append(rows,
			mathKeptTreeRow(over+" before "+kinds.word+" opening with U+1D400",
				afterFormula(text("\t", kinds.tab), text("\U0001D400b", kinds.word)),
				"$x$\n\n"+tabbed+word("&#119808;b")+"\n"),
			mathKeptTreeRow(kinds.word+" ending with U+1D400 before "+over,
				afterFormula(text("b\U0001D400", kinds.word), text("\t", kinds.tab)),
				"$x$\n\n"+word("b&#119808;")+tabbed+"\n"),
			mathKeptTreeRow(over+" before "+kinds.word+" ending with U+1D400 before a letter",
				afterFormula(text("\t", kinds.tab), text("b\U0001D400", kinds.word), text("c")),
				"$x$\n\n"+tabbed+word("&#98;\U0001D400")+"c\n"),
			mathKeptTreeRow("a letter before "+kinds.word+" opening with U+1D400 before "+over,
				afterFormula(text("a"), text("\U0001D400b", kinds.word), text("\t", kinds.tab)),
				"$x$\n\na"+word("\U0001D400&#98;")+tabbed+"\n"),
			mathKeptTreeRow(over+" before "+kinds.word+" ending with U+1F600 before a letter",
				afterFormula(text("\t", kinds.tab), text("b\U0001F600", kinds.word), text("c")),
				"$x$\n\n"+tabbed+word("&#98;\U0001F600")+"&#99;\n"),
			mathKeptTreeRow("a letter before "+kinds.word+" opening with U+1F600 before "+over,
				afterFormula(text("a"), text("\U0001F600b", kinds.word), text("\t", kinds.tab)),
				"$x$\n\n&#97;"+word("\U0001F600&#98;")+tabbed+"\n"),
		)
	}
	return rows
}

// mathAttentionCellRows are table cells after a formula whose own text opens or ends with a space,
// which both writers write as a decimal reference before they plan (mathWrittenEdges,
// writeCellEdgeWhitespace in math.ts): a one-space text there is a reference to both planners, no
// text a run's boundary reads, so a strikethrough over U+FEFF beside it is separated in both.
func mathAttentionCellRows() []mathWrittenTreeRow {
	text := mathAttentionText
	cell := func(content ...*Node) *Node {
		tree, err := ParseRendered("$x$\n\n| h |\n| --- |\n| A |\n", true)
		if err != nil {
			panic(err)
		}
		var replace func(*Node) bool
		replace = func(parent *Node) bool {
			for _, child := range parent.Children {
				if child.Type == "text" && child.Text == "A" {
					parent.Children = content
					return true
				}
				if replace(child) {
					return true
				}
			}
			return false
		}
		if !replace(tree) {
			panic("the table template has no A cell")
		}
		// The shared file holds each row byte for byte, so the template's minted ids give way to
		// fixed ones.
		next := 0
		Walk(tree, func(node *Node) bool {
			if node.ID() != "" {
				next++
				node.Attrs = node.Attrs.withID(fmt.Sprintf("cell-row-%d", next))
			}
			return true
		})
		return tree
	}
	strike := mathSeparatedAttention("~~", "\uFEFF")
	return []mathWrittenTreeRow{
		mathKeptTreeRow("a strikethrough over U+FEFF before a cell's trailing space",
			cell(text("\uFEFF", "strike_through"), text(" ")), "$x$\n\n| h |\n| --- |\n| "+strike+"&#32; |\n"),
		mathKeptTreeRow("a strikethrough over U+FEFF after a cell's leading space",
			cell(text(" "), text("\uFEFF", "strike_through")), "$x$\n\n| h |\n| --- |\n| &#32;"+strike+" |\n"),
		mathKeptTreeRow("an unmarked cell text with a space at each edge",
			cell(text(" b c ")), "$x$\n\n| h |\n| --- |\n| &#32;b c&#32; |\n"),
		mathKeptTreeRow("a cell's leading space before an autolink",
			cell(text(" "), &Node{Type: "text", Text: "https://e.example/a", Marks: []Mark{{Type: "link",
				Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://e.example/a"), Title: Null[string]()}}}}}),
			"$x$\n\n| h |\n| --- |\n| &#32;<https://e.example/a> |\n"),
	}
}

func TestMathAttentionSeparatorsStayOutsideLabelsAndSources(t *testing.T) {
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				defer CreateStagedForTest()()
			}
			for _, prefix := range []string{"!", "\\", "[", "literal []() ", "\uFEFF"} {
				text := mathAttentionText
				label := text("label []()", "strong")
				label.Marks = append([]Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{
					Href: Some("/target"), Title: Null[string](),
				}}}}, label.Marks...)
				tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
					text(prefix), text(".", "strong"), text("\uFDD0\u0085", "emphasis"), text(".", "strong"),
					text(" literal []() "), label, text(" "), text("[]()", "emphasis", "inlineCode"), text(" "),
					{Type: "math_inline", Children: mathText("x[]()")}, text(" "),
					{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("image"), Alt: Some("[]()"), Title: Null[string]()}}},
					{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<!-- []() -->")}}},
				}}}}
				current := tree
				var first string
				for save := range 2 {
					written, err := Render(current)
					if err != nil {
						t.Fatal(err)
					}
					if save == 0 {
						first = written
					} else if written != first {
						t.Fatalf("second save = %q; want %q", written, first)
					}
					back, err := ParseRendered(written, true)
					if err != nil || !back.Equal(tree) {
						t.Fatalf("%q reads as %v, %v; want the original labels, sources and marks", written, back, err)
					}
					current = back
				}
			}
		})
	}
}

func TestMathAttentionSeparatorsReadBackInTableCells(t *testing.T) {
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				defer CreateStagedForTest()()
			}
			text := mathAttentionText
			for _, content := range [][]*Node{
				{text("\u0085", "emphasis")},
				{text(".", "strong"), text("\uFDD0\u0085", "emphasis"), text(".", "strong")},
			} {
				tree, err := ParseRendered("$x$\n\n| h |\n| --- |\n| A |\n", true)
				if err != nil {
					t.Fatal(err)
				}
				var replace func(*Node) bool
				replace = func(parent *Node) bool {
					for _, child := range parent.Children {
						if child.Type == "text" && child.Text == "A" {
							parent.Children = content
							return true
						}
						if replace(child) {
							return true
						}
					}
					return false
				}
				if !replace(tree) {
					t.Fatal("the table template has no A cell")
				}
				current := tree
				var first string
				for save := range 2 {
					written, err := Render(current)
					if err != nil {
						t.Fatal(err)
					}
					if save == 0 {
						first = written
					} else if written != first {
						t.Fatalf("second table save = %q; want %q", written, first)
					}
					back, err := ParseRendered(written, true)
					if err != nil || !back.Equal(tree) {
						t.Fatalf("%q reads as %v, %v; want every cell's original tree", written, back, err)
					}
					current = back
				}
			}
		})
	}
}

func TestMathAttentionSeparatorsLeaveNoFormulaWritingUnchanged(t *testing.T) {
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				defer CreateStagedForTest()()
			}
			text := mathAttentionText
			tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				text(".", "strong"), text("\uFDD0\u0085", "emphasis"), text(".", "strong"),
			}}}}
			want := "**.***\uFDD0\u0085***.**\n"
			if written, err := Render(tree); err != nil || written != want {
				t.Fatalf("no-formula writing = %q, %v; want %q", written, err, want)
			}
			// A text's leading U+FEFF is written as a reference, as main writes it, so a reader of the
			// whole text keeps it as content (TestRenderWritesALeadingByteOrderMarkOfTheTextAsAReference).
			plain := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: mathText("\uFEFFplain")}}}
			if written, err := Render(plain); err != nil || written != "&#xFEFF;plain\n" {
				t.Fatalf("no-formula FEFF writing = %q, %v; want main's leading reference", written, err)
			}
		})
	}
}

// mathFormulaReading is a Markdown text and the source of each inline formula both readers read
// from it, in order.
type mathFormulaReading struct {
	Markdown string   `json:"markdown"`
	Formulas []string `json:"formulas"`
}

// mathLineEndingRows holds each line ending, CR, CR LF and LF: no formula crosses one, a balanced
// `\text{` group ends at one, and a try after one reads the held groups of its own line.
func mathLineEndingRows() []mathFormulaReading {
	var rows []mathFormulaReading
	for _, ending := range []string{"\r", "\r\n", "\n"} {
		rows = append(rows,
			mathFormulaReading{inlineFormulaMarkdown("a"+ending+"b", false), []string{}},
			mathFormulaReading{inlineFormulaMarkdown("\\text{a"+ending+"b}", false), []string{}},
			mathFormulaReading{"$\\text{a" + ending + "$b$}$ after.\n", []string{"b"}},
			mathFormulaReading{"$\\text{a}x" + ending + "$\\text{$x$}$ after.\n", []string{"\\text{$x$}"}},
			mathFormulaReading{"$a$" + ending + "$b$\n", []string{"a", "b"}},
		)
	}
	return rows
}

// Go reads each line-ending row as a stored rendering in the math grammar and ends a formula's
// try at every line ending, as the browser's reader does. A lone CR reaches the dollar scan only
// where the line-feed reading refuses the text and parseMarkdown reads it again as written; there
// the try ends at the CR (dollarLineOf), so `$a`, a lone CR and the leaf directive `::x$` read no
// formula. That row is Go's alone: the browser has no second reading, so it stays out of
// mathLineEndingRows, which the browser's fixture is written from.
func TestMathInlineFormulaEndsAtEveryLineEnding(t *testing.T) {
	for _, row := range append(mathLineEndingRows(), mathFormulaReading{"$a\r::x$\n", []string{}}) {
		tree, err := ParseRendered(row.Markdown, true)
		if err != nil {
			t.Fatalf("%q: %v", row.Markdown, err)
		}
		if got := formulaSources(tree, "math_inline"); !slices.Equal(got, row.Formulas) {
			t.Errorf("%q reads the formulas %q, want %q", row.Markdown, got, row.Formulas)
		}
	}
}

// mathNamedReadBackSources are sources Markdown spells whose formula bytes both writers keep: a
// cell's split verb in a group, alone and as a macro's argument, and a source that defines `\?`
// as `$` inside a text group and hands `\?` to a macro where a bare dollar would close the formula.
var mathNamedReadBackSources = []string{
	`{\verb!a\!\verb!|b!}`,
	`\def\a#1{}\a{\verb!a\!\verb!|b!}x`,
	`\@secondoftwo\text{\def\?{$}}\def\a#1{\text{#1x#1}}\a\?\a\?`,
}

// mathNamedTextRow records both writers' complete spellings of one named source: alone in a
// paragraph, which both write alike, and in a one-column table, which each spells its own way.
type mathNamedTextRow struct {
	Paragraph       string   `json:"paragraph"`
	Markdown        string   `json:"markdown"`
	BrowserMarkdown string   `json:"browser_markdown"`
	Formulas        []string `json:"formulas"`
}

// In a table cell both readers unescape each `|` of a formula's source. The browser pads the
// header and delimiter to the body cell's width (proof-editor/tests/paste-matrix.test.ts); Go does
// not. These are exact expected outputs, not a normalization of either writer's actual output.
func mathNamedTextRows() []mathNamedTextRow {
	var rows []mathNamedTextRow
	for _, source := range mathNamedReadBackSources {
		cell := "Before $" + escapeTablePipes(source, true) + "$ after."
		body := "| " + cell + " |\n"
		rows = append(rows, mathNamedTextRow{
			Paragraph:       inlineFormulaMarkdown(source, false),
			Markdown:        inlineFormulaMarkdown(source, true),
			BrowserMarkdown: "| h" + strings.Repeat(" ", len(cell)) + "|\n| " + strings.Repeat("-", len(cell)) + " |\n" + body,
			Formulas:        []string{source},
		})
	}
	return rows
}

// Both readers take each named source's paragraph and both table spellings as that one formula.
// Go writes the paragraph back byte for byte and either table as exactly its own spelling, and a
// second save of what it wrote changes nothing.
func TestMathNamedSourcesReadAndWriteExactGoSpellings(t *testing.T) {
	for _, row := range mathNamedTextRows() {
		for _, pair := range [][2]string{{row.Paragraph, row.Paragraph}, {row.Markdown, row.Markdown}, {row.BrowserMarkdown, row.Markdown}} {
			markdown, want := pair[0], pair[1]
			written := markdown
			for save := 1; save <= 2; save++ {
				tree, err := ParseRendered(written, true)
				if err != nil {
					t.Fatalf("save %d of %q: %v", save, markdown, err)
				}
				if got := formulaSources(tree, "math_inline"); !slices.Equal(got, row.Formulas) {
					t.Errorf("save %d of %q reads the formulas %q, want %q", save, markdown, got, row.Formulas)
				}
				if written, err = Render(tree); err != nil || written != want {
					t.Errorf("save %d of %q writes %q, want the exact Go spelling %q: %v", save, markdown, written, want, err)
					break
				}
			}
		}
	}
}

// mathKeptFormulaText is a whole Markdown text, the source of each inline formula a creating build
// reads from it, in order, and the exact text each writer writes of the tree it reads: Written is
// Go's, and the browser editor's too where BrowserWritten is empty.
type mathKeptFormulaText struct {
	Markdown       string   `json:"markdown"`
	Formulas       []string `json:"formulas"`
	Written        string   `json:"written"`
	BrowserWritten string   `json:"browser_written,omitempty"`
}

// mathKeptFormulaTexts are whole texts whose formulas both writers write back with their bytes,
// where the writer reads what follows a formula on its line after the formula's source is fixed.
// An isolated source cannot show such a pass. In the first, the formula's `\text{` stands in a verb,
// whose content KaTeX draws as written, and the link destination's `\}` closes no group of the
// dollar scan, though the destination reads as `u}`: a space written into that `\text{` would
// change both the formula's bytes and its drawing. In the next two, a formula opens right after
// the closing dollar of the formula before it, alone and between words: both readers read the two
// formulas there, as Pandoc does, and both writers write them with nothing between. Each later
// text puts the first text's formula before another kind of `}` the dollar scan reads as closing
// no group: in a link's title and in an image's destination and title, which both writers write
// `\}` as the text spells it; in a destination spelled `&#125;`, which they write `\}`; and in a
// code span, which they write as it stands. One more puts it before an autolink whose address
// holds a backtick and a brace spelled `%7D`, which both writers keep as it stands, between angle
// brackets. An autolink whose address holds `\}` is a kept source instead (mathKeptFormulaSources).
func mathKeptFormulaTexts() []mathKeptFormulaText {
	return []mathKeptFormulaText{
		{
			Markdown: "Before $\\verb|\\text{a|$ [link](u\\}) after.\n",
			Formulas: []string{"\\verb|\\text{a|"},
			Written:  "Before $\\verb|\\text{a|$ [link](u\\}) after.\n",
		},
		{
			Markdown: "$x$$y$\n",
			Formulas: []string{"x", "y"},
			Written:  "$x$$y$\n",
		},
		{
			Markdown: "a $x$$y$ b\n",
			Formulas: []string{"x", "y"},
			Written:  "a $x$$y$ b\n",
		},
		{
			Markdown: "Before $\\verb|\\text{a|$ [link](u \"t\\}\") after.\n",
			Formulas: []string{"\\verb|\\text{a|"},
			Written:  "Before $\\verb|\\text{a|$ [link](u \"t\\}\") after.\n",
		},
		{
			Markdown: "Before $\\verb|\\text{a|$ ![i](u\\}) after.\n",
			Formulas: []string{"\\verb|\\text{a|"},
			Written:  "Before $\\verb|\\text{a|$ ![i](u\\}) after.\n",
		},
		{
			Markdown: "Before $\\verb|\\text{a|$ ![i](u \"t\\}\") after.\n",
			Formulas: []string{"\\verb|\\text{a|"},
			Written:  "Before $\\verb|\\text{a|$ ![i](u \"t\\}\") after.\n",
		},
		// The reference reads as the `}` the first text's escape does, and is written back as that
		// escape, so this text's writing differs from its markdown.
		{
			Markdown: "Before $\\verb|\\text{a|$ [link](u&#125;) after.\n",
			Formulas: []string{"\\verb|\\text{a|"},
			Written:  "Before $\\verb|\\text{a|$ [link](u\\}) after.\n",
		},
		{
			Markdown: "Before $\\verb|\\text{a|$ <https://x/`%7D> after.\n",
			Formulas: []string{"\\verb|\\text{a|"},
			Written:  "Before $\\verb|\\text{a|$ <https://x/`%7D> after.\n",
		},
		{
			Markdown: "Before $\\verb|\\text{a|$ `\\}` after.\n",
			Formulas: []string{"\\verb|\\text{a|"},
			Written:  "Before $\\verb|\\text{a|$ `\\}` after.\n",
		},
		// A soft LF is the same text space on the next read; it must not become a space inside
		// the valid verb. The old contextual `\text {` fallback fails this exact output.
		{
			Markdown: "Before $\\verb|\\text{a|$\n`}` after.\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "Before $\\verb|\\text{a|$\n`}` after.\n",
		},
		// The two LF padding characters read as no part of the code value. A leading LF and
		// trailing space give that same value and keep its brace off the formula's line.
		{
			Markdown: "Before $\\verb|\\text{a|$`\n}\n` after.\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "Before $\\verb|\\text{a|$`\n} ` after.\n",
		},
		{
			Markdown: "Before $\\verb|\\text{a|$\n<i data-x=\"}\"> after.\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "Before $\\verb|\\text{a|$\n<i data-x=\"}\"> after.\n",
		},
		// An escapable prose closer above a held opener stays escaped, rather than popping the
		// ordinary brace and exposing the held opener to the code span's unescapable closer.
		{
			Markdown: "Before $\\verb|\\text{a|${\\}`}` after.\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "Before $\\verb|\\text{a|${\\}`}` after.\n",
		},
		{
			Markdown: "**Before $\\verb|\\text{a|$\n`}` after.**\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "**Before $\\verb|\\text{a|$\n`}` after.**\n",
		},
		// Backticks in the would-be info string keep the source's three-backtick span from
		// opening a code block. Both boundary writers now use its free one-backtick fence,
		// which cannot open a block even without backticks in the first value line.
		{
			Markdown: "Before $\\verb|\\text{a|$\n```x}``\ny``` after.\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "Before $\\verb|\\text{a|$\n`x}``\ny` after.\n",
		},
		// Both references and definitions use the math grammar's label spelling. The first
		// source has no line slot; the second shows that a decoded brace needs no forced LF.
		{
			Markdown: "Before $\\verb|\\text{a|$[^a\\}].\n\n[^a\\}]: Note.\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "Before $\\verb|\\text{a|$[^a\\}].\n\n[^a\\}]: Note.\n",
		},
		{
			Markdown: "Before $\\verb|\\text{a|$\n[^a}].\n\n[^a}]: Note.\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "Before $\\verb|\\text{a|$ [^a\\}].\n\n[^a\\}]: Note.\n",
		},
		{
			Markdown: "Before $\\text{a$[^a\\}].\n\n[^a\\}]: Note.\n",
			Formulas: []string{`\text{a`},
			Written:  "Before $\\text{a$[^a\\}].\n\n[^a\\}]: Note.\n",
		},
		{
			Markdown: "Before $\\text{a$\n[^a}].\n\n[^a}]: Note.\n",
			Formulas: []string{`\text{a`},
			Written:  "Before $\\text{a$ [^a\\}].\n\n[^a\\}]: Note.\n",
		},
		{
			Markdown: "Before $\\verb|\\text{a|$\n[^a]<i data-x=\"}\"> after.\n\n[^a]: Note.\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "Before $\\verb|\\text{a|$\n[^a]<i data-x=\"}\"> after.\n\n[^a]: Note.\n",
		},
		// The code span's `}` stands on its next line, after a line feed both writers keep: the
		// browser writes a code span the boundary scan reads with Go's line endings, where the
		// library's writer would write this one as a space and bring the brace onto the
		// formula's line.
		{
			Markdown: "$\\text{a$`---\n#x}`\n",
			Formulas: []string{`\text{a`},
			Written:  "$\\text{a$`---\n#x}`\n",
		},
		{
			Markdown: "$\\verb|\\text{a|$`---\n#x}`\n",
			Formulas: []string{`\verb|\text{a|`},
			Written:  "$\\verb|\\text{a|$`---\n#x}`\n",
		},
	}
}

// Go reads each kept text's formulas from it and writes the text exactly as the row says. Reading
// that writing back gives the same formulas and the same tree, and a second save of it changes
// nothing.
func TestMathKeptFormulaTextsReadTheirFormulasAndWriteBackExactly(t *testing.T) {
	for _, row := range mathKeptFormulaTexts() {
		written := row.Markdown
		var previous *Node
		for save := 1; save <= 2; save++ {
			tree, err := ParseRendered(written, true)
			if err != nil {
				t.Fatalf("save %d of %q: %v", save, row.Markdown, err)
			}
			if got := formulaSources(tree, "math_inline"); !slices.Equal(got, row.Formulas) {
				t.Errorf("save %d of %q reads the formulas %q, want %q", save, row.Markdown, got, row.Formulas)
			}
			if previous != nil && !tree.Equal(previous) {
				t.Errorf("save %d of %q reads %q back as another tree", save, row.Markdown, written)
			}
			previous = tree
			// The browser's spelling, where the row names one, reads as the same tree here too.
			if row.BrowserWritten != "" {
				if browser, err := ParseRendered(row.BrowserWritten, true); err != nil || !browser.Equal(tree) {
					t.Errorf("save %d of %q: the browser's %q reads as %#v, %v; want the same tree", save, row.Markdown, row.BrowserWritten, browser, err)
				}
			}
			if written, err = Render(tree); err != nil || written != row.Written {
				t.Errorf("save %d of %q writes %q, want %q: %v", save, row.Markdown, written, row.Written, err)
				break
			}
			back, err := ParseRendered(written, true)
			if err != nil || !back.Equal(tree) || !slices.Equal(formulaSources(back, "math_inline"), row.Formulas) {
				t.Fatalf("read written save %d of %q = %#v, %v; want the full original tree and formula bytes", save, row.Markdown, back, err)
			}
		}
	}
}

// mathKeptFormulaSources are whole texts whose formulas keep their bytes through each writer's
// output and the next read, even where the rest of the text does not read back as itself. In the
// first, an autolink's address holds `\}` after the formula of the first kept text, a brace the
// dollar scan reads as closing no group. Both readers read an autolink's address as it is written,
// and the browser's writer doubles a backslash before punctuation in it, so there the address gains
// backslashes with each save. These rows hold only the formulas.
func mathKeptFormulaSources() []mathFormulaReading {
	return []mathFormulaReading{
		{"Before $\\verb|\\text{a|$ <https://x/`\\}> after.\n", []string{"\\verb|\\text{a|"}},
		// A level-1 heading uses setext when the source-preserving slot needs another line.
		// The writers size the underline differently; this shared suite compares formula bytes.
		{"Before $\\verb|\\text{a|$\n`}` after.\n===\n", []string{`\verb|\text{a|`}},
	}
}

// Go reads each kept source's formulas from its text, and the read of each of two writings of
// that tree, each from the read before it, gives the same formulas.
func TestMathKeptFormulaSourcesSurviveEachWriteAndTheNextRead(t *testing.T) {
	for _, row := range mathKeptFormulaSources() {
		tree, err := ParseRendered(row.Markdown, true)
		if err != nil {
			t.Fatalf("read %q: %v", row.Markdown, err)
		}
		if got := formulaSources(tree, "math_inline"); !slices.Equal(got, row.Formulas) {
			t.Errorf("%q reads the formulas %q, want %q", row.Markdown, got, row.Formulas)
		}
		for save := 1; save <= 2; save++ {
			written, err := Render(tree)
			if err != nil {
				t.Fatalf("save %d of %q: %v", save, row.Markdown, err)
			}
			if tree, err = ParseRendered(written, true); err != nil {
				t.Fatalf("read save %d of %q, %q: %v", save, row.Markdown, written, err)
			}
			if got := formulaSources(tree, "math_inline"); !slices.Equal(got, row.Formulas) {
				t.Errorf("save %d of %q writes %q, which reads the formulas %q, want %q", save, row.Markdown, written, got, row.Formulas)
			}
		}
	}
}

// mathFenceEndingRow is a math fence that a creating build reads as a display formula, that
// formula's source, and the dollar fence each writer writes it as: Written is Go's, and the
// browser's too where BrowserWritten is empty.
type mathFenceEndingRow struct {
	Markdown       string `json:"markdown"`
	Source         string `json:"source"`
	Written        string `json:"written"`
	BrowserWritten string `json:"browser_written,omitempty"`
}

// mathFenceEndingRows end a math fence's last line with an LF, a CR LF, or a CR LF after a CR:
// the formula holds none of that line ending, a CR LF taken off whole, and every CR before it.
// A body line also ends at a lone CR: a quote, a spread list item and a quote inside a footnote
// definition take their prefix after it as after an LF, and leave the formula's CR unchanged.
func mathFenceEndingRows() []mathFenceEndingRow {
	verbs := "|\\verb* =|b:/ \\\\\\text{\n\\alphaa\\verb*|\\+|\\verb %: \\verb*V$aV\\verb\r%"
	return []mathFenceEndingRow{
		{"```math\na\nb\n```\n", "a\nb", "$$\na\nb\n$$\n", ""},
		{"```math\na\r\nb\r\n```\n", "a\r\nb", "$$\na\r\nb\n$$\n", ""},
		{"```math\na\r\r\n```\n", "a\r", "$$\na\r\n$$\n", ""},
		{"```math\n%c\nb\\verb}\\!%%}\r\n```\n", "%c\nb\\verb}\\!%%}", "$$\n%c\nb\\verb}\\!%%}\n$$\n", ""},
		{"```math\n" + verbs + "\r\n```\n", verbs, "$$\n" + verbs + "\n$$\n", ""},
		{"> ```math\n> a\r> b\n> ```\n", "a\rb", "> $$\n> a\r> b\n> $$\n", ""},
		{"> ```math\n> a\r\n> b\n> ```\n", "a\r\nb", "> $$\n> a\r\n> b\n> $$\n", ""},
		{"- Item\n\n  ```math\n  a\r  b\n  ```\n", "a\rb", "- Item\n\n  $$\n  a\r  b\n  $$\n", "* Item\n\n  $$\n  a\r  b\n  $$\n"},
		{"- Item\n\n  ```math\n  a\r\n  b\n  ```\n", "a\r\nb", "- Item\n\n  $$\n  a\r\n  b\n  $$\n", "* Item\n\n  $$\n  a\r\n  b\n  $$\n"},
		{"Text[^a].\n\n[^a]: Note.\n\n    > ```math\n    > a\r    > b\n    > ```\n\nBelow.\n", "a\rb",
			"Text[^a].\n\n[^a]: Note.\n\n    > $$\n    > a\r    > b\n    > $$\n\nBelow.\n", ""},
		{"Text[^a].\n\n[^a]: Note.\n\n    > ```math\n    > a\r\n    > b\n    > ```\n\nBelow.\n", "a\r\nb",
			"Text[^a].\n\n[^a]: Note.\n\n    > $$\n    > a\r\n    > b\n    > $$\n\nBelow.\n", ""},
	}
}

// A creating build reads each math fence as a display formula without its last line ending, and
// writes it as a dollar fence that reads back as the same source. Every container removes its
// prefix after each body line ending, a lone CR as well as a CR LF.
func TestMathFenceFormulaHoldsNoneOfItsLastLineEnding(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	for _, row := range mathFenceEndingRows() {
		tree, err := ParseRendering(row.Markdown)
		if err != nil {
			t.Fatalf("%q: %v", row.Markdown, err)
		}
		if got := formulaSources(tree, "math_block"); len(got) != 1 || got[0] != row.Source {
			t.Errorf("%q reads the display sources %q, want %q", row.Markdown, got, row.Source)
		}
		written, err := Render(tree)
		if err != nil || written != row.Written {
			t.Errorf("%q writes %q, want %q: %v", row.Markdown, written, row.Written, err)
			continue
		}
		back, err := ParseRendering(written)
		if err != nil {
			t.Fatalf("%q: %v", written, err)
		}
		if got := formulaSources(back, "math_block"); len(got) != 1 || got[0] != row.Source {
			t.Errorf("%q reads back the display sources %q, want %q", written, got, row.Source)
		}
	}
}

// mathDisplayLineEndingContainer is a display formula's container template and the types of the
// blocks around its formula, outermost first, shared with the browser's source tests.
type mathDisplayLineEndingContainer struct {
	Name     string   `json:"name"`
	Markdown string   `json:"markdown"`
	Around   []string `json:"around"`
}

// mathDisplayLineEndingContainers are the containers a display formula's lone CR or CR LF stands in
// that the boundary rows leave out, each with the types of the blocks around its formula, outermost
// first: a typed block, a spread list item, and a quote in a footnote definition, whose formula
// lines take the definition's indentation and the quote's marker after each line ending, since a
// quote stands inside the definition (inFootnoteBelowQuotes).
var mathDisplayLineEndingContainers = []mathDisplayLineEndingContainer{
	{"typed block", ":::callout{kind=\"note\"}\n$$\nX\n$$\n:::\n", []string{"callout"}},
	{"spread list item", "- Item\n\n  $$\n  X\n  $$\n", []string{"bullet_list", "list_item"}},
	{"quote in a footnote", "Text[^a].\n\n[^a]: Note.\n\n    > $$\n    > X\n    > $$\n\nBelow.\n", []string{"footnote_definition", "blockquote"}},
}

// typesAround is the types of the blocks below node around its first child of nodeType, outermost
// first, and whether node holds one.
func typesAround(node *Node, nodeType string) ([]string, bool) {
	for _, child := range node.Children {
		if child.Type == nodeType {
			return nil, true
		}
		if inner, found := typesAround(child, nodeType); found {
			return append([]string{child.Type}, inner...), true
		}
	}
	return nil, false
}

// A display formula whose source holds a lone CR or a CR LF keeps it in a typed block, in a spread
// list item and in a quote in a footnote definition: Render writes the containers' prefix after a
// lone CR as after a line feed, the quote's marker after the definition's indentation on every line
// of a quote in a definition. The writing reads back as the same tree, the formula's source CR for
// CR, and a second write is the first.
func TestMathDisplayCarriageReturnsReadBackInATypedBlockASpreadItemAndAFootnoteQuote(t *testing.T) {
	defer CreateStagedForTest()()
	for _, container := range mathDisplayLineEndingContainers {
		template, err := ParseRendered(container.Markdown, true)
		if err != nil {
			t.Fatalf("%s: %v", container.Name, err)
		}
		if around, _ := typesAround(template, "math_block"); !slices.Equal(around, container.Around) {
			t.Fatalf("%s: %q reads its formula inside %q, want %q", container.Name, container.Markdown, around, container.Around)
		}
		Walk(template, func(node *Node) bool {
			if node.Type == "list_item" && !listSpread(node).Value() {
				t.Fatalf("%s: %q reads a tight list item, want a spread one", container.Name, container.Markdown)
			}
			return true
		})
		for _, source := range []string{"a\rb", "a\r\nb"} {
			tree := withFormulaSource(t, template, "math_block", source)
			current, first := tree, ""
			for save := 1; save <= 2; save++ {
				written, err := Render(current)
				if err != nil {
					t.Fatalf("%s %q: save %d: %v", container.Name, source, save, err)
				}
				if save == 1 {
					first = written
				} else if written != first {
					t.Errorf("%s %q: save 2 writes %q, the first wrote %q", container.Name, source, written, first)
				}
				back, err := ParseRendering(written)
				if err != nil {
					t.Fatalf("%s %q: save %d reads %q: %v", container.Name, source, save, written, err)
				}
				if got := formulaSources(back, "math_block"); !slices.Equal(got, []string{source}) {
					t.Errorf("%s %q: save %d reads %q back with the display sources %q", container.Name, source, save, written, got)
					break
				}
				if !back.Equal(tree) {
					t.Errorf("%s %q: save %d reads %q back as %s, want %s", container.Name, source, save, written, inlineJSON(back.Children), inlineJSON(tree.Children))
					break
				}
				current = back
			}
		}
	}
}

// A build that does not read math reads the texts of the measured display failure, and the
// dollars before a formula, exactly as main reads and writes them: the math fence's lines are no
// lines of a formula there, and a dollar before a dollar is text.
func TestMathOffReadsTheDisplayListTextsAsTheBase(t *testing.T) {
	item := func(spread bool, paragraphs ...string) string {
		var content []string
		for _, paragraph := range paragraphs {
			content = append(content, `{"type":"paragraph","content":[{"type":"text","text":"`+paragraph+`"}]}`)
		}
		return fmt.Sprintf(`{"type":"list_item","attrs":{"checked":null,"label":"•","listType":"bullet","spread":%t},"content":[%s]}`, spread, strings.Join(content, ","))
	}
	list := func(items ...string) string {
		return `{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[` + strings.Join(items, ",") + `]}]}`
	}
	paragraph := func(value string) string {
		return `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"` + value + `"}]}]}`
	}
	for _, row := range []struct{ markdown, want, written string }{
		{"- Item\n  $$\n   \n  $$\n- Next\n", list(item(true, "Item $$", "$$"), item(false, "Next")), "- Item $$\n\n  $$\n- Next\n"},
		{"- Item\n  $$\n  x\n  \n  $$\n- Next\n", list(item(true, "Item $$ x", "$$"), item(false, "Next")), "- Item $$ x\n\n  $$\n- Next\n"},
		{"- Item\n  $$\n  \n  x\n  $$\n- Next\n", list(item(true, "Item $$", "x $$"), item(false, "Next")), "- Item $$\n\n  x $$\n- Next\n"},
		{"a\\$$y$\n", paragraph("a$$y$"), "a$$y$\n"},
		{"&#36;$x$\n", paragraph("$$x$"), "$$x$\n"},
	} {
		got, err := Parse(row.markdown)
		if err != nil {
			t.Fatal(err)
		}
		want, err := FromJSON([]byte(row.want))
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(want) {
			gotJSON, _ := got.JSON()
			t.Errorf("%q reads\n%s\nwant main's\n%s", row.markdown, gotJSON, row.want)
		}
		if rendered, err := Render(got); err != nil || rendered != row.written {
			t.Errorf("%q renders %q, %v; want main's %q", row.markdown, rendered, err, row.written)
		}
	}
}

// formulaElement is the inline formula element of the first paragraph of fragment, its second
// child, and the text holding its source.
func formulaElement(t *testing.T, fragment *crdt.YXmlFragment) (*crdt.YXmlElement, *crdt.YXmlText) {
	t.Helper()
	paragraph, ok := fragment.Children()[0].(*crdt.YXmlElement)
	if !ok || len(paragraph.Children()) < 2 {
		t.Fatal("the first block is no paragraph holding a formula")
	}
	formula, ok := paragraph.Children()[1].(*crdt.YXmlElement)
	if !ok || formula.NodeName != "math_inline" {
		t.Fatal("the paragraph's second child is no inline formula")
	}
	source, ok := formula.Children()[0].(*crdt.YXmlText)
	if !ok {
		t.Fatal("the formula holds no text")
	}
	return formula, source
}

// typeInto writes typed over the whole of source, as a person editing the formula leaves it.
func typeInto(doc *crdt.Doc, source *crdt.YXmlText, typed string) {
	doc.Transact(func(txn *crdt.Transaction) {
		source.Delete(txn, 0, source.Len())
		if typed != "" {
			source.Insert(txn, 0, typed, nil)
		}
	})
}

// roomSource is what the room holds as the formula's source.
func roomSource(doc *crdt.Doc, formula *crdt.YXmlElement) string {
	var held string
	doc.Transact(func(*crdt.Transaction) { held, _, _, _ = yFormulaSource(formula) })
	return held
}

// A room whose formula a person is typing holds a source that is not canonical, which Go reads in
// its canonical form. A write of the tree Go read, changing another block or the formula's marks,
// leaves the source the person is typing as it is, in the same element; a write of another source
// writes that one, in its canonical form.
func TestMathRoomKeepsATypedSourceAWriteOfItsCanonicalFormLeaves(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	strong := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	for _, row := range []struct{ typed, canonical string }{
		{"a ", "a"},
		{" a", "a"},
		{"a\\", "a"},
		{"a + ", "a +"},
		{"p$q", "p\\$q"},
	} {
		t.Run(row.typed, func(t *testing.T) {
			tree, err := Parse("Before $a$ after.\n\nNext.\n")
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree)
			formula, source := formulaElement(t, fragment)
			typeInto(doc, source, row.typed)
			read, err := Read(fragment)
			if err != nil {
				t.Fatal(err)
			}
			if sources := formulaSources(read, "math_inline"); len(sources) != 1 || sources[0] != row.canonical {
				t.Fatalf("Go reads the typed source %q as %q, want %q", row.typed, sources, row.canonical)
			}
			read.Children[1].Children[0].Text = "Next, edited."
			writeUpdate(t, doc, fragment, read)
			kept, _ := formulaElement(t, fragment)
			if kept != formula || roomSource(doc, formula) != row.typed {
				t.Fatalf("a write of another block left the formula %q in the same element %t, want %q kept", roomSource(doc, kept), kept == formula, row.typed)
			}
			if after, err := Read(fragment); err != nil || TextContent(after.Children[1]) != "Next, edited." {
				t.Fatalf("the write of the other block was not written: %v", err)
			}
			read.Children[0].Children[1].Marks = []Mark{strong}
			writeUpdate(t, doc, fragment, read)
			if kept, _ := formulaElement(t, fragment); kept != formula || roomSource(doc, formula) != row.typed {
				t.Fatalf("a write of the formula's marks left the source %q, want %q kept", roomSource(doc, formula), row.typed)
			}
			if after, err := Read(fragment); err != nil || !HasMark(after.Children[0].Children[1], "strong") {
				t.Fatalf("the formula's mark was not written: %v", err)
			}
			read.Children[0].Children[1].Children = mathText("b ")
			writeUpdate(t, doc, fragment, read)
			if written := roomSource(doc, formula); written != "b" {
				t.Fatalf("a write of another source left %q, want its canonical form %q", written, "b")
			}
		})
	}
}

// A write that creates an inline formula in a room (createTypeFromElementNode) writes its source in
// its canonical form, the one every writer writes and every reader reads: a source with edge spaces
// is held without them, so the room holds no form of a new formula that no reader reads.
func TestMathRoomWritesANewFormulaInItsCanonicalForm(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, row := range []struct{ source, canonical string }{
		{"a ", "a"},
		{" a", "a"},
		{"a + ", "a +"},
	} {
		t.Run(row.source, func(t *testing.T) {
			tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: "Before "},
				{Type: "math_inline", Children: mathText(row.source)},
				{Type: "text", Text: " after."},
			}}}}
			EnsureBlockIDs(tree)
			doc, fragment := writeTree(t, tree)
			formula, _ := formulaElement(t, fragment)
			if held := roomSource(doc, formula); held != row.canonical {
				t.Fatalf("a new formula whose source is %q is written into the room as %q, want its canonical form %q", row.source, held, row.canonical)
			}
		})
	}
}

// In a cell, an unclosed verb whose content holds every listed delimiter takes a fallback one
// (respelledVerbs), and the escaped pipe of its content is then written `\Vert` (cellVerts), which
// leaves the `|` free: the verb takes that `|`, the first listed delimiter its written content
// leaves it (settledOpenVerbs). That form is its own canonical form and reads back as the cell's
// one formula. The source's last space keeps it from reading back as itself, so the passes write it.
func TestMathCellVertLeavesTheBarFreeForAnUnclosedVerbsDelimiter(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	const source, canonical = "\\verb#!+/:;=\\|x ", "\\verb|!+/:;=\\Vert x"
	if got := CanonicalInlineSource(source, true); got != canonical {
		t.Fatalf("the cell source %q has the canonical form %q, want %q", source, got, canonical)
	}
	requireCanonicalReadsBack(t, "an unclosed verb a cell's \\Vert leaves the bar", canonical, true)
}

// Go finds a quote in the tree it reads, which holds each inline source in its canonical form and
// no formula whose canonical source is empty, and writes a mark over it into the room, which holds
// the source as a person typed it. The mark lands on the words quoted after such a formula, in its
// paragraph and in the next one, and a quote holding the formula whole marks the formula. A formula
// whose source is spaces that carry a mark is one Read drops too, and the room's walk gives it no
// position either.
func TestMathMarkAfterAFormulaTheRoomHoldsAsTypedLandsOnItsWords(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, row := range []struct {
		name, typed string
		// erased takes the formula's text out of it, as the editor erases a source, and marked
		// writes typed carrying a strong mark.
		erased, marked bool
	}{
		{"a source ending in spaces", "a + ", false, false},
		{"a source opening with a space", " z", false, false},
		{"a source of a backslash", "\\", false, false},
		{"a source holding a dollar", "p$q", false, false},
		{"an emptied source", "", false, false},
		{"an erased source", "", true, false},
		{"a source of spaces a mark carries", "  ", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := Parse("Before $f$ after words.\n\nNext words here.\n")
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree)
			formula, source := formulaElement(t, fragment)
			switch {
			case row.erased:
				doc.Transact(func(txn *crdt.Transaction) { formula.Delete(txn, 0, 1) })
			case row.marked:
				doc.Transact(func(txn *crdt.Transaction) {
					source.Delete(txn, 0, source.Len())
					source.Insert(txn, 0, row.typed, crdt.Attributes{"strong": map[string]any{}})
				})
			default:
				typeInto(doc, source, row.typed)
			}
			canonical := CanonicalInlineSource(row.typed, false)
			quotes := []string{"after words", "Next words", "here"}
			if canonical != "" {
				quotes = append(quotes, "Before "+canonical+" after", canonical)
			}
			for index, quote := range quotes {
				read, err := Read(fragment)
				if err != nil {
					t.Fatal(err)
				}
				r, err := FindQuote(read, quote, nil, nil)
				if err != nil {
					t.Fatalf("find %q: %v", quote, err)
				}
				id := fmt.Sprintf("c%d", index)
				doc.Transact(func(txn *crdt.Transaction) {
					err = MarkRange(txn, fragment, r, Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:bob")}}})
				})
				if err != nil {
					t.Fatalf("mark %q: %v", quote, err)
				}
				after, err := Read(fragment)
				if err != nil {
					t.Fatal(err)
				}
				// A quote of the source alone marks the formula, whose span takes in its edges.
				want := r
				if quote == canonical {
					want = Range{From: r.From - 1, To: r.To + 1}
				}
				if found, marked, ok := FindMark(after, "proofComment", id); !ok || marked != quote || found != want {
					t.Errorf("the comment over %q at %+v reads %q at %+v (found %t), want %+v", quote, r, marked, found, ok, want)
				}
			}
			if !row.erased && roomSource(doc, formula) != row.typed {
				t.Errorf("the marks changed the typed source to %q", roomSource(doc, formula))
			}
		})
	}
}

// An incremental render (Layout.Splice) of a block writes what the whole render writes: a text
// dollar escaped where the document is written as one whose read-back reads math, a build that
// creates math or a document holding a formula, and bare where it is not, as main writes it. A
// change that makes the document read math or stop reading it rewrites blocks it did not touch,
// so it is a whole render, whether it changes a block or inserts the first block holding a formula
// or deletes the last.
func TestMathIncrementalRenderWritesWhatTheWholeRenderWrites(t *testing.T) {
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	formula := &Node{Type: "paragraph", Children: []*Node{text("Before "), {Type: "math_inline", Children: mathText("x")}, text(" after $3.")}}
	display := &Node{Type: "math_block", Children: mathText("x^2")}
	document := func(first *Node) *Node {
		return &Node{Type: "doc", Children: []*Node{first, paragraph("Costs $5 here."), paragraph("Third $1.")}}
	}
	plain, holding := document(paragraph("Before x after $3.")), document(formula)
	dollars := &Node{Type: "doc", Children: []*Node{paragraph("Costs $5 here."), paragraph("Third $1.")}}
	between := &Node{Type: "doc", Children: []*Node{paragraph("Costs $5 here."), formula, paragraph("Third $1.")}}
	// blockSplice splices change, which inserts or deletes blocks of old, into old's whole
	// rendering, asserting that Splice answers where spliced says, and that the whole render of the
	// new document, which a caller makes where Splice declines, writes want in the grammar math
	// names.
	blockSplice := func(t *testing.T, old *Node, change blockChange, spliced bool, want string, math bool) {
		t.Helper()
		markdown, offsets, layout, err := RenderWithLayout(old)
		if err != nil {
			t.Fatalf("%s: %v", change.name, err)
		}
		if got := assertSpliceIsWhole(t, change.name, markdown, offsets, layout, change.next, change.runs); got != spliced {
			t.Errorf("%s: Splice answered %v, want %v", change.name, got, spliced)
		}
		whole, _, wholeLayout, err := RenderWithLayout(change.next)
		if err != nil || whole != want || wholeLayout.WritesMath() != math {
			t.Errorf("%s: the whole render writes %q, in the math grammar %t (error %v), want %q, in the math grammar %t",
				change.name, whole, wholeLayout.WritesMath(), err, want, math)
		}
	}
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				restore := CreateStagedForTest()
				defer restore()
			}
			spliceCase(t, "a text dollar beside a formula", holding, map[int]*Node{1: paragraph("Costs $6 here.")}, true)
			spliceCase(t, "a formula beside a text dollar", holding, map[int]*Node{0: formula}, true)
			spliceCase(t, "a text dollar where no formula stands", plain, map[int]*Node{1: paragraph("Costs $6 here.")}, true)
			// Adding the first formula or removing the last changes the document's attention
			// spelling gate on both builds, even where its math grammar stays the same.
			spliceCase(t, "the first formula", plain, map[int]*Node{0: formula}, false)
			spliceCase(t, "the end of the last formula", holding, map[int]*Node{0: paragraph("Before x after $3.")}, false)
			markdown, _, layout, err := RenderWithLayout(plain)
			if err != nil {
				t.Fatal(err)
			}
			got, _, _, ok := layout.Splice(markdown, nil, changedRuns(3, []int{1}), func(index int) (*Node, error) {
				return replaceBlocks(plain, map[int]*Node{1: paragraph("Costs $6 here.")}).Children[index], nil
			})
			want := "Before x after $3.\n\nCosts $6 here.\n\nThird $1.\n"
			if build.creating {
				want = "Before x after \\$3.\n\nCosts \\$6 here.\n\nThird \\$1.\n"
			}
			if !ok || got != want {
				t.Fatalf("the incremental render wrote %q (answered %t), want %q", got, ok, want)
			}
			// A change of the document-level formula fact declines even on a creating build:
			// unchanged blocks can need a different attention spelling.
			blockSplice(t, dollars, newBlockChanger(dollars, "inserted", "the first formula block inserted").keep(1).insert(display).done(),
				false, "Costs \\$5 here.\n\n$$\nx^2\n$$\n\nThird \\$1.\n", true)
			remaining := "Costs $5 here.\n\nThird $1.\n"
			if build.creating {
				remaining = "Costs \\$5 here.\n\nThird \\$1.\n"
			}
			blockSplice(t, between, newBlockChanger(between, "deleted", "the last formula block deleted").keep(1).remove().done(),
				false, remaining, build.creating)
		})
	}
}

// A formula in another block selects the narrow spelling in a full render, a changed block and
// every exchange body. A creating build must also decline a splice that inserts or removes the
// last formula, even though both documents use the math grammar.
func TestMathAttentionSpellingUsesTheWholeDocumentInLayoutsAndExchanges(t *testing.T) {
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			if build.creating {
				defer CreateStagedForTest()()
			}
			row := mathAttentionBlockRow()
			requireWrittenTreeReadsBack(t, row)
			spliceCase(t, "changed attention block beside a formula", row.tree, map[int]*Node{1: row.tree.Children[1]}, true)
			plain := replaceBlocks(row.tree, map[int]*Node{0: paragraph("plain")})
			spliceCase(t, "first formula before a kept attention block", plain, map[int]*Node{0: row.tree.Children[0]}, false)
			spliceCase(t, "last formula before a kept attention block", row.tree, map[int]*Node{0: plain.Children[0]}, false)
			EnsureBlockIDs(row.tree)
			exchange, read := roundTripExchange(t, row.name, row.tree)
			body := mathAttentionBlockBody
			if !strings.Contains(exchange, "\n"+body) {
				t.Errorf("the exchange lacks the whole-document attention spelling %q:\n%s", body, exchange)
			}
			if written, err := Render(read.Doc); err != nil || written != row.written {
				t.Errorf("the exchange reads back to rendering %q, %v; want %q", written, err, row.written)
			}
		})
	}
}

// In a table cell a person may type a `|` after an odd run of backslashes, which Go reads in the
// cell's canonical form, `\Vert`. A write of the tree Go read leaves the typed source as it is, and
// a mark quoted after the formula, in its cell and in the next, lands on the words quoted.
func TestMathCellRoomKeepsATypedSourceAndMarksLandAfterIt(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	tree, err := Parse("| h | i |\n| --- | --- |\n| Before $a$ after words | next words |\n\nBelow.\n")
	if err != nil {
		t.Fatal(err)
	}
	doc, fragment := writeTree(t, tree)
	var formula *crdt.YXmlElement
	var walk func(frag *crdt.YXmlFragment)
	walk = func(frag *crdt.YXmlFragment) {
		for _, child := range frag.Children() {
			if element, ok := child.(*crdt.YXmlElement); ok {
				if element.NodeName == "math_inline" {
					formula = element
				}
				walk(&element.YXmlFragment)
			}
		}
	}
	walk(fragment)
	source, ok := formula.Children()[0].(*crdt.YXmlText)
	if !ok {
		t.Fatal("the formula holds no text")
	}
	const typed = "p\\|q"
	typeInto(doc, source, typed)
	read, err := Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	if sources := formulaSources(read, "math_inline"); len(sources) != 1 || sources[0] != "p\\Vert q" {
		t.Fatalf("Go reads the typed cell source %q as %q, want %q", typed, sources, "p\\Vert q")
	}
	if back, err := ReadBack(read); err != nil || !back.Equal(read) {
		rendered, _ := Render(read)
		t.Fatalf("the cell does not read back from %q: %v", rendered, err)
	}
	read.Children[1].Children[0].Text = "Below, edited."
	writeUpdate(t, doc, fragment, read)
	if held := roomSource(doc, formula); held != typed {
		t.Fatalf("a write of another block left the cell's formula %q, want %q kept", held, typed)
	}
	for index, quote := range []string{"after words", "next words", "Before p\\Vert q after"} {
		read, err := Read(fragment)
		if err != nil {
			t.Fatal(err)
		}
		r, err := FindQuote(read, quote, nil, nil)
		if err != nil {
			t.Fatalf("find %q: %v", quote, err)
		}
		id := fmt.Sprintf("c%d", index)
		doc.Transact(func(txn *crdt.Transaction) {
			err = MarkRange(txn, fragment, r, Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:bob")}}})
		})
		if err != nil {
			t.Fatalf("mark %q: %v", quote, err)
		}
		after, err := Read(fragment)
		if err != nil {
			t.Fatal(err)
		}
		if found, marked, ok := FindMark(after, "proofComment", id); !ok || marked != quote || found != r {
			t.Errorf("the comment over %q at %+v reads %q at %+v (found %t)", quote, r, marked, found, ok)
		}
	}
}

func TestMathFootnoteLabelsFollowTheWritingGrammar(t *testing.T) {
	for _, row := range mathFootnoteGrammarRows() {
		tree, err := ParseRendered(row.Markdown, row.Math)
		if err != nil {
			t.Fatal(err)
		}
		for save := 1; save <= 2; save++ {
			// Use the renderer's actual document-wide grammar seam, not a label-only switch.
			written, err := renderDocument(tree, maxSpanCells, true, false, func(bool) bool { return row.Math })
			if err != nil || written.math != row.Math || written.b.String() != row.Written {
				t.Fatalf("math %t save %d = %#v, %v; want %q", row.Math, save, written, err, row.Written)
			}
			back, err := ParseRendered(written.b.String(), row.Math)
			if err != nil || !back.Equal(tree) {
				t.Fatalf("math %t save %d changed the full tree: %v", row.Math, save, err)
			}
			if got := KeyFootnoteLabels([]string{"a}"}, row.Math).Written(written.b.String()); !slices.Equal(got, []string{"a}"}) {
				t.Fatalf("math %t label keys found %q", row.Math, got)
			}
			label := escapeFootnoteLabel("a}", row.Math)
			call := "See [^" + label + "]."
			if got := WithStandInDefinitions(call, []string{"a}"}, row.Math); got != call+"\n\n[^"+label+"]: x" {
				t.Fatalf("math %t stand-in = %q", row.Math, got)
			}
			tree = back
		}
	}
}
