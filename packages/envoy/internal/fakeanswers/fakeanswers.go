// Package fakeanswers holds what the Go fakes of Dispatch's browser harness (cipherfake,
// listenerfake, githubtest's Fake and embedtest's BedrockServer) declare about the answers they
// write, and how their tests hold those declarations. Each fake declares every answer it writes
// in a table, fakeAnswers, of Answer, and lists each in its answer inventory,
// testdata/answer-inventory.tsv, one row an answer: a contract row, which a contract test holds to
// the real program's answer, or a fake-only row, which the fake's own tests bring about.
// CheckInventory holds the table and the inventory to each other, and each row to its test.
package fakeanswers

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Answer describes one distinct HTTP answer shape a fake writes: the id of its row in the fake's
// answer inventory, its route, its status and what its body holds.
type Answer struct {
	ID          string
	Route       string
	Status      int
	Description string
}

// Status is the status answers declares for the answer id, 0 for an id it does not declare.
func Status(answers []Answer, id string) int {
	for _, a := range answers {
		if a.ID == id {
			return a.Status
		}
	}
	return 0
}

// Require fails t unless status is the status answers (a fake's fakeAnswers) declares for the
// answer id, and raw, the answer's body as sent, is want, the two compared as JSON (JSONEqual).
func Require(t testing.TB, answers []Answer, id string, status int, raw []byte, want string) {
	t.Helper()
	if declared := Status(answers, id); declared == 0 || status != declared {
		t.Fatalf("%s: status %d, want %d, the status fakeAnswers declares (body %s)", id, status, declared, raw)
	}
	var wanted any
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatalf("%s: the wanted body does not decode: %v", id, err)
	}
	var got any
	if json.Unmarshal(raw, &got) != nil || !JSONEqual(got, wanted) {
		t.Fatalf("%s: body %s, want %s", id, raw, want)
	}
}

// JSONEqual reports whether a and b both encode, and to the same JSON. Two values json.Unmarshal
// decoded are equal when they hold the same members and elements with the same values, whatever
// order the members were sent in, since encoding/json writes an object's members sorted.
func JSONEqual(a, b any) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}

// The two kinds of row of an answer inventory.
const (
	// KindContract is a row a contract test holds to the real program's answer.
	KindContract = "contract"
	// KindFakeOnly is a row no answer of the real program stands for, which the fake's own tests
	// bring about.
	KindFakeOnly = "fake-only"
)

// inventoryHeader is the first line of every answer inventory that is neither blank nor a #
// comment.
const inventoryHeader = "id\tsite\troute\tkind\theld_by\tcapture\tanswer"

// Row is one row of an answer inventory, as ReadInventory reads it: the line it is on, its id,
// its kind (KindContract or KindFakeOnly), the test that holds it (held_by) and its capture: the
// file of a contract row's capture, and "-" for a fake-only row.
type Row struct {
	Line    int
	ID      string
	Kind    string
	HeldBy  string
	Capture string
}

