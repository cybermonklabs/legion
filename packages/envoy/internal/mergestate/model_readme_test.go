package mergestate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestMergeStateReadmeClaimsMatchTheManifest holds the stall-notice-envoy README's claims table to
// the model's manifest entry: every row names only properties the entry holds, and every property
// the entry checks is named by a row, so a row taken out leaves its properties unnamed. A person
// can set STALL_NOTICE_ENVOY_README_CONTROL to row-removed, missing-property or unquoted-property
// to see the check refuse the README with that control applied to its first claim row.
func TestMergeStateReadmeClaimsMatchTheManifest(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	readme, err := os.ReadFile(filepath.Join(root, "tests", "models", "stall-notice-envoy", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "tests", "models", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	properties, err := readmeManifestProperties(raw, "stall-notice-envoy", "./internal/mergestate", "^"+t.Name()+"$")
	if err != nil {
		t.Fatal(err)
	}
	text := string(readme)
	if control := os.Getenv("STALL_NOTICE_ENVOY_README_CONTROL"); control != "" {
		if text, err = readmeClaimsControl(text, control, 0); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := checkReadmeClaims(text, properties)
	if err != nil {
		t.Fatal(err)
	}
	for row := range rows {
		t.Run(fmt.Sprintf("row-%d-removed", row+1), func(t *testing.T) {
			refuseReadmeControl(t, text, "row-removed", row, properties)
		})
	}
	for _, control := range []string{"missing-property", "unquoted-property"} {
		t.Run(control, func(t *testing.T) {
			refuseReadmeControl(t, text, control, 0, properties)
		})
	}
}

func refuseReadmeControl(t *testing.T, text, control string, row int, properties map[string]string) {
	t.Helper()
	mutated, err := readmeClaimsControl(text, control, row)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkReadmeClaims(mutated, properties); err == nil {
		t.Fatalf("the check accepted the README with control %s on claim row %d", control, row+1)
	} else {
		t.Logf("control %s on claim row %d refused: %v", control, row+1, err)
	}
}

// readmeManifestProperties returns the kind of each property of the model whose id is id, leaving
// out the properties of the Go test that runs run in pkg, which is this test. It refuses a
// manifest whose model names no such Go test, since then no models run reaches the check.
func readmeManifestProperties(raw []byte, id, pkg, run string) (map[string]string, error) {
	type manifestModel struct {
		ID         string `json:"id"`
		Properties []struct {
			Name   string `json:"name"`
			Kind   string `json:"kind"`
			GoTest string `json:"go_test"`
		} `json:"properties"`
		GoTests []struct {
			Name    string `json:"name"`
			Package string `json:"package"`
			Run     string `json:"run"`
		} `json:"go_tests"`
	}
	var manifest struct {
		Models []manifestModel `json:"models"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(manifest.Models, func(m manifestModel) bool { return m.ID == id })
	if i < 0 {
		return nil, fmt.Errorf("the manifest has no model %s", id)
	}
	model := manifest.Models[i]
	self := ""
	for _, test := range model.GoTests {
		if test.Package == pkg && test.Run == run {
			self = test.Name
		}
	}
	if self == "" {
		return nil, fmt.Errorf("model %s names no Go test that runs %s in %s", id, run, pkg)
	}
	properties := map[string]string{}
	for _, p := range model.Properties {
		if p.GoTest != self {
			properties[p.Name] = p.Kind
		}
	}
	if len(properties) == 0 {
		return nil, fmt.Errorf("model %s holds no property for the README to name", id)
	}
	return properties, nil
}

var readmeReference = regexp.MustCompile("`([^`]+)`")

// claimsColumns are the claims table's columns; the last names the row's properties.
const claimsColumns = 7

// claimRows returns the line index of each row of the README's claims table: the table whose
// header's first cell is Claim.
func claimRows(lines []string) []int {
	var rows []int
	in := false
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "| Claim |"):
			in = true
		case !strings.HasPrefix(line, "|"):
			in = false
		case in && !strings.HasPrefix(line, "| ---"):
			rows = append(rows, i)
		}
	}
	return rows
}

func claimCells(line string) []string {
	cells := strings.Split(strings.Trim(line, "|"), "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

// checkReadmeClaims returns the number of claim rows, or the first row or property that breaks
// the rule of the test.
func checkReadmeClaims(text string, properties map[string]string) (int, error) {
	lines := strings.Split(text, "\n")
	rows := claimRows(lines)
	if len(rows) == 0 {
		return 0, errors.New("the README has no claims table")
	}
	claims, named := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		cells := claimCells(lines[row])
		if len(cells) != claimsColumns {
			return 0, fmt.Errorf("claim row has %d cells, want %d: %s", len(cells), claimsColumns, lines[row])
		}
		claim := cells[0]
		if claims[claim] {
			return 0, fmt.Errorf("two claim rows name the claim %q", claim)
		}
		claims[claim] = true
		for n, cell := range cells {
			if cell == "" {
				return 0, fmt.Errorf("claim %q has an empty column %d", claim, n+1)
			}
		}
		cell := cells[claimsColumns-1]
		refs := readmeReference.FindAllStringSubmatch(cell, -1)
		if len(refs) == 0 {
			return 0, fmt.Errorf("claim %q names no property", claim)
		}
		if rest := strings.Trim(readmeReference.ReplaceAllString(cell, ""), " ,"); rest != "" {
			return 0, fmt.Errorf("claim %q names %q, which is no property reference", claim, rest)
		}
		for _, ref := range refs {
			if _, ok := properties[ref[1]]; !ok {
				return 0, fmt.Errorf("claim %q names %s, which the manifest's model does not hold", claim, ref[1])
			}
			named[ref[1]] = true
		}
	}
	var unnamed []string
	for name, kind := range properties {
		if !named[name] {
			unnamed = append(unnamed, kind+" "+name)
		}
	}
	if len(unnamed) > 0 {
		slices.Sort(unnamed)
		return 0, fmt.Errorf("no claim row names the manifest's %s", strings.Join(unnamed, ", "))
	}
	return len(rows), nil
}

// readmeClaimsControl returns text with one control applied to its claim row row. Each control
// changes only this copy, so it races no other check or edit.
func readmeClaimsControl(text, control string, row int) (string, error) {
	lines := strings.Split(text, "\n")
	rows := claimRows(lines)
	if row >= len(rows) {
		return "", fmt.Errorf("control %s: the claims table has %d rows, not %d", control, len(rows), row+1)
	}
	line := rows[row]
	cells := claimCells(lines[line])
	switch control {
	case "row-removed":
		lines = slices.Delete(lines, line, line+1)
	case "missing-property":
		cells[len(cells)-1] = "`missingProperty`"
		lines[line] = "| " + strings.Join(cells, " | ") + " |"
	case "unquoted-property":
		cells[len(cells)-1] += ", missingProperty"
		lines[line] = "| " + strings.Join(cells, " | ") + " |"
	default:
		return "", fmt.Errorf("unknown README control %q", control)
	}
	return strings.Join(lines, "\n"), nil
}
