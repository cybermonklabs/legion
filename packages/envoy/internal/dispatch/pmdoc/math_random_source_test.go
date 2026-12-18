package pmdoc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// mathSourceRandom is xorshift32, also used by the browser's seeded source test.
type mathSourceRandom uint32

func (random *mathSourceRandom) n(limit int) int {
	x := uint32(*random)
	x ^= x << 13
	x ^= x >> 17
	x ^= x << 5
	*random = mathSourceRandom(x)
	return int(x % uint32(limit))
}

func (random *mathSourceRandom) pick(parts []string) string { return parts[random.n(len(parts))] }

// verb combines delimiter classes, stars, unclosed lines, dollars, braces, comments and cell bars.
func (random *mathSourceRandom) verb(pastGroup bool) string {
	delimiter := random.pick([]string{"\\", "$", " ", "\t", "\n", "\r", "\u2028", "|", "!", "+", "/", ":", ";", "=", "%", "{", "}", "¡", "V"})
	star := random.n(2) == 0 || delimiter == "V"
	prefix := `\verb`
	if star {
		prefix += "*"
	}
	var body strings.Builder
	if pastGroup && delimiter != "}" {
		body.WriteString("}")
	}
	parts := []string{"a", "$", "\\", "|", "!", "+", "/", ":", ";", "=", "%", "{", "}", `\|`, "b"}
	steps := 1 + random.n(6)
	for range steps {
		part := random.pick(parts)
		if !strings.Contains(part, delimiter) {
			body.WriteString(part)
		}
	}
	closing := delimiter
	if random.n(5) == 0 {
		closing = ""
	}
	return prefix + delimiter + body.String() + closing
}

// mathSourceCharArguments put after `\char` and its backtick the token KaTeX's `\char` takes whole
// as its character: another `\char`, a control word, `\verb` or a space.
var mathSourceCharArguments = []string{"\\char`\\char`", "\\char`\\alpha", "\\char`\\text", "\\char`\\verb", "\\char` "}

// mathSourceCharPrefixes go right before a verb: `\char` and its backtick, whose argument is then
// the verb itself, or after them another `\char`, a control word or a space.
var mathSourceCharPrefixes = []string{"\\char`", "\\char`\\char`", "\\char`\\alpha", "\\char`\\text", "\\char` "}

// char is a `\char` whose argument is another `\char`, a control word or a space, then a dollar or
// a brace that the argument does not hold, except after `\verb`, where it is the verb's delimiter.
func (random *mathSourceRandom) char() string {
	return random.pick(mathSourceCharArguments) + random.pick([]string{"$", "{", "}"})
}

func (random *mathSourceRandom) piece(depth int) string {
	switch random.n(8) {
	case 0:
		if depth < 2 {
			return `\text{` + random.piece(depth+1) + random.piece(depth+1) + "}"
		}
	case 1:
		if depth < 2 {
			return "{" + random.piece(depth+1) + "}"
		}
	case 2:
		return random.verb(false)
	case 3:
		return "%c\nb"
	case 4:
		return random.pick([]string{"\n", "\r", "\r\n"})
	case 5:
		return `\text{$x$}`
	}
	return random.pick([]string{"a", "b", " ", "$x$", `\$`, "|", `\alpha`, `\LaTeX`})
}

// source mixes token-built and grouped sources, held and unheld text groups, verbs that end past
// a held group, dollar signs before/inside/after verbs, lines of open and closed verbs, and `\char`
// arguments that are another `\char`, a control word, a verb or a space.
func (random *mathSourceRandom) source(index int) string {
	var source strings.Builder
	switch index % 6 {
	case 0:
		tokens := []string{`\text{`, "{", "}", "$", `\$`, "\\", `\\`, "%c\nb", "\r", "\n", "|", "a", " ", `\alpha`, `\LaTeX`}
		steps := 2 + random.n(10)
		for range steps {
			switch random.n(8) {
			case 0, 1:
				source.WriteString(random.verb(false))
			case 2:
				source.WriteString(random.char())
			default:
				source.WriteString(random.pick(tokens))
			}
		}
	case 1:
		steps := 1 + random.n(4)
		for range steps {
			source.WriteString(random.piece(0))
		}
	case 2:
		source.WriteString(`\text{`)
		source.WriteString(random.pick([]string{"", "a", "$x$", `\text{b}`, " "}))
		source.WriteString(random.verb(true))
		source.WriteString(random.pick([]string{"", "}", "b}", "$y$}", "}$z$"}))
	case 3:
		steps := 2 + random.n(3)
		for step := range steps {
			if step > 0 {
				source.WriteString(random.pick([]string{"\n", "\r\n", "\r", "\u2028", "\n  "}))
			}
			source.WriteString(random.pick([]string{`\verb|x`, `\verb!a`, `\verb`, `\verb*`, "a", "|", "!", "$", " "}))
			source.WriteString(random.verb(false))
		}
	case 4:
		source.WriteString(random.pick([]string{"$x$", `\text{$x$}`, "{x}", "a", "", "%c\nb"}))
		group := random.n(2) == 0
		if group {
			source.WriteString(`\text{`)
		}
		if random.n(3) == 0 {
			source.WriteString(random.pick(mathSourceCharPrefixes))
		}
		source.WriteString(random.verb(false))
		source.WriteString(random.pick([]string{"$y$", `\$`, "|", "%c\nb", "\r", "\n", "{}"}))
		if group && random.n(2) == 0 {
			source.WriteString("}")
		}
	case 5:
		// An open fallback before a closed fallback and another opener: provisional fallback
		// reservations must not make the closed verb move on a second canonical pass.
		source.WriteString(`\verb` + random.pick([]string{"¥", "£", "#", " "}))
		delimiter := random.pick([]string{"$", "\u2028", "\r", "\n"})
		content := random.pick([]string{"|!+/:;=", "!+/:;=|", "=;:/+!|"})
		source.WriteString(`\verb` + delimiter + content + delimiter)
		source.WriteString(`\verb` + random.pick([]string{" ", "#", "¤"}) + content)
	}
	return source.String()
}

