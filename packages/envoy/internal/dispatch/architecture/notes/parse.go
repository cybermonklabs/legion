// Package notes holds the rules of one architecture note set: every *.md
// file of .dispatch/architecture/ at one commit. IsNote, with GitKind or
// FileKind, decides which entries of the directory are notes, CheckSize
// bounds a note, ReadSet reads the note set of a checkout's directory by
// those two, and Parse validates the set and returns its model. IsNote and
// CheckSize are the one note rule and bound that both the Dispatch server's
// GitHub reader (githubapp's Dir and DirFiles) and the architecture-check
// and spec-check commands (cmd/architecture-check and cmd/spec-check, through
// ReadSet) call. The package is pure, with no database and no network; the
// architecture package's importer owns fetching and projection. Apart from
// the standard library, it imports only gopkg.in/yaml.v3 and
// internal/dispatch/text.
package notes

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// DependencyKind is the kind of a depends_on edge: Build where the component's code imports the
// target's, else Runtime, where the component reaches the target only as it runs (an event
// subject, an HTTP route, a wire contract, a deploy). An edge of both is Build.
type DependencyKind string

const (
	Build   DependencyKind = "build"
	Runtime DependencyKind = "runtime"
)

// Dependency is one depends_on edge of a component: the target's id and the kind of the edge.
type Dependency struct {
	ID   string
	Kind DependencyKind
}

// Component is one note of the set. DependsOn is sorted by ID, so projection order is
// deterministic.
type Component struct {
	ID        string
	Title     string
	Prose     string
	Parent    string
	External  bool
	DependsOn []Dependency
	Paths     []string
}

// Model is a validated component set. Components are sorted by id so
// projection order is deterministic.
type Model struct {
	Components []Component
}

type frontMatter struct {
	Title     string    `yaml:"title"`
	Parent    string    `yaml:"parent"`
	DependsOn dependsOn `yaml:"depends_on"`
	Paths     []string  `yaml:"paths"`
	External  bool      `yaml:"external"`
}

// dependsOn is a note's depends_on, one flow mapping of each target's id to the kind of the edge,
// written on one line with its key: `depends_on: {contracts: build, envoy-listener: runtime}`. A
// block mapping is refused, and so is a flow mapping that is not on one line with its key, which
// splitFrontMatter refuses, since UnmarshalYAML sees neither the key nor where the mapping ends. An
// absent depends_on, a null one and `{}` are no edge. edges is every good edge, sorted by id, and
// problems names each bad one without the note's name, which Parse writes before it.
type dependsOn struct {
	edges    []Dependency
	problems []string
}

// UnmarshalYAML reads depends_on from its node, and answers one problem for each bad edge rather
// than an error, so the decode goes on and Parse names every one. yaml.v3 refuses a key written
// twice only in the mappings it decodes itself, so this refuses one here.
func (d *dependsOn) UnmarshalYAML(node *yaml.Node) error {
	switch {
	case node.Kind == yaml.SequenceNode && len(node.Content) > 0:
		// The list form, which has no kind: each entry is an edge with none.
		for _, entry := range node.Content {
			if entry.Kind != yaml.ScalarNode {
				d.problems = append(d.problems, dependsOnForm)
				continue
			}
			d.problems = append(d.problems, fmt.Sprintf("depends_on edge %q has no kind (write build or runtime)", entry.Value))
		}
		return nil
	case node.Kind != yaml.MappingNode || node.Style&yaml.FlowStyle == 0:
		d.problems = append(d.problems, dependsOnForm)
		return nil
	}
	written := map[string]int{}
	for pair := 0; pair+1 < len(node.Content); pair += 2 {
		key, value := node.Content[pair], node.Content[pair+1]
		if key.Kind != yaml.ScalarNode {
			d.problems = append(d.problems, dependsOnForm)
			continue
		}
		target := key.Value
		if written[target]++; written[target] > 1 {
			if written[target] == 2 {
				d.problems = append(d.problems, fmt.Sprintf("depends_on edge %q is written more than once", target))
			}
			continue
		}
		switch kind := DependencyKind(value.Value); {
		case value.Kind != yaml.ScalarNode:
			d.problems = append(d.problems, fmt.Sprintf("depends_on edge %q has %s for its kind (write build or runtime)", target, nodeKindName(value.Kind)))
		case value.ShortTag() == "!!null" || kind == "":
			// `{a: }`, `{a: ~}` and `{a: null}`, and `{a: ""}`.
			d.problems = append(d.problems, fmt.Sprintf("depends_on edge %q has no kind (write build or runtime)", target))
		case kind != Build && kind != Runtime:
			d.problems = append(d.problems, fmt.Sprintf("depends_on edge %q has the unknown kind %q (write build or runtime)", target, value.Value))
		default:
			d.edges = append(d.edges, Dependency{ID: target, Kind: kind})
		}
	}
	slices.SortFunc(d.edges, func(a, b Dependency) int { return strings.Compare(a.ID, b.ID) })
	return nil
}

