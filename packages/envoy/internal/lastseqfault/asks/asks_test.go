package asks

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

// seenLine is what a line of the fault report (lastseqfault.Outcome) says of one run: the row, by
// label and writer, the trial and the head it ran at, and the harms it showed.
type seenLine struct {
	Row            string `json:"row"`
	Writer         string `json:"writer"`
	Issue          string `json:"issue"`
	Shape          string `json:"shape"`
	Fault          string `json:"fault"`
	Placement      string `json:"placement"`
	Variant        string `json:"variant"`
	Head           string `json:"head"`
	TwoHolders     bool   `json:"two_holders"`
	MessageSkipped bool   `json:"message_skipped"`
	Lost           bool   `json:"lost"`
}

func (l seenLine) harms() []string {
	var harms []string
	for i, shown := range []bool{l.TwoHolders, l.MessageSkipped, l.Lost} {
		if shown {
			harms = append(harms, []string{"two_holders", "skipped", "lost"}[i])
		}
	}
	return harms
}

// seenProblem is why the file d.SeenIn names in fsys does not show that d's trial varies, or nil:
// the file must hold the report lines of two runs of d's trial of Envoy's code at one head, one
// with harm only of kinds d.Varies names and one with no harm.
func seenProblem(d Declaration, fsys fs.FS) error {
	if d.SeenIn == "" {
		return errors.New("it names no file of recorded runs")
	}
	data, err := fs.ReadFile(fsys, d.SeenIn)
	if err != nil {
		return fmt.Errorf("read its recorded runs: %w", err)
	}
	harmed, unharmed := map[string]bool{}, map[string]bool{}
	lines := bufio.NewScanner(bytes.NewReader(data))
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		if strings.TrimSpace(lines.Text()) == "" {
			continue
		}
		var line seenLine
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			return fmt.Errorf("%s holds a line that is no report line: %w", d.SeenIn, err)
		}
		if line.Row != d.Row || line.Writer != d.Writer || line.Issue != d.Issue || line.Shape != d.Shape || line.Fault != d.Fault || line.Placement != d.Placement || line.Variant != "envoy" {
			continue
		}
		if line.Head == "" {
			return fmt.Errorf("%s holds a run of the trial that names no head: record the commit it ran at", d.SeenIn)
		}
		switch harms := line.harms(); {
		case len(harms) == 0:
			unharmed[line.Head] = true
		case !slices.ContainsFunc(harms, func(h string) bool { return !slices.Contains(d.Varies, h) }):
			harmed[line.Head] = true
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read %s: %w", d.SeenIn, err)
	}
	for head := range harmed {
		if unharmed[head] {
			return nil
		}
	}
	return fmt.Errorf("%s holds no two runs of the trial at one head, one with harm of a kind in %v and one with none", d.SeenIn, d.Varies)
}

// Every declaration of a varying trial rests on two recorded runs of it at one head, one with harm
// of a kind it names and one with none, in the file it names. The rows below show what fails such
// a file, beside the file that passes.
func TestEveryVaryingDeclarationRestsOnTwoRecordedRunsAtOneHead(t *testing.T) {
	t.Parallel()
	for _, d := range Declared {
		if len(d.Varies) == 0 {
			continue
		}
		if err := seenProblem(d, os.DirFS("testdata/seen")); err != nil {
			t.Errorf("row %s's %s %s %s declaration of %s varies: %v", d.Row, d.Shape, d.Fault, d.Placement, d.Issue, err)
		}
	}

	d := Declaration{Row: "C1", Issue: "EXAMPLE-1", Writer: WriterFanOut, Shape: "before-landing", Fault: "transient", Placement: "", Varies: []string{"two_holders"}, SeenIn: "c1.jsonl", Ask: "dispatch://EXAMPLE-1/ask/a"}
	line := func(head string, twoHolders bool, edit func(*seenLine)) string {
		l := seenLine{Row: d.Row, Writer: d.Writer, Issue: d.Issue, Shape: d.Shape, Fault: d.Fault, Placement: d.Placement, Variant: "envoy", Head: head, TwoHolders: twoHolders}
		if edit != nil {
			edit(&l)
		}
		b, _ := json.Marshal(l)
		return string(b) + "\n"
	}
	for _, row := range []struct {
		name, file, fails string
	}{
		{"one run with the harm and one without at one head", line("abc", true, nil) + line("abc", false, nil), ""},
		{"a file of one run", line("abc", true, nil), "holds no two runs"},
		{"two runs at two heads", line("abc", true, nil) + line("def", false, nil), "holds no two runs"},
		{"two runs that name no head", line("", true, nil) + line("", false, nil), "names no head"},
		{"two runs that both show the harm", line("abc", true, nil) + line("abc", true, nil), "holds no two runs"},
		{"a run of a harm the declaration does not name", line("abc", false, func(l *seenLine) { l.Lost = true }) + line("abc", false, nil), "holds no two runs"},
		{"a run of another trial", line("abc", true, func(l *seenLine) { l.Fault = "leader-copy" }) + line("abc", false, nil), "holds no two runs"},
		{"a run of another program's row of the label", line("abc", true, func(l *seenLine) { l.Writer = WriterRoleService }) + line("abc", false, nil), "holds no two runs"},
		{"a run of a control", line("abc", true, func(l *seenLine) { l.Variant = "planted-no-gate" }) + line("abc", false, nil), "holds no two runs"},
		{"no file", "", "read its recorded runs"},
	} {
		fsys := fstest.MapFS{}
		if row.file != "" {
			fsys[d.SeenIn] = &fstest.MapFile{Data: []byte(row.file)}
		}
		err := seenProblem(d, fsys)
		switch {
		case row.fails == "" && err != nil:
			t.Errorf("%s: %v", row.name, err)
		case row.fails != "" && (err == nil || !strings.Contains(err.Error(), row.fails)):
			t.Errorf("%s: seenProblem answered %v, want an error naming %q", row.name, err, row.fails)
		}
	}
	if err := seenProblem(Declaration{Varies: d.Varies}, fstest.MapFS{}); err == nil || !strings.Contains(err.Error(), "names no file") {
		t.Errorf("a varying declaration that names no file: seenProblem answered %v", err)
	}
}