// mathTextContext is an inline construct that a writer's pass after the canonical form reads beside
// a formula, as it is spelled before the formula and after it on the formula's line. lines marks a
// construct over two lines, which a table cell's line cannot hold.
type mathTextContext struct {
	before, after string
	lines         bool
}

// mathTextContexts are drawn before and after each seeded formula, in this order in the browser's
// seeded test too. The first is none. Each link's and image's destination, title or alt holds an
// escaped brace or a brace's character reference, which reads as a brace but opens or closes no
// group of the dollar scan. The first autolink's address holds a percent escape. The next four
// autolinks hold the addresses of TestRenderAutolinkBackslash: a backslash at the end, one before
// a letter, two before a letter and one before ASCII punctuation. CommonMark reads no escape inside
// an autolink, so each backslash is part of its address. The emphasis, the strong emphasis and the
// code spans holding a brace or an escaped brace stand beside the formula. Each hard break, in both
// spellings, and the soft line feed before a code span put a `}` at the start of the next line, and
// the code span over three lines holds `}` alone. A digit's character reference right after the
// closing dollar leaves the formula read, where a digit would leave it unread, so the writer must
// spell that digit so that the formula stays. The last is a second formula, whose dollar meets the
// formula's own where no space is drawn between them.
var mathTextContexts = []mathTextContext{
	{"", "", false},
	{`[l](u\})`, `[l](u\})`, false},
	{`[l](u\{)`, `[l](u\{)`, false},
	{`[l](u&#125;)`, `[l](u&#125;)`, false},
	{`[l](<u\}> "t\}")`, `[l](<u\}> "t\}")`, false},
	{`![a\}](u\})`, `![a\}](u\})`, false},
	{`![&#125;](<u\{> "t&#125;")`, `![&#125;](<u\{> "t&#125;")`, false},
	{`<https://u/a%7D>`, `<https://u/a%7D>`, false},
	{`<https://x.y/a\>`, `<https://x.y/a\>`, false},
	{`<https://x.y/a\b>`, `<https://x.y/a\b>`, false},
	{`<https://x.y/a\\b>`, `<https://x.y/a\\b>`, false},
	{`<https://x.y/a\*b>`, `<https://x.y/a\*b>`, false},
	{`*e*`, `*e*`, false},
	{`**s**`, `**s**`, false},
	{`_e_`, `_e_`, false},
	{"`}`", "`}`", false},
	{"`\\}`", "`\\}`", false},
	{"`{`", "`{`", false},
	{"a\\\n}", "\\\n}b", true},
	{"a  \n}", "  \n}b", true},
	{"a\n`}`", "\n`}`", true},
	{"`\n}\n`", "`\n}\n`", true},
	{"&#49;", "&#49;", false},
	{"$x$", "$y$", false},
}

// mathCellTextContexts are the contexts of mathTextContexts that a table cell's line can hold.
var mathCellTextContexts = func() []mathTextContext {
	var contexts []mathTextContext
	for _, construct := range mathTextContexts {
		if !construct.lines {
			contexts = append(contexts, construct)
		}
	}
	return contexts
}()

