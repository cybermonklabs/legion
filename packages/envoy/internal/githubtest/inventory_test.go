package githubtest

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type inventoryRow struct {
	line    int
	id      string
	site    string
	route   string
	kind    string
	heldBy  string
	capture string
	answer  string
}

func readAnswerInventory(t *testing.T, path string) []inventoryRow {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()

	var rows []inventoryRow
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
			const wantHeader = "id\tsite\troute\tkind\theld_by\tcapture\tanswer"
			if line != wantHeader {
				t.Fatalf("%s:%d: header = %q, want %q", path, lineNo, line, wantHeader)
			}
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 7 {
			t.Errorf("%s:%d: got %d columns, want 7", path, lineNo, len(fields))
			continue
		}
		row := inventoryRow{
			line:    lineNo,
			id:      fields[0],
			site:    fields[1],
			route:   fields[2],
			kind:    fields[3],
			heldBy:  fields[4],
			capture: fields[5],
			answer:  fields[6],
		}
		if row.id == "" || row.site == "" || row.route == "" || row.heldBy == "" || row.capture == "" || row.answer == "" {
			t.Errorf("%s:%d: row %q has an empty column", path, lineNo, row.id)
			continue
		}
		if row.kind != "contract" && row.kind != "fake-only" {
			t.Errorf("%s:%d: row %q has invalid kind %q (want contract or fake-only)", path, lineNo, row.id, row.kind)
			continue
		}
		if prev, dup := seenIDs[row.id]; dup {
			t.Errorf("%s:%d: duplicate id %q (first seen at line %d)", path, lineNo, row.id, prev)
			continue
		}
		seenIDs[row.id] = lineNo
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

func sourceMentionsID(src, id string) bool {
	return strings.Contains(src, strconv.Quote(id)) || strings.Contains(src, "`"+id+"`")
}

// emptyListBaseCapture maps the two GitHub empty-list shapes that GitHub cannot
// be brought to answer empty on demand to the nonempty base capture whose
// envelope object they compare against (plan.md lines 430 & 450).
var emptyListBaseCapture = map[string]string{
	"installation-repositories-empty.json": "installation-repositories.json",
	"tree-empty.json":                      "tree.json",
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func TestEveryAnswerOfTheFakeHasARow(t *testing.T) {
	t.Parallel()

	const (
		inventoryPath    = "testdata/answer-inventory.tsv"
		contractTestPath = "contract_test.go"
		fakeTestPath     = "fake_test.go"
		captureDir       = "testdata/captured"
	)

	rows := readAnswerInventory(t, inventoryPath)
	rowByID := make(map[string]inventoryRow, len(rows))
	for _, r := range rows {
		rowByID[r.id] = r
	}

	declared := make(map[string]Answer, len(fakeAnswers))
	for i, a := range fakeAnswers {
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
			t.Errorf("fakeAnswers[%d]: answer %q has no row in %s", i, a.ID, inventoryPath)
		}
	}

	contractSrcBytes, contractErr := os.ReadFile(contractTestPath)
	contractSrc := string(contractSrcBytes)
	fakeSrcBytes, fakeErr := os.ReadFile(fakeTestPath)
	fakeSrc := string(fakeSrcBytes)

	contractRows := 0
	fakeOnlyRows := 0
	for _, r := range rows {
		if _, ok := declared[r.id]; !ok {
			t.Errorf("%s:%d: row %q has no entry in fakeAnswers", inventoryPath, r.line, r.id)
		}
		switch r.kind {
		case "contract":
			contractRows++
			if contractErr == nil {
				if !strings.Contains(contractSrc, "func "+r.heldBy+"(") {
					t.Errorf("%s:%d: contract row %q names test %q not found in %s", inventoryPath, r.line, r.id, r.heldBy, contractTestPath)
				}
				if !sourceMentionsID(contractSrc, r.id) {
					t.Errorf("%s:%d: contract row %q is not referenced by ID in %s", inventoryPath, r.line, r.id, contractTestPath)
				}
			}
			if r.capture == "-" || r.capture == "no capture" {
				t.Errorf("%s:%d: contract row %q must name a capture file, got %q", inventoryPath, r.line, r.id, r.capture)
			} else {
				capPath := filepath.Join(captureDir, r.capture)
				if !fileExists(capPath) {
					base, hasBase := emptyListBaseCapture[r.capture]
					if !hasBase || !fileExists(filepath.Join(captureDir, base)) {
						t.Errorf("%s:%d: contract row %q missing capture file %s", inventoryPath, r.line, r.id, capPath)
					}
				}
			}
		case "fake-only":
			fakeOnlyRows++
			if r.capture != "-" {
				t.Errorf("%s:%d: fake-only row %q must have capture '-', got %q", inventoryPath, r.line, r.id, r.capture)
			}
			if fakeErr == nil && !sourceMentionsID(fakeSrc, r.id) {
				t.Errorf("%s:%d: fake-only row %q is not referenced by ID in %s", inventoryPath, r.line, r.id, fakeTestPath)
			}
		}
	}

	if contractRows > 0 && contractErr != nil {
		t.Errorf("contract test file %s missing (required by %d contract rows): %v", contractTestPath, contractRows, contractErr)
	}
	if fakeOnlyRows > 0 && fakeErr != nil {
		t.Errorf("fake test file %s missing (required by %d fake-only rows): %v", fakeTestPath, fakeOnlyRows, fakeErr)
	}
}
