package pmdoc

import (
	"bufio"
	"encoding/json"
	"os"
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
// a held group, dollar signs before/inside/after verbs, and lines of open and closed verbs.
func (random *mathSourceRandom) source(index int) string {
	var source strings.Builder
	switch index % 6 {
	case 0:
		tokens := []string{`\text{`, "{", "}", "$", `\$`, "\\", `\\`, "%c\nb", "\r", "\n", "|", "a", " ", `\alpha`, `\LaTeX`}
		steps := 2 + random.n(10)
		for range steps {
			if random.n(4) == 0 {
				source.WriteString(random.verb(false))
			} else {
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

// MATH_SOURCE_COUNT and MATH_SOURCE_SEED enlarge this bounded CI test. MATH_SOURCE_OUT writes
// its sources, cell flags and Go forms as JSONL for the browser test's cross-engine comparison.
func TestMathSeededSourcesKeepTheirCanonicalFormAndReadBack(t *testing.T) {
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
	random := mathSourceRandom(seed)
	fixed, readBack := 0, 0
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
		tree, err := parseMathRendering(markdown, true)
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
		if out != nil {
			row := struct {
				Source    string `json:"source"`
				Cell      bool   `json:"cell"`
				Canonical string `json:"canonical"`
			}{source, cell, canonical}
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
	t.Logf("seed=%d sources=%d fixed_point_failures=%d read_back_failures=%d elapsed=%s", seed, count, fixed, readBack, time.Since(start))
}
