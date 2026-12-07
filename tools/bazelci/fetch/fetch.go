// Package fetch reads the inventory of the targets that fetch at their own run time
// (bazel/fetch/targets.json) and compares the targets an outage drill's run did not force with
// the eight targets R13 excepts.
//
// Each inventory target outside the exceptions holds a marker of its own: a file of the external
// repository @cache_fetch_drill (bazel/fetch/repositories.bzl), named by MarkerName of the
// target's label, that a test holds in its data and a release build's action as an input. A
// drill that forces the targets writes its run's id into every marker, so the digest of each
// marker changes and each holder's fetch-dependent spawn executes again; a marker still at 0
// means its target was not forced, whatever else made it execute. Unforced reads which targets
// were not forced from the markers each target holds (`bazel query 'rdeps(//...,
// @cache_fetch_drill//:*, 1)' --output=graph`, ParseQueryGraph) and the markers whose digest
// changed between two runs' compact execution logs, and Compare holds the unforced set to
// ApprovedExceptions.
package fetch

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ApprovedExceptions are the eight targets R13 excepts, sorted: the three tests whose subject is a
// live fetch and the five image builds whose Dockerfiles fetch their base images and packages
// (dispatch://INFRA-7803/comment/41eec950-1b2a-49d9-a934-9e802dfd5974). No other target is
// excepted.
var ApprovedExceptions = []string{
	"//.github/ci/jobs:proof_sdk_offline_test",

	"//.github/ci/jobs:tool_fallback_arm_test",

	"//.github/ci/jobs:tool_fallback_test",

	"//:browser_image",

	"//packages/daemon:worker_image",

	"//packages/envoy/infra/host/heldportwrapper:heldport_image",

	"//packages/envoy:merge_window_image",

	"//packages/envoy:smoke_image",
}

// Repository is the apparent name of the external repository that holds the markers.
const Repository = "cache_fetch_drill"

// Target is one runtime fetcher of the inventory.
type Target struct {
	// Label is the target's label, in the main repository: //<package>:<name>.
	Label string `json:"label"`
	// Exception marks one of ApprovedExceptions, which holds no marker.
	Exception bool `json:"exception,omitempty"`
}

// Inventory is bazel/fetch/targets.json: every target that fetches at its own run time.
type Inventory struct {
	// About says what the file is, for its reader.
	About   string   `json:"about"`
	Targets []Target `json:"targets"`
}

// label is a label of the main repository with a package and a name: //<package>:<name>.
var label = regexp.MustCompile(`^//[A-Za-z0-9_./-]*:[A-Za-z0-9_.+-]+$`)

// ReadInventory decodes an inventory and refuses one that is not a sorted list of distinct
// main-repository labels, so the file has one spelling and a duplicate cannot hide.
func ReadInventory(r io.Reader) (Inventory, error) {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	var inventory Inventory
	if err := decoder.Decode(&inventory); err != nil {
		return Inventory{}, fmt.Errorf("read the runtime-fetcher inventory: %w", err)
	}
	if decoder.More() {
		return Inventory{}, fmt.Errorf("read the runtime-fetcher inventory: a second value follows the inventory")
	}
	for i, target := range inventory.Targets {
		if !label.MatchString(target.Label) {
			return Inventory{}, fmt.Errorf("the runtime-fetcher inventory lists %q, which is no label //<package>:<name>", target.Label)
		}
		if i > 0 && inventory.Targets[i-1].Label >= target.Label {
			return Inventory{}, fmt.Errorf("the runtime-fetcher inventory lists %q after %q: its labels are distinct and sorted", target.Label, inventory.Targets[i-1].Label)
		}
	}
	return inventory, nil
}

// LoadInventory reads the inventory at path.
func LoadInventory(path string) (Inventory, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Inventory{}, err
	}
	inventory, err := ReadInventory(bytes.NewReader(data))
	if err != nil {
		return Inventory{}, fmt.Errorf("%s: %w", path, err)
	}
	return inventory, nil
}

// MarkerName is the file name of label's marker: label with each byte but an ASCII letter, a
// digit, '_', '.' and '-' written as % and two upper-case hex digits, so the name holds no '/'
// and MarkerTarget reverses it. bazel/fetch/repositories.bzl names the files the same way.
func MarkerName(label string) string {
	var name strings.Builder
	for i := range len(label) {
		c := label[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '.' || c == '-' {
			name.WriteByte(c)
		} else {
			fmt.Fprintf(&name, "%%%02X", c)
		}
	}
	return name.String()
}

// MarkerTarget is the label whose marker is named name.
func MarkerTarget(name string) (string, error) {
	var target strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] != '%' {
			target.WriteByte(name[i])
			continue
		}
		if i+2 >= len(name) {
			return "", fmt.Errorf("the marker name %q ends inside an escape", name)
		}
		c, err := strconv.ParseUint(name[i+1:i+3], 16, 8)
		if err != nil {
			return "", fmt.Errorf("the marker name %q holds %q, which is no escape: %w", name, name[i:i+3], err)
		}
		target.WriteByte(byte(c))
		i += 2
	}
	return target.String(), nil
}