// text is a whole Markdown text holding canonical, a formula's canonical form, between dollars, its
// pipes escaped in a table cell. It draws a context to stand before the formula and whether a space
// stands between them, then the same after the formula, then whether words stand around the line.
// The line is a paragraph's, or the one cell's of a one-column table where cell says. An empty
// canonical form is no formula, which every writer leaves out, so the line holds the rest alone.
func (random *mathSourceRandom) text(canonical string, cell bool) string {
	contexts := mathTextContexts
	if cell {
		contexts = mathCellTextContexts
	}
	before := contexts[random.n(len(contexts))].before
	beforeGap := random.pick([]string{"", " "})
	after := contexts[random.n(len(contexts))].after
	afterGap := random.pick([]string{"", " "})
	words := random.n(2) == 0
	if before == "" {
		beforeGap = ""
	}
	if after == "" {
		afterGap = ""
	}
	formula := ""
	if canonical != "" {
		formula = "$" + escapeTablePipes(canonical, cell) + "$"
	}
	line := before + beforeGap + formula + afterGap + after
	if words {
		line = "Before " + line + " after."
	}
	if cell {
		return "| h |\n| --- |\n| " + line + " |\n"
	}
	return line + "\n"
}

// mathTextReading is what a creating build's reader and Go's writer give for one whole text: the
// source of each inline formula the reader gives, in order, the reader's refusal, Go's writing of
// the tree read, and the failure of each step of the formula-bytes rule, "" where the step holds.
type mathTextReading struct {
	formulas                        []string
	refused                         error
	written                         string
	identity, readBack, secondWrite string
}

// readMathText reads text with ParseRendered, as the seeded test reads each source. Each formula it
// gives must be its own canonical form, in a table cell where it stands in one. Where it gives a
// formula, Render writes the tree; the written text must read back as the same formulas, in order,
// and the same tree, and a second write of that reading must equal the first.
func readMathText(text string) mathTextReading {
	reading := mathTextReading{formulas: []string{}}
	tree, err := ParseRendered(text, true)
	if err != nil {
		reading.refused = err
		return reading
	}
	eachInlineFormula(tree, false, func(source string, cell bool) {
		reading.formulas = append(reading.formulas, source)
		if canonical := CanonicalInlineSource(source, cell); canonical != source && reading.identity == "" {
			reading.identity = fmt.Sprintf("the formula %q (cell=%t) has the canonical form %q", source, cell, canonical)
		}
	})
	if len(reading.formulas) == 0 {
		return reading
	}
	written, err := Render(tree)
	if err != nil {
		reading.readBack = fmt.Sprintf("the writer refuses the tree read: %v", err)
		return reading
	}
	reading.written = written
	back, err := ParseRendered(written, true)
	if err != nil {
		reading.readBack = fmt.Sprintf("the reader refuses the written text %q: %v", written, err)
		return reading
	}
	if got := formulaSources(back, "math_inline"); !slices.Equal(got, reading.formulas) {
		reading.readBack = fmt.Sprintf("the written text %q reads the formulas %q, not %q", written, got, reading.formulas)
	} else if !back.Equal(tree) {
		gotJSON, _ := back.JSON()
		wantJSON, _ := tree.JSON()
		reading.readBack = fmt.Sprintf("the written text %q reads as\n%s\nnot\n%s", written, gotJSON, wantJSON)
	}
	if again, err := Render(back); err != nil || again != written {
		reading.secondWrite = fmt.Sprintf("the written text %q is written again as %q (error %v)", written, again, err)
	}
	return reading
}

// mathTextCounts counts the seeded test's whole texts, the formulas the reader gives from them, the
// failures of each step of the formula-bytes rule, and by reason the texts it rejects because the
// reader gives no formula from them: the reader refuses the text, the canonical form is empty, or
// the reader reads no formula from a nonempty one.
type mathTextCounts struct {
	texts, formulas                                int
	identity, writtenReadBack, secondWrite         int
	rejectedRefused, rejectedEmpty, rejectedUnread int
}