// dependsOnForm is the problem of a depends_on that is not a flow mapping of ids to kinds on one line.
const dependsOnForm = "depends_on must map each target's id to the kind of the edge on one line, as {contracts: build, envoy-listener: runtime}, or be {} for no edge"

// nodeKindName names, with its article, a YAML node that is not a scalar and stands for a value.
func nodeKindName(kind yaml.Kind) string {
	switch kind {
	case yaml.SequenceNode:
		return "a list"
	case yaml.MappingNode:
		return "a mapping"
	default:
		return "an alias"
	}
}

func Parse(files map[string][]byte) (Model, error) {
	var problems []error
	components := map[string]Component{}
	firstFile := map[string]string{}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		id := strings.ToLower(strings.TrimSuffix(name, ".md"))
		if !strings.HasSuffix(name, ".md") || !text.IsComponentID(id) {
			problems = append(problems, fmt.Errorf("%s: file name must be <slug>.md (slug: %s)", name, text.ComponentIDPattern))
			continue
		}
		content := files[name]
		// Text only: the prose lands in a text column and the snapshot in
		// jsonb, neither of which takes invalid UTF-8 or NUL — reject here so
		// the failure is a named model problem, not a projection error.
		if !text.StorableBytes(content) {
			problems = append(problems, fmt.Errorf("%s: file must be valid UTF-8 text without NUL bytes", name))
			continue
		}
		matter, prose, err := splitFrontMatter(content)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
			continue
		}
		// A bad edge is a problem of its own: the note is still read, without that edge, so no
		// other check names the note as missing.
		for _, problem := range matter.DependsOn.problems {
			problems = append(problems, fmt.Errorf("%s: %s", name, problem))
		}
		// YAML spells U+0000 in plain ASCII ("\0", "\x00", "\u0000"), so the
		// decoded front matter is checked as the bytes were.
		if field := unstorableFrontMatter(matter); field != "" {
			problems = append(problems, fmt.Errorf("%s: front matter %s must be valid UTF-8 text without NUL characters", name, field))
			continue
		}
		if existing, dup := firstFile[id]; dup {
			problems = append(problems, fmt.Errorf("%s: duplicate component id %q (already defined by %s)", name, id, existing))
			continue
		}
		firstFile[id] = name
		component := Component{
			ID:        id,
			Title:     matter.Title,
			Prose:     prose,
			Parent:    matter.Parent,
			External:  matter.External,
			DependsOn: matter.DependsOn.edges,
			Paths:     matter.Paths,
		}
		if component.Title == "" {
			component.Title = id
		}
		for _, path := range component.Paths {
			if !validRepoPath(path) {
				problems = append(problems, fmt.Errorf("%s: path %q must be repo-relative (no leading /, no .. segment)", name, path))
			}
		}
		components[id] = component
	}

	ids := make([]string, 0, len(components))
	for id := range components {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		component := components[id]
		name := firstFile[id]
		if component.Parent != "" {
			if _, ok := components[component.Parent]; !ok {
				problems = append(problems, fmt.Errorf("%s: unknown parent %q", name, component.Parent))
			}
		}
		for _, dependency := range component.DependsOn {
			if dependency.ID == id {
				problems = append(problems, fmt.Errorf("%s: component depends on itself", name))
				continue
			}
			if _, ok := components[dependency.ID]; !ok {
				problems = append(problems, fmt.Errorf("%s: unknown depends_on %q", name, dependency.ID))
			}
		}
	}
	problems = append(problems, containmentCycles(ids, components, firstFile)...)

	if len(problems) > 0 {
		return Model{}, errors.Join(problems...)
	}
	model := Model{Components: make([]Component, 0, len(ids))}
	for _, id := range ids {
		model.Components = append(model.Components, components[id])
	}
	return model, nil
}

// unstorableFrontMatter names the first front-matter field holding a
// string PostgreSQL cannot store (text.Storable), or returns "".
func unstorableFrontMatter(matter frontMatter) string {
	// An edge's kind is Build or Runtime (dependsOn.UnmarshalYAML keeps no other), so only its
	// target's id can hold such a string.
	dependsOn := make([]string, 0, len(matter.DependsOn.edges))
	for _, edge := range matter.DependsOn.edges {
		dependsOn = append(dependsOn, edge.ID)
	}
	fields := []struct {
		name   string
		values []string
	}{
		{"title", []string{matter.Title}},
		{"parent", []string{matter.Parent}},
		{"depends_on", dependsOn},
		{"paths", matter.Paths},
	}
	for _, field := range fields {
		for _, value := range field.values {
			if !text.Storable(value) {
				return field.name
			}
		}
	}
	return ""
}

