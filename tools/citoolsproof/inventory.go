package citoolsproof

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
)

// Inventory is normalized JSON derived from the authoritative .github/ci-tools.yaml
// and actual consumer mappings, not a second pin authority. Shape:
// {"_comment":"provenance", "rows":[{"row":"tool", "architectures":["x86_64"],
// "sources":["github-release","ghcr-mirror"], "callers":[".github/actions/install-tool"],
// "primary_url":"https://example.invalid/tool", "declined":false}]}.
// Installer subjects name install-mise:rows explicitly beside their other consumers.
// Empty callers remain unplaced, never disappear. Declines have a
// no_second_source:<name> identity and exactly their single source.
type Inventory struct {
	Comment string         `json:"_comment"`
	Rows    []InventoryRow `json:"rows"`
}

type InventoryRow struct {
	Row           string   `json:"row"`
	Architectures []string `json:"architectures"`
	Sources       []string `json:"sources"`
	Callers       []string `json:"callers"`
	PrimaryURL    string   `json:"primary_url"`
	Declined      bool     `json:"declined"`
}

// Tuple names an install independently of its version, bytes and source.
type Tuple struct {
	Row          string `json:"row"`
	Architecture string `json:"architecture"`
	Caller       string `json:"caller"`
}

// DecodeInventory accepts only the normalized shape documented on Inventory.
// Only _comment is optional; all other documented fields require their exact case.
func DecodeInventory(r io.Reader) (Inventory, error) {
	var inventory Inventory
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	var data json.RawMessage
	if err := d.Decode(&data); err != nil {
		return inventory, err
	}
	if err := obsJSONShape(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return inventory, err
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		return inventory, err
	}
	fields := "rows"
	if _, present := document["_comment"]; present {
		fields += " _comment"
	}
	if err := obsRequired(data, fields); err != nil {
		return inventory, err
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(document["rows"], &rows); err != nil {
		return inventory, err
	}
	for _, row := range rows {
		if err := obsRequired(row, "row architectures sources callers primary_url declined"); err != nil {
			return inventory, err
		}
	}
	inner := json.NewDecoder(bytes.NewReader(data))
	inner.DisallowUnknownFields()
	if err := inner.Decode(&inventory); err != nil {
		return inventory, err
	}
	var extra json.RawMessage
	if err := d.Decode(&extra); err != io.EOF {
		return inventory, errors.New("extra inventory JSON value")
	}
	_, err := RequiredTuples(inventory, "all")
	return inventory, err
}

func obsSelectedMachine(machine string) (string, error) {
	if machine == "" {
		switch runtime.GOARCH {
		case "amd64":
			machine = "x86_64"
		case "arm64":
			machine = "aarch64"
		}
	}
	if machine != "all" && !obsMachine(machine) {
		return "", fmt.Errorf("unknown machine %q", machine)
	}
	return machine, nil
}

// RequiredTuples includes every row, retaining an unknown/unknown tuple and an
// error when no caller installs a row. An empty machine selects this Go binary's
// architecture; all selects both. Other-machine tuples are not required.
func RequiredTuples(inventory Inventory, machine string) ([]Tuple, error) {
	selected, err := obsSelectedMachine(machine)
	if err != nil {
		return nil, err
	}
	if len(inventory.Rows) == 0 {
		return nil, errors.New("inventory has no rows")
	}
	seen := map[string]bool{}
	var tuples []Tuple
	var problems []error
	for _, row := range inventory.Rows {
		if !obsWord(row.Row) || seen[row.Row] {
			return nil, fmt.Errorf("missing or duplicate row %q", row.Row)
		}
		seen[row.Row] = true
		if row.Declined != strings.HasPrefix(row.Row, "no_second_source:") {
			return nil, fmt.Errorf("decline identity disagrees for %s", row.Row)
		}
		if len(row.Sources) == 0 || (row.Declined && len(row.Sources) != 1) {
			return nil, fmt.Errorf("missing source declaration for %s", row.Row)
		}
		for i, source := range row.Sources {
			if !obsSource(source) || slices.Contains(row.Sources[:i], source) {
				return nil, fmt.Errorf("invalid source for %s", row.Row)
			}
		}
		callers := row.Callers
		if len(callers) == 0 || len(row.Architectures) == 0 {
			tuples = append(tuples, Tuple{row.Row, "unknown", "unknown"})
			problems = append(problems, fmt.Errorf("unplaced row %s", row.Row))
			continue
		}
		for i, caller := range callers {
			if !obsCaller.MatchString(caller) || slices.Contains(callers[:i], caller) {
				return nil, fmt.Errorf("invalid caller %q", caller)
			}
			for j, arch := range row.Architectures {
				if !obsMachine(arch) || slices.Contains(row.Architectures[:j], arch) {
					return nil, fmt.Errorf("invalid architecture %q", arch)
				}
				if selected == "all" || selected == arch {
					tuples = append(tuples, Tuple{row.Row, arch, caller})
				}
			}
		}
	}
	return tuples, errors.Join(problems...)
}
