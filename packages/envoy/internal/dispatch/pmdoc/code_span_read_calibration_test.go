package pmdoc

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/yuin/goldmark/ast"
)

// codeSpanReadCalibrationInput is one probe input of the read budget's calibration: a probe's head,
// read for the kinds of its blocks (probeBlockKinds), or a probe read for its paragraph's lines
// where its blocks are kinds (probeParagraphLines). A file of them holds one JSON object a line,
// with source in base64.
type codeSpanReadCalibrationInput struct {
	Kind   string         `json:"kind"`
	Source []byte         `json:"source"`
	Kinds  []ast.NodeKind `json:"kinds"`
}

// codeSpanReadCalibrationRows are the inputs with the largest mean per unit that a replay on a
// 2-CPU gVisor build runner found among the probe inputs of the generated procedures and the
// long-line spans: the heads of a paragraph and of a list item's paragraph, and probes of
// punctuation-led lines after a head of `|`.
func codeSpanReadCalibrationRows() []codeSpanReadCalibrationInput {
	paragraph := probeBlockKinds([]byte("|"))
	rows := []codeSpanReadCalibrationInput{
		{Kind: "head", Source: []byte("|")},
		{Kind: "head", Source: []byte("1. |")},
	}
	for _, lines := range [][2]string{
		{"-:_~:>", "-:_~:+"}, {"-:_#>=", "-:_#>*"}, {"-:_>-#", "-:_>->"}, {"-:_#+*", "-:_#+_"},
		{"-:_##~", "-:_#>-"}, {"-:_+~*", "-:_+~_"}, {"-:_+==", "-:_+=*"}, {"-:|*#-", "-:|*#="},
		{"-:|>+~", "-:|>~-"}, {"-:|:-|", "-:|:-:"},
	} {
		source := "|\n" + lines[0] + "\n" + lines[1] + "\nx"
		rows = append(rows, codeSpanReadCalibrationInput{Kind: "paragraph", Source: []byte(source), Kinds: paragraph})
	}
	return rows
}

// TestCodeSpanReadCalibration measures R1's read budget (codeLineReadBudget): each read of a probe
// input must take at most its units times 0.5 s divided by B, on average over 2,000 reads.
// PMDOC_READ_CALIBRATION is "fixed" for the fixed rows alone, or names a file of more inputs, which
// it reads after them. A time holds only for the machine it was read on, so the test skips without
// the variable; run it alone, at GOMAXPROCS=2, on the machine the measurement is for.
func TestCodeSpanReadCalibration(t *testing.T) {
	// Not parallel: another test's work would be timed with each read.
	path := os.Getenv("PMDOC_READ_CALIBRATION")
	if path == "" {
		t.Skip("measurement; requires PMDOC_READ_CALIBRATION, \"fixed\" or a file of probe inputs")
	}
	inputs := codeSpanReadCalibrationRows()
	if path != "fixed" {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		lines := bufio.NewScanner(file)
		lines.Buffer(nil, 1<<24)
		for lines.Scan() {
			var input codeSpanReadCalibrationInput
			if err := json.Unmarshal(lines.Bytes(), &input); err != nil {
				t.Fatal(err)
			}
			inputs = append(inputs, input)
		}
		if err := lines.Err(); err != nil {
			t.Fatal(err)
		}
	}
	allowed := 0.5e9 / float64(codeLineReadBudget)
	largest := 0.0
	durations := make([]time.Duration, 2000)
	for index, input := range inputs {
		read := func() {}
		switch input.Kind {
		case "head":
			read = func() { probeBlockKinds(input.Source) }
		case "paragraph":
			read = func() { probeParagraphLines(input.Source, input.Kinds) }
		default:
			t.Fatalf("input %d: no read kind %q", index, input.Kind)
		}
		var total time.Duration
		for repeat := range durations {
			at := time.Now()
			read()
			durations[repeat] = time.Since(at)
			total += durations[repeat]
		}
		units := 1 + len(input.Source)/codeLineReadBytes
		mean := float64(total) / float64(len(durations))
		slices.Sort(durations)
		perUnit := mean / float64(units)
		largest = max(largest, perUnit)
		t.Logf("input=%d kind=%s bytes=%d units=%d mean_ns=%.1f median_ns=%d mean_ns_per_unit=%.1f source=%q", index, input.Kind, len(input.Source), units, mean, durations[len(durations)/2].Nanoseconds(), perUnit, input.Source)
		if perUnit > allowed {
			t.Errorf("input %d (%q): %.1f ns per unit on average, past the %.1f ns that B=%d allows", index, input.Source, perUnit, allowed, codeLineReadBudget)
		}
	}
	t.Logf("B=%d C=%d inputs=%d allowed_ns_per_unit=%.1f largest_mean_ns_per_unit=%.1f", codeLineReadBudget, codeLineReadBytes, len(inputs), allowed, largest)
}