// A shipped-fix record names its release line and the first published release of that line that
// carries the fix, never a pre-release, and a line has one such record at most; a record of another
// answer names neither, and the services a record names are the hub's. Asks keeps that form, and
// each row below that breaks it is invalid.
func TestARecordOutsideTheFormOfAsksIsInvalid(t *testing.T) {
	t.Parallel()
	if err := Invalid(Asks); err != nil {
		t.Errorf("Asks: %v", err)
	}

	all := []string{"two_holders", "skipped", "lost"}
	shipped := func(release, line, firstFixed string) Ask {
		return Ask{Answer: AnswerMinimum, Kinds: all, Build: natsversion.HubBuild{Version: release, GitCommit: "abc1234"}, Line: line, FirstFixed: firstFixed}
	}
	held := []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}
	for _, row := range []struct {
		name    string
		records map[string]Ask
		invalid string
	}{
		{"an answered patch that names the services it covers", map[string]Ask{patchAsk: {Answer: AnswerPatch, Kinds: all, Services: held}}, ""},
		{"a shipped-fix record of line 2.15 whose first fixed release is 2.15.5", map[string]Ask{ReleasePage("2.15.6"): shipped("2.15.6", "2.15", "2.15.5")}, ""},
		{"shipped-fix records of lines 2.15 and 2.16", map[string]Ask{ReleasePage("2.15.6"): shipped("2.15.6", "2.15", "2.15.5"), ReleasePage("2.16.1"): shipped("2.16.1", "2.16", "2.16.0")}, ""},
		{"two shipped-fix records of line 2.15", map[string]Ask{ReleasePage("2.15.5"): shipped("2.15.5", "2.15", "2.15.5"), ReleasePage("2.15.6"): shipped("2.15.6", "2.15", "2.15.5")}, "two shipped-fix records of line 2.15"},
		{"a shipped-fix record that names no line", map[string]Ask{ReleasePage("2.15.6"): shipped("2.15.6", "", "2.15.5")}, "names no release line"},
		{"a shipped-fix record whose line is a whole version", map[string]Ask{ReleasePage("2.15.6"): shipped("2.15.6", "2.15.6", "2.15.5")}, "names no release line"},
		{"a shipped-fix record whose answer is capitalized and that names no line", map[string]Ask{ReleasePage("2.15.6"): {Answer: "The check's minimum", Kinds: all, Build: natsversion.HubBuild{Version: "2.15.6", GitCommit: "abc1234"}, FirstFixed: "2.15.5"}}, "names no release line"},
		{"a shipped-fix record that names no first fixed release", map[string]Ask{ReleasePage("2.15.6"): shipped("2.15.6", "2.15", "")}, "which is no release"},
		{"a first fixed release that is no version", map[string]Ask{ReleasePage("2.15.6"): shipped("2.15.6", "2.15", "2.15.x")}, "which is no release"},
		{"a first fixed release that is an -RC build", map[string]Ask{ReleasePage("2.15.6"): shipped("2.15.6", "2.15", "2.15.5-RC.1")}, "pre-release"},
		{"a first fixed release on another line", map[string]Ask{ReleasePage("2.16.1"): shipped("2.16.1", "2.15", "2.16.0")}, "not on its line 2.15"},
		{"an answered patch that names a line", map[string]Ask{patchAsk: {Answer: AnswerPatch, Kinds: all, Line: "2.15"}}, "only a shipped-fix record"},
		{"a declined ask that names a first fixed release", map[string]Ask{patchAsk: {Answer: AnswerDecline, Kinds: all, FirstFixed: "2.15.5"}}, "only a shipped-fix record"},
		{"an answered patch that names a service the hub does not have", map[string]Ask{patchAsk: {Answer: AnswerPatch, Kinds: all, Services: []natsversion.Service{"fanout"}}}, "none of the hub's services"},
	} {
		err := Invalid(row.records)
		switch {
		case row.invalid == "" && err != nil:
			t.Errorf("%s: %v", row.name, err)
		case row.invalid != "" && (err == nil || !strings.Contains(err.Error(), row.invalid)):
			t.Errorf("%s: Invalid answered %v, want an error naming %q", row.name, err, row.invalid)
		}
	}
}