// ReadInventory reads the answer inventory at path: a TSV file whose blank lines and # comments
// are skipped, whose first other line is the header (id, site, route, kind, held_by, capture,
// answer), and each of whose other lines is one row. It fails t at once for a file that does not
// open, a wrong or missing header and a file of no rows, and fails t for each row with another
// number of columns, an empty column, a kind but contract or fake-only, or an id an earlier row
// has, each of which it leaves out.
func ReadInventory(t testing.TB, path string) []Row {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()

	var rows []Row
	seenHeader := false
	seenIDs := make(map[string]int)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !seenHeader {
			seenHeader = true
			if line != inventoryHeader {
				t.Fatalf("%s:%d: header = %q, want %q", path, lineNo, line, inventoryHeader)
			}
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 7 {
			t.Errorf("%s:%d: got %d columns, want 7", path, lineNo, len(fields))
			continue
		}
		row := Row{Line: lineNo, ID: fields[0], Kind: fields[3], HeldBy: fields[4], Capture: fields[5]}
		// An empty kind is refused below, as a kind of neither name.
		if row.ID == "" || fields[1] == "" || fields[2] == "" || row.HeldBy == "" || row.Capture == "" || fields[6] == "" {
			t.Errorf("%s:%d: row %q has an empty column", path, lineNo, row.ID)
			continue
		}
		if row.Kind != KindContract && row.Kind != KindFakeOnly {
			t.Errorf("%s:%d: row %q has invalid kind %q (want contract or fake-only)", path, lineNo, row.ID, row.Kind)
			continue
		}
		if prev, dup := seenIDs[row.ID]; dup {
			t.Errorf("%s:%d: duplicate id %q (first seen at line %d)", path, lineNo, row.ID, prev)
			continue
		}
		seenIDs[row.ID] = lineNo
		rows = append(rows, row)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	if !seenHeader {
		t.Fatalf("%s: missing TSV header", path)
	}
	if len(rows) == 0 {
		t.Fatalf("%s: inventory has 0 rows", path)
	}
	return rows
}

// ContractCaptures is the capture of each contract row of the answer inventory at path, by the
// row's id (ReadInventory).
func ContractCaptures(t testing.TB, path string) map[string]string {
	t.Helper()
	captures := map[string]string{}
	for _, row := range ReadInventory(t, path) {
		if row.Kind == KindContract {
			captures[row.ID] = row.Capture
		}
	}
	return captures
}

// Inventory is one fake's answers as CheckInventory holds them. Each path is relative to the
// directory of the fake's package, where its tests run.
type Inventory struct {
	// Path is the fake's answer inventory, testdata/answer-inventory.tsv.
	Path string
	// Answers is the fake's table of every answer it writes, fakeAnswers, as a failure names it.
	Answers []Answer
	// ContractTest is the file that declares the test each contract row names (held_by) and names
	// the row by its id.
	ContractTest string
	// FakeTest is the file whose cases bring each fake-only row's answer about, each naming the
	// row by its id.
	FakeTest string
	// Capture is the rule each contract row's capture keeps: what is wrong with capture, the
	// capture of the contract row id, as a failure says it, or "" where nothing is
	// (CaptureFiles).
	Capture func(id, capture string) string
}

// CheckInventory fails t for each way the fake's answers and its answer inventory differ: an
// answer of the table with no id, an id twice, or no row; a row no answer of the table has; a
// contract row whose test ContractTest does not declare, whose id ContractTest does not name, or
// whose capture breaks Capture; a fake-only row whose capture is not "-", or whose id FakeTest
// does not name; and a test file the rows need that does not read. Each failure names the id.
func CheckInventory(t testing.TB, inventory Inventory) {
	t.Helper()
	rows := ReadInventory(t, inventory.Path)
	rowByID := make(map[string]Row, len(rows))
	for _, r := range rows {
		rowByID[r.ID] = r
	}

	declared := make(map[string]Answer, len(inventory.Answers))
	for i, a := range inventory.Answers {
		if a.ID == "" {
			t.Errorf("fakeAnswers[%d]: empty ID", i)
			continue
		}
		if _, dup := declared[a.ID]; dup {
			t.Errorf("fakeAnswers[%d]: duplicate ID %q", i, a.ID)
			continue
		}
		declared[a.ID] = a
		if _, ok := rowByID[a.ID]; !ok {
			t.Errorf("fakeAnswers[%d]: answer %q has no row in %s", i, a.ID, inventory.Path)
		}
	}

	contractSrcBytes, contractErr := os.ReadFile(inventory.ContractTest)
	contractSrc := string(contractSrcBytes)
	fakeSrcBytes, fakeErr := os.ReadFile(inventory.FakeTest)
	fakeSrc := string(fakeSrcBytes)

	contractRows := 0
	fakeOnlyRows := 0
	for _, r := range rows {
		if _, ok := declared[r.ID]; !ok {
			t.Errorf("%s:%d: row %q has no entry in fakeAnswers", inventory.Path, r.Line, r.ID)
		}
		switch r.Kind {
		case KindContract:
			contractRows++
			if contractErr == nil {
				if !strings.Contains(contractSrc, "func "+r.HeldBy+"(") {
					t.Errorf("%s:%d: contract row %q names test %q not found in %s", inventory.Path, r.Line, r.ID, r.HeldBy, inventory.ContractTest)
				}
				if !sourceMentionsID(contractSrc, r.ID) {
					t.Errorf("%s:%d: contract row %q is not referenced by ID in %s", inventory.Path, r.Line, r.ID, inventory.ContractTest)
				}
			}
			if problem := inventory.Capture(r.ID, r.Capture); problem != "" {
				t.Errorf("%s:%d: %s", inventory.Path, r.Line, problem)
			}
		case KindFakeOnly:
			fakeOnlyRows++
			if r.Capture != "-" {
				t.Errorf("%s:%d: fake-only row %q must have capture '-', got %q", inventory.Path, r.Line, r.ID, r.Capture)
			}
			if fakeErr == nil && !sourceMentionsID(fakeSrc, r.ID) {
				t.Errorf("%s:%d: fake-only row %q is not referenced by ID in %s", inventory.Path, r.Line, r.ID, inventory.FakeTest)
			}
		}
	}

	if contractRows > 0 && contractErr != nil {
		t.Errorf("contract test file %s missing (required by %d contract rows): %v", inventory.ContractTest, contractRows, contractErr)
	}
	if fakeOnlyRows > 0 && fakeErr != nil {
		t.Errorf("fake test file %s missing (required by %d fake-only rows): %v", inventory.FakeTest, fakeOnlyRows, fakeErr)
	}
}

// sourceMentionsID reports whether src names id as a Go string literal, quoted or raw.
func sourceMentionsID(src, id string) bool {
	return strings.Contains(src, strconv.Quote(id)) || strings.Contains(src, "`"+id+"`")
}

// CaptureFiles is the capture rule of a fake whose contract rows each name a capture file under
// dir: a row names one, neither "-" nor "no capture", and the file is there or, for a capture
// standIns maps to another, that other is: a list the real program cannot be brought to answer
// empty on demand is held to its nonempty capture's shape.
func CaptureFiles(dir string, standIns map[string]string) func(id, capture string) string {
	return func(id, capture string) string {
		if capture == "-" || capture == "no capture" {
			return fmt.Sprintf("contract row %q must name a capture file, got %q", id, capture)
		}
		path := filepath.Join(dir, capture)
		if isFile(path) {
			return ""
		}
		if base, ok := standIns[capture]; ok && isFile(filepath.Join(dir, base)) {
			return ""
		}
		return fmt.Sprintf("contract row %q missing capture file %s", id, path)
	}
}

// isFile reports whether path names a file that is not a directory.
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