func containmentCycles(ids []string, components map[string]Component, firstFile map[string]string) []error {
	reported := map[string]bool{}
	var problems []error
	for _, start := range ids {
		seen := map[string]int{}
		var chain []string
		current := start
		for current != "" && !reported[current] {
			if at, ok := seen[current]; ok {
				cycle := chain[at:]
				for _, member := range cycle {
					reported[member] = true
				}
				problems = append(problems, fmt.Errorf("%s: containment cycle %s", firstFile[cycle[0]], strings.Join(append(cycle, cycle[0]), " -> ")))
				break
			}
			seen[current] = len(chain)
			chain = append(chain, current)
			next, ok := components[current]
			if !ok {
				break
			}
			current = next.Parent
		}
	}
	return problems
}

// splitFrontMatter separates the optional leading `---` YAML block from the
// markdown body. A file without front matter is all body with defaults; an
// empty block (`---` immediately closed by `---`) is the same. The closer is
// the first line after the opener that is exactly `---` (CR-trimmed) — a
// `---foo` line or a horizontal rule inside the body is not one. Front-matter
// keys are checked against the known set, so a typo (`depends-on`,
// `parents`) is a named problem rather than a silently dropped edge. A byte order mark the file
// starts with is passed over before the opener is looked for, as a reader of markdown drops it
// before the first line, so a file that starts with one reads its front matter as the file without
// it would; a file with no front matter is all body, its mark included, and a second mark is the
// first line's text, so the line behind two opens no front matter. A depends_on flow mapping that
// is not on one line with its key, one that starts or closes on a later line, is the one problem
// dependsOnForm and no edge: the block up to the end of the key's line holds depends_on as a flow
// mapping only when the whole mapping is on that line, since a flow mapping that does not close
// there is not YAML.
func splitFrontMatter(content []byte) (frontMatter, string, error) {
	markdown := string(content)
	var matter frontMatter
	withoutMark, _ := text.WithoutLeadingMark(markdown)
	opener, rest, found := strings.Cut(withoutMark, "\n")
	if strings.TrimSuffix(opener, "\r") != "---" {
		return matter, markdown, nil
	}
	if !found {
		return matter, "", errors.New("unclosed front matter (missing closing ---)")
	}
	lines := strings.Split(rest, "\n")
	closer := -1
	for n, line := range lines {
		if strings.TrimSuffix(line, "\r") == "---" {
			closer = n
			break
		}
	}
	if closer < 0 {
		return matter, "", errors.New("unclosed front matter (missing closing ---)")
	}
	block := strings.Join(lines[:closer], "\n")
	body := strings.Join(lines[closer+1:], "\n")
	decoder := yaml.NewDecoder(strings.NewReader(block))
	decoder.KnownFields(true)
	if err := decoder.Decode(&matter); err != nil && !errors.Is(err, io.EOF) {
		return frontMatter{}, "", fmt.Errorf("front matter: %w", err)
	}
	if key := flowDependsOn(block); key != nil && flowDependsOn(block[:lineEnd(block, key.Line)]) == nil {
		matter.DependsOn = dependsOn{problems: []string{dependsOnForm}}
	}
	return matter, body, nil
}

// flowDependsOn answers the depends_on key at the top level of a front-matter block when its value
// is a flow mapping, and nil when the value is another node, when the block has no depends_on and
// when the block is not YAML.
func flowDependsOn(block string) *yaml.Node {
	var document yaml.Node
	if yaml.Unmarshal([]byte(block), &document) != nil || len(document.Content) == 0 {
		return nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	for pair := 0; pair+1 < len(root.Content); pair += 2 {
		key, value := root.Content[pair], root.Content[pair+1]
		if key.Kind != yaml.ScalarNode || key.Value != "depends_on" {
			continue
		}
		if value.Kind != yaml.MappingNode || value.Style&yaml.FlowStyle == 0 {
			return nil
		}
		return key
	}
	return nil
}

// lineEnd answers the offset in block at which its line-th line ends, its lines counted from 1 as
// yaml.v3 counts a node's Line: "\r\n", "\r", "\n", U+0085, U+2028 and U+2029 each end one.
func lineEnd(block string, line int) int {
	for at, char := range block {
		switch {
		case char == '\r' && strings.HasPrefix(block[at+1:], "\n"):
			// "\r\n" is one line break, which its "\n" ends.
		case char == '\r', char == '\n', char == '\u0085', char == '\u2028', char == '\u2029':
			if line--; line == 0 {
				return at
			}
		}
	}
	return len(block)
}

func validRepoPath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}