// MATH_SOURCE_COUNT and MATH_SOURCE_SEED enlarge this bounded CI test. MATH_SOURCE_OUT writes, as
// JSONL for the browser test's cross-engine comparison, each index's source, cell flag and Go form,
// its whole text (text), the inline formulas Go's reader gives from that text (text_formulas) and
// Go's writing of the tree it reads ("" where it gives none, text_written).
//
// Each canonical form is its own and reads back alone as its paragraph's or cell's one formula.
// Each whole text puts it beside drawn inline constructs (mathTextContexts): every formula read from
// the text is its own canonical form, and the written text reads back as the same formulas and the
// same tree and writes as itself again. A text from which the reader gives no formula is rejected
// and counted by reason. Two formulas with nothing between them, alone and between words, read as
// both formulas and are written exactly as they were.
func TestMathSeededSourcesKeepTheirCanonicalFormAndReadBackAloneAndInWholeTexts(t *testing.T) {
	count, seed := 1024, uint32(276855)
	if value := os.Getenv("MATH_SOURCE_COUNT"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 {
			t.Fatalf("MATH_SOURCE_COUNT must be positive: %q", value)
		}
		count = parsed
	}
	if value := os.Getenv("MATH_SOURCE_SEED"); value != "" {
		parsed, err := strconv.ParseUint(value, 10, 32)
		if err != nil || parsed == 0 {
			t.Fatalf("MATH_SOURCE_SEED must be a nonzero uint32: %q", value)
		}
		seed = uint32(parsed)
	}
	var out *bufio.Writer
	var encode *json.Encoder
	if path := os.Getenv("MATH_SOURCE_OUT"); path != "" {
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		out = bufio.NewWriter(file)
		encode = json.NewEncoder(out)
	}
	// The second formula opens at the first's closing dollar, alone and between words: the reader
	// gives both, and the writer writes them back with nothing between them, as the text was.
	for _, text := range []string{"$x$$y$\n", "a $x$$y$ b\n"} {
		reading := readMathText(text)
		if reading.refused != nil || !slices.Equal(reading.formulas, []string{"x", "y"}) || reading.written != text ||
			reading.identity != "" || reading.readBack != "" || reading.secondWrite != "" {
			t.Errorf("%q reads the formulas %q (refusal %v) and is written as %q: %s %s %s",
				text, reading.formulas, reading.refused, reading.written, reading.identity, reading.readBack, reading.secondWrite)
		}
	}
	random := mathSourceRandom(seed)
	fixed, readBack := 0, 0
	var texts mathTextCounts
	start := time.Now()
	for index := range count {
		source := random.source(index)
		cell := random.n(2) == 0
		canonical := CanonicalInlineSource(source, cell)
		if again := CanonicalInlineSource(canonical, cell); again != canonical {
			fixed++
			if fixed <= 10 {
				t.Errorf("seed=%d index=%d cell=%t source=%q canonical=%q again=%q", seed, index, cell, source, canonical, again)
			}
		}
		written := canonical
		if cell {
			written = strings.ReplaceAll(written, "|", `\|`)
		}
		markdown := "Before $" + written + "$ after.\n"
		if canonical == "" {
			markdown = "Before after.\n"
		}
		if cell {
			markdown = "| h |\n| --- |\n| " + strings.TrimSuffix(markdown, "\n") + " |\n"
		}
		tree, err := ParseRendered(markdown, true)
		var sources []string
		if err == nil {
			sources = formulaSources(tree, "math_inline")
		}
		if err != nil || canonical == "" && len(sources) != 0 || canonical != "" && (len(sources) != 1 || sources[0] != canonical) {
			readBack++
			if readBack <= 10 {
				t.Errorf("seed=%d index=%d cell=%t source=%q canonical=%q read=%q error=%v", seed, index, cell, source, canonical, sources, err)
			}
		}
		text := random.text(canonical, cell)
		reading := readMathText(text)
		texts.texts++
		texts.formulas += len(reading.formulas)
		switch {
		case reading.refused != nil:
			texts.rejectedRefused++
			if texts.rejectedRefused <= 3 {
				t.Logf("seed=%d index=%d: the reader refuses text=%q: %v", seed, index, text, reading.refused)
			}
		case len(reading.formulas) == 0 && canonical == "":
			texts.rejectedEmpty++
		case len(reading.formulas) == 0:
			texts.rejectedUnread++
		}
		for _, step := range []struct {
			count         *int
			kind, failure string
		}{
			{&texts.identity, "identity", reading.identity},
			{&texts.writtenReadBack, "written read-back", reading.readBack},
			{&texts.secondWrite, "second write", reading.secondWrite},
		} {
			if step.failure == "" {
				continue
			}
			*step.count++
			if *step.count <= 10 {
				t.Errorf("seed=%d index=%d %s: text=%q: %s", seed, index, step.kind, text, step.failure)
			}
		}
		if out != nil {
			row := struct {
				Source       string   `json:"source"`
				Cell         bool     `json:"cell"`
				Canonical    string   `json:"canonical"`
				Text         string   `json:"text"`
				TextFormulas []string `json:"text_formulas"`
				TextWritten  string   `json:"text_written"`
			}{source, cell, canonical, text, reading.formulas, reading.written}
			if err := encode.Encode(row); err != nil {
				t.Fatal(err)
			}
		}
	}
	if out != nil {
		if err := out.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("seed=%d sources=%d fixed_point_failures=%d read_back_failures=%d texts=%d text_formulas=%d identity_failures=%d written_read_back_failures=%d second_write_failures=%d rejected_refused=%d rejected_empty=%d rejected_unread=%d elapsed=%s",
		seed, count, fixed, readBack, texts.texts, texts.formulas, texts.identity, texts.writtenReadBack, texts.secondWrite,
		texts.rejectedRefused, texts.rejectedEmpty, texts.rejectedUnread, time.Since(start))
	if texts.formulas == 0 {
		t.Errorf("seed=%d: no whole text gives a formula, so the whole-text check holds nothing", seed)
	}
}