// MarkerOf is the marker named by s, a label of @cache_fetch_drill in any spelling Bazel prints
// (@cache_fetch_drill//:<name>, @@+_repo_rules+cache_fetch_drill//:<name>) or a path of its file
// under an output base or an execution root (external/+_repo_rules+cache_fetch_drill/<name>), and
// whether s names one.
func MarkerOf(s string) (string, bool) {
	if repository, name, found := strings.Cut(s, "//:"); found {
		return name, isMarkerRepository(strings.TrimLeft(repository, "@")) && name != ""
	}
	directory, name, found := strings.Cut(s, "/")
	for found {
		if directory == "external" {
			repository, name, found := strings.Cut(name, "/")
			return name, found && isMarkerRepository(repository) && name != "" && !strings.Contains(name, "/")
		}
		directory, name, found = strings.Cut(name, "/")
	}
	return "", false
}

// isMarkerRepository answers whether a repository's apparent or canonical name is the markers'.
func isMarkerRepository(name string) bool {
	return name == Repository || strings.HasSuffix(name, "+"+Repository)
}

// Holders maps each target to the markers it holds directly, by name.
type Holders map[string][]string

// edge is one line of `bazel query --output=graph --nograph:factored` that draws an edge.
var edge = regexp.MustCompile(`^\s*"([^"]+)"\s*->\s*"([^"]+)"\s*$`)

// ParseQueryGraph reads the markers each target holds from the output of
// `bazel query 'rdeps(//..., @cache_fetch_drill//:*, 1)' --output=graph --nograph:factored`: each
// edge from a target to a marker. Edges between two targets are no marker's, and are skipped.
func ParseQueryGraph(r io.Reader) (Holders, error) {
	holders := Holders{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		match := edge.FindStringSubmatch(scanner.Text())
		if match == nil {
			continue
		}
		marker, ok := MarkerOf(match[2])
		if !ok {
			continue
		}
		holder := strings.TrimPrefix(strings.TrimPrefix(match[1], "@@"), "@")
		if !slices.Contains(holders[holder], marker) {
			holders[holder] = append(holders[holder], marker)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read bazel query's graph: %w", err)
	}
	return holders, nil
}

// Unforced lists, sorted, each target of the inventory that the run did not force: a target is
// forced when it holds its own marker and that marker's digest changed (changed, by marker
// name). A target that holds no marker, holds only another target's, or whose marker kept its
// digest was not forced, even if another input made it execute.
func Unforced(inventory Inventory, holders Holders, changed map[string]bool) []string {
	var unforced []string
	for _, target := range inventory.Targets {
		forced := false
		for _, marker := range holders[target.Label] {
			if owner, err := MarkerTarget(marker); err == nil && owner == target.Label && changed[marker] {
				forced = true
				break
			}
		}
		if !forced {
			unforced = append(unforced, target.Label)
		}
	}
	slices.Sort(unforced)
	return unforced
}

// Comparison is a run's unforced set held to ApprovedExceptions.
type Comparison struct {
	// Unforced is the run's unforced set, sorted.
	Unforced []string
	// Missing are the approved exceptions the run forced or the inventory does not list.
	Missing []string
	// Extra are the unforced targets that are no approved exception: excepted outside R13.
	Extra []string
}

// Compare holds unforced, the targets a run did not force, to ApprovedExceptions.
func Compare(unforced []string) Comparison {
	comparison := Comparison{Unforced: slices.Sorted(slices.Values(unforced))}
	for _, label := range comparison.Unforced {
		if !slices.Contains(ApprovedExceptions, label) {
			comparison.Extra = append(comparison.Extra, label)
		}
	}
	for _, label := range ApprovedExceptions {
		if !slices.Contains(comparison.Unforced, label) {
			comparison.Missing = append(comparison.Missing, label)
		}
	}
	return comparison
}

// Err is nil when the unforced set is exactly the eight approved exceptions, and otherwise names
// each target excepted outside R13 and each approved exception the run did not leave unforced.
func (c Comparison) Err() error {
	if len(c.Extra) == 0 && len(c.Missing) == 0 {
		return nil
	}
	var parts []string
	if len(c.Extra) > 0 {
		parts = append(parts, fmt.Sprintf("excepted outside R13 (not forced, and no approved exception): %s", strings.Join(c.Extra, ", ")))
	}
	if len(c.Missing) > 0 {
		parts = append(parts, fmt.Sprintf("approved exceptions the run did not leave unforced: %s", strings.Join(c.Missing, ", ")))
	}
	return fmt.Errorf("the unforced targets are not exactly R13's eight exceptions: %s", strings.Join(parts, "; "))
}
