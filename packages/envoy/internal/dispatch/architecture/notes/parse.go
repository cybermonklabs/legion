package notes

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// DependencyKind is a depends_on edge's kind: Build where the component's code imports or may import
// the target's, Runtime where it reaches the target only as it runs (an event subject, an HTTP route,
// a wire contract, a deploy). An edge of both is Build.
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

const dependsOnForm = "depends_on must map each target's id to the kind of the edge on one line, as {contracts: build, envoy-listener: runtime}, or be {} for no edge"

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
		if !text.StorableBytes(content) {
			problems = append(problems, fmt.Errorf("%s: file must be valid UTF-8 text without NUL bytes", name))
			continue
		}
		matter, prose, err := splitFrontMatter(content)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
			continue
		}
		for _, problem := range matter.DependsOn.problems {
			problems = append(problems, fmt.Errorf("%s: %s", name, problem))
		}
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

func unstorableFrontMatter(matter frontMatter) string {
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
	if key, value := flowDependsOn(block); key != nil && !dependsOnOnItsLine(block, key, value) {
		matter.DependsOn.edges = nil
		if !slices.Contains(matter.DependsOn.problems, dependsOnForm) {
			matter.DependsOn.problems = append(matter.DependsOn.problems, dependsOnForm)
		}
	}
	return matter, body, nil
}

func flowDependsOn(block string) (*yaml.Node, *yaml.Node) {
	var document yaml.Node
	if yaml.Unmarshal([]byte(block), &document) != nil || len(document.Content) == 0 {
		return nil, nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, nil
	}
	for pair := 0; pair+1 < len(root.Content); pair += 2 {
		key, value := root.Content[pair], root.Content[pair+1]
		if key.Kind != yaml.ScalarNode || key.Value != "depends_on" {
			continue
		}
		if value.Kind != yaml.MappingNode || value.Style&yaml.FlowStyle == 0 {
			return nil, nil
		}
		return key, value
	}
	return nil, nil
}

func dependsOnOnItsLine(block string, key, value *yaml.Node) bool {
	if value.Line != key.Line {
		return false
	}
	line := blockLine(block, key.Line)
	at := 0
	for column := 1; column < value.Column && at < len(line); column++ {
		_, size := utf8.DecodeRuneInString(line[at:])
		at += size
	}
	depth := 0
	for ; at < len(line); at++ {
		switch line[at] {
		case '{', '[':
			depth++
		case '}', ']':
			if depth--; depth == 0 {
				return true
			}
		case '#':
			return false
		case '!':
			for at+1 < len(line) && line[at+1] != ' ' && line[at+1] != '\t' {
				at++
			}
		}
	}
	return false
}

func blockLine(block string, line int) string {
	start := 0
	for at, char := range block {
		switch {
		case char == '\r' && strings.HasPrefix(block[at+1:], "\n"):
		case char == '\r', char == '\n', char == '\u0085', char == '\u2028', char == '\u2029':
			if line--; line == 0 {
				return block[start:at]
			}
			start = at + utf8.RuneLen(char)
		}
	}
	return block[start:]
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
