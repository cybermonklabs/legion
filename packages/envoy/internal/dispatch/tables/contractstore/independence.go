package contractstore

import (
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// The kinds of a source. A supported build, operator command or deployment reaches an operational
// one. A test-only one is reached by none of these, and the tree shows that it serves tests. Every
// other source is unknown, and is judged as an operational one is.
const (
	operationalScope = "operational"
	testScope        = "test-only"
	unknownScope     = "unknown"
)

type sourceScope struct {
	kind     string
	evidence []string
}

// sourceEvidence is a line of a source, and what it does with a word.
type sourceEvidence struct {
	source, does, word string
	line               int
}

func (e sourceEvidence) String() string {
	return fmt.Sprintf("%s:%d: %s %s", e.source, e.line, e.does, e.word)
}

// sourceEdge is a source that another one names, starts, sources or embeds. A possible edge comes
// from a name that the source computes.
type sourceEdge struct {
	from, to         string
	evidence         sourceEvidence
	possible, starts bool
}

type sourceGraph struct {
	files   map[string]*sourceFile
	bases   map[string][]string
	out, in map[string][]sourceEdge
	// tests says why a build target is a native test, and scripts which files such a test runs.
	tests   map[string]string
	scripts map[string]bool
	// tasks names the package scripts that a word can start.
	tasks map[string][]string
	// globs holds the files that each computed path can name.
	globs map[string][]string
	// origins spells the paths that a script joins from its own constants.
	origins *origins
}

func newSourceGraph(files map[string]*sourceFile) *sourceGraph {
	graph := &sourceGraph{
		files: files, bases: map[string][]string{}, out: map[string][]sourceEdge{}, in: map[string][]sourceEdge{}, tests: map[string]string{}, scripts: map[string]bool{}, tasks: map[string][]string{}, globs: map[string][]string{},
		origins: &origins{files: files, scripts: map[string][]*shellScript{}, seen: map[string]bool{}, inputs: map[*shellCall]string{}, calls: map[string][]scopedCall{}, spelled: map[string][]string{}},
	}
	names := slices.Sorted(maps.Keys(files))
	for _, name := range names {
		if files[name].exclusion == "" {
			graph.bases[path.Base(name)] = append(graph.bases[path.Base(name)], name)
		}
	}
	for _, name := range graph.bases["package.json"] {
		var manifest struct{ Scripts map[string]string }
		_ = json.Unmarshal([]byte(files[name].text), &manifest)
		for _, task := range slices.Sorted(maps.Keys(manifest.Scripts)) {
			graph.tasks[task] = append(graph.tasks[task], name+"#"+task)
			for _, word := range strings.Fields(manifest.Scripts[task]) {
				graph.mention(name+"#"+task, name, strings.Trim(word, `"'();`), 1, true)
			}
		}
	}
	for _, name := range names {
		if file := files[name]; file.exclusion == "" {
			graph.read(file)
		}
	}
	return graph
}

// membership says for each source whether supported use reaches it.
func (graph *sourceGraph) membership() map[string]sourceScope {
	names := slices.Sorted(maps.Keys(graph.files))
	scopes := map[string]sourceScope{}
	graph.reach(scopes, names)
	graph.isolate(scopes, names)
	for _, name := range names {
		if scopes[name].kind == "" {
			scopes[name] = sourceScope{unknownScope, nil}
		}
	}
	return scopes
}

func (graph *sourceGraph) add(edge sourceEdge) {
	graph.out[edge.from] = append(graph.out[edge.from], edge)
	graph.in[edge.to] = append(graph.in[edge.to], edge)
}

// reach marks everything that a supported start names, starts, sources or embeds.
func (graph *sourceGraph) reach(scopes map[string]sourceScope, names []string) {
	var pending []string
	for _, name := range names {
		if why := supportedStart(graph.files[name]); why != "" && !graph.runsTests(name) {
			scopes[name] = sourceScope{operationalScope, []string{name + ": " + why}}
			pending = append(pending, name)
		}
	}
	for len(pending) != 0 {
		name := pending[0]
		pending = pending[1:]
		for _, edge := range graph.out[name] {
			if scopes[edge.to].kind == "" && graph.tests[edge.to] == "" && !graph.mentions(edge) {
				scopes[edge.to] = sourceScope{operationalScope, append(slices.Clone(scopes[name].evidence), edge.evidence.String())}
				pending = append(pending, edge.to)
			}
		}
	}
}

// mentions reports a document that names a source and gives no command that runs it. A document that
// stands with tests is for whoever works on them.
func (graph *sourceGraph) mentions(edge sourceEdge) bool {
	file := graph.files[edge.from]
	return file != nil && file.language == "document" && (!edge.starts || testPlace(edge.from))
}

// runsTests reports a file that a native test runs and that nothing but tests names, which can stand
// beside a deployment.
func (graph *sourceGraph) runsTests(name string) bool {
	return graph.scripts[name] && !slices.ContainsFunc(graph.in[name], func(edge sourceEdge) bool { return graph.tests[edge.from] == "" })
}

// isolate marks the sources that only serve tests. Such a source stands in a tree of tests, or tests
// start it and nothing else does, and no unknown script starts it.
func (graph *sourceGraph) isolate(scopes map[string]sourceScope, names []string) {
	serves := map[string]string{}
	for target, why := range graph.tests {
		serves[target] = why
	}
	for _, name := range names {
		if scopes[name].kind == "" && testPlace(name) {
			serves[name] = name + ": stands in a tree of tests"
		}
	}
	nodes := slices.Sorted(maps.Keys(graph.in))
	for changed := true; changed; {
		changed = false
		for _, name := range nodes {
			if serves[name] != "" || scopes[name].kind != "" {
				continue
			}
			why := ""
			for _, edge := range graph.in[name] {
				if serves[edge.from] == "" {
					why = ""
					break
				}
				if !edge.possible && why == "" {
					why = edge.evidence.String()
				}
			}
			if why != "" {
				serves[name], changed = why, true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, name := range nodes {
			if serves[name] == "" || graph.tests[name] != "" {
				continue
			}
			for _, edge := range graph.in[name] {
				if file := graph.files[edge.from]; edge.starts && file != nil && file.exclusion == "" && serves[edge.from] == "" && file.language != "document" {
					delete(serves, name)
					changed = true
					break
				}
			}
		}
	}
	for name, why := range serves {
		scopes[name] = sourceScope{testScope, []string{why}}
	}
}

// supportedStart says why a source is a supported path itself: a document that gives commands, or a
// file of a build, an image or a deployment, wherever it stands.
func supportedStart(file *sourceFile) string {
	if file.exclusion != "" || testPlace(file.name) {
		return ""
	}
	if file.language == "document" {
		if recordOfPast(file.name) {
			return ""
		}
		return "a document that people follow"
	}
	base := path.Base(file.name)
	switch {
	case strings.HasPrefix(file.name, ".github/workflows/"), strings.HasPrefix(file.name, ".github/actions/"):
		return "a workflow"
	case strings.HasPrefix(base, "Dockerfile"), strings.HasSuffix(base, ".Dockerfile"):
		return "an image"
	case deploymentManifest.MatchString(base), strings.HasSuffix(base, ".yaml") && clusterManifest.MatchString(file.text), strings.HasSuffix(base, ".yml") && clusterManifest.MatchString(file.text):
		return "a deployment manifest"
	}
	for _, segment := range strings.Split(path.Dir(file.name), "/") {
		if segment == "deploy" || segment == "infra" || segment == "docker" {
			return "a file of the deployment in " + segment
		}
	}
	return ""
}

var (
	deploymentManifest = regexp.MustCompile(`^Pulumi.*\.yaml$|compose[^/]*\.ya?ml$|\.(service|timer|socket)$`)
	clusterManifest    = regexp.MustCompile(`(?m)^apiVersion:`)
)

// recordOfPast reports a document that tells what was done, or how to test, and gives no command that
// an operator runs today.
func recordOfPast(name string) bool {
	for _, directory := range []string{"docs/plans/", "docs/solutions/", "docs/superpowers/", "docs/testing/"} {
		if strings.HasPrefix(name, directory) {
			return true
		}
	}
	return name == "docs/testing.md" || path.Base(name) == "CHANGELOG.md" || strings.Contains(name, "/.changes/") || strings.HasPrefix(name, ".changes/")
}

// testPlace reports a source that stands with tests: in a directory that holds nothing else, or in a
// file that only a test runner reads.
func testPlace(name string) bool {
	for _, segment := range strings.Split(path.Dir(name), "/") {
		switch segment {
		case "e2e", "test", "tests", "testdata", "loadtest", "fixtures", "__tests__", "__fixtures__", "test-fixtures":
			return true
		}
		if strings.HasSuffix(segment, "test") {
			return true
		}
	}
	return testFile.MatchString(path.Base(name))
}

var testFile = regexp.MustCompile(`_test\.(go|sh|py)$|\.(test|e2e)\.([cm]?[jt]sx?|sh)$`)

// read records what a source names.
func (graph *sourceGraph) read(file *sourceFile) {
	if file.target != "" && file.target != file.name {
		graph.add(sourceEdge{from: file.name, to: file.target, evidence: sourceEvidence{source: file.name, does: "links to", word: file.target, line: 1}, starts: true})
	}
	switch file.language {
	case "build":
		graph.build(file)
		return
	case "sql", "binary":
		return
	case "document":
		if recordOfPast(file.name) {
			return
		}
		for index, line := range strings.Split(file.text, "\n") {
			for _, code := range documentCode.FindAllString(line, -1) {
				words := strings.Fields(strings.Trim(code, "`"))
				for _, word := range words {
					graph.mention(file.name, file.name, strings.Trim(word, `"'(),;`), index+1, len(words) > 1)
				}
			}
		}
		for _, block := range documentBlocks(file.text) {
			for index, line := range strings.Split(block.text, "\n") {
				command, _, _ := strings.Cut(line, " # ")
				for _, word := range strings.Fields(command) {
					graph.mention(file.name, file.name, strings.Trim(word, `"'(),;`), block.line+index, !strings.HasPrefix(strings.TrimSpace(line), "#"))
				}
			}
		}
		return
	}
	if (file.language == "unknown" || file.language == "yaml") && supportedStart(file) == "" || path.Base(file.name) == "package.json" {
		return
	}
	if file.language == "go" {
		graph.embeds(file)
	}
	if len(file.texts) == 0 {
		for index, line := range strings.Split(file.text, "\n") {
			graph.words(file.name, line, index+1)
		}
		return
	}
	scripted := file.language == "shell" || file.language == "yaml"
	given := map[string]bool{}
	if scripted {
		given = file.given()
	}
	for index, text := range file.texts {
		held := !scripted || given[text.place()] || file.language == "yaml" && index == len(file.texts)-1
		for _, spelled := range graph.spelled(text) {
			if !held {
				spelled = openLast.ReplaceAllString(spelled, " ")
			}
			graph.words(file.name, spelled, text.line)
		}
	}
	for index, part := range file.tokens {
		if file.language == "python" && (part.value == "import" || index > 0 && file.tokens[index-1].value == "from") && !part.string {
			graph.module(file.name, file.tokens[index:], part.line)
		}
	}
}

// spelledPaths is the number of paths beyond which a word counts as the pattern that it writes.
const spelledPaths = 8

// spelled lists the paths that a word of a script can be, by the constants that the script joins.
func (graph *sourceGraph) spelled(text sourceText) []string {
	if len(text.holes) == 0 || text.holes[0].script == nil || !strings.Contains(text.text, "/") || strings.ContainsAny(text.text, " \t\n") {
		return []string{text.text}
	}
	names := graph.origins.spell(text, 0)
	if slices.Contains(names, "*") || len(names) > spelledPaths {
		return []string{text.text}
	}
	for index := range names {
		names[index] = strings.ReplaceAll(names[index], "*", string(hole))
	}
	return names
}

// openLast is a path whose last part a script computes whole.
var openLast = regexp.MustCompile(`[^\s"'` + "`" + `]*/\x00(?:[\s"'` + "`" + `;)]|$)`)

// given finds the texts of a script that a command gets, itself or by a variable, where the command
// can start what they name. A path whose last part the script computes is a directory elsewhere.
func (f *sourceFile) given() map[string]bool {
	found, names := map[string]bool{}, []string{}
	hand := func(word sourceText) {
		if place := word.place(); !found[place] {
			found[place] = true
			for _, computed := range word.holes {
				names = append(names, computed.name)
			}
		}
	}
	for _, script := range f.scripts {
		for _, call := range script.calls {
			name := call.name()
			if quietCommands[name] || plainCommands[name] || readOnlyCommands[name] {
				continue
			}
			runs := name == "eval" || name == "ssh" || slices.ContainsFunc(call.words, func(word sourceText) bool { return word.text == "-c" || word.text == "-lc" })
			for _, word := range call.words {
				if runs || !strings.ContainsAny(word.text, " \t\n") {
					hand(word)
				}
			}
			if call.input != nil && call.input.text != nil {
				hand(*call.input.text)
			}
		}
	}
	for index := 0; index < len(names); index++ {
		for _, script := range f.scripts {
			for _, binding := range script.values[names[index]] {
				if !strings.ContainsAny(binding.text.text, " \t\n") {
					hand(binding.text)
				}
			}
		}
	}
	return found
}

func (graph *sourceGraph) words(from, text string, line int) {
	for operand := range assignedParts(text) {
		for _, word := range strings.FieldsFunc(operand, func(char rune) bool {
			return !unicode.IsLetter(char) && !unicode.IsDigit(char) && !strings.ContainsRune("._-/@:*\x00", char)
		}) {
			graph.mention(from, from, word, line, true)
		}
	}
}

// module follows a Python import to a file beside the importer.
func (graph *sourceGraph) module(from string, tokens []sourceToken, line int) {
	for _, part := range tokens {
		if part.value == "\n" || part.string {
			return
		}
		if name := path.Join(path.Dir(from), strings.ReplaceAll(part.value, ".", "/")+".py"); graph.files[name] != nil {
			graph.name(sourceEdge{from: from, to: name, evidence: sourceEvidence{from, "imports", name, line}, starts: true})
		}
	}
}

func assignedParts(value string) iter.Seq[string] {
	return func(yield func(string) bool) {
		if !yield(value) {
			return
		}
		for {
			name, operand, found := strings.Cut(value, "=")
			if !found || strings.ContainsAny(name, " \t\n") || !yield(operand) {
				return
			}
			value = operand
		}
	}
}

var documentCode = regexp.MustCompile("`[^`]+`")

// mention records each source that a word can name: a path from the root or from the source's own
// directory, the end of a path, or a build label. A word of a command starts what it names.
func (graph *sourceGraph) mention(from, beside, word string, line int, starts bool) {
	evidence := sourceEvidence{from, "names", word, line}
	for _, task := range graph.tasks[word] {
		graph.name(sourceEdge{from: from, to: task, evidence: evidence, possible: true, starts: starts})
	}
	word = strings.TrimRight(word, ":")
	if strings.HasPrefix(word, "//") || strings.HasPrefix(word, ":") {
		graph.label(from, word, evidence)
		return
	}
	if strings.IndexByte(word, hole) >= 0 {
		graph.pattern(from, word, evidence, starts)
		return
	}
	word = strings.TrimPrefix(word, "./")
	if word == "" || !strings.ContainsAny(word, "./") {
		return
	}
	for _, name := range []string{word, word + ".ts", word + ".tsx", word + ".js", word + "/index.ts"} {
		if name != word && !strings.Contains(word, "/") && path.Dir(beside) == "." {
			break
		}
		if graph.path(from, beside, name, evidence, starts) {
			return
		}
	}
}

func (graph *sourceGraph) path(from, beside, word string, evidence sourceEvidence, starts bool) bool {
	base := path.Base(word)
	if len(graph.bases[base]) == 0 || !strings.Contains(base, ".") && !strings.Contains(word, "/") {
		return false
	}
	runs := starts || !strings.HasSuffix(word, ".go")
	for _, candidate := range []string{path.Clean(word), path.Join(path.Dir(beside), word)} {
		if file := graph.files[candidate]; file != nil && file.exclusion == "" {
			if runs {
				graph.name(sourceEdge{from: from, to: candidate, evidence: evidence, starts: starts})
			}
			return true
		}
	}
	for strings.HasPrefix(word, "../") {
		word = strings.TrimPrefix(word, "../")
	}
	word = strings.TrimPrefix(word, "/")
	found := false
	for _, candidate := range graph.bases[base] {
		if strings.HasSuffix(candidate, "/"+word) {
			found = true
			if runs {
				graph.name(sourceEdge{from: from, to: candidate, evidence: evidence, possible: true, starts: starts})
			}
		}
	}
	return found
}

// pattern follows a path that the source computes in part. A path of which only the end is known names
// each file that ends so, and one of which nothing is known names none.
func (graph *sourceGraph) pattern(from, word string, evidence sourceEvidence, starts bool) {
	last := word[strings.LastIndexByte(word, hole)+1:]
	if strings.HasPrefix(last, "/") && len(last) > 1 {
		graph.path(from, from, last, evidence, starts)
		return
	}
	if !strings.Contains(strings.Trim(word, string(hole)+"/"), "/") {
		return
	}
	glob := strings.TrimLeft(strings.ReplaceAll(word, string(hole), "*"), "*/")
	names, known := graph.globs[glob]
	if !known {
		part := slices.MaxFunc(strings.Split(glob, "*"), func(a, b string) int { return len(a) - len(b) })
		for name, file := range graph.files {
			if file.exclusion == "" && strings.Contains(name, part) && (matchesGlob(glob, name) || matchesGlob("*/"+glob, name)) {
				names = append(names, name)
			}
		}
		graph.globs[glob] = names
	}
	for _, name := range names {
		graph.name(sourceEdge{from: from, to: name, evidence: evidence, possible: true, starts: starts})
	}
}

func (graph *sourceGraph) name(edge sourceEdge) {
	if edge.from != edge.to {
		graph.add(edge)
	}
}

func (graph *sourceGraph) label(from, label string, evidence sourceEvidence) {
	directory := path.Dir(strings.SplitN(from, "#", 2)[0])
	if strings.HasPrefix(from, "//") {
		directory, _, _ = strings.Cut(strings.TrimPrefix(from, "//"), ":")
	}
	if directory == "." {
		directory = ""
	}
	if strings.HasPrefix(label, ":") {
		label = "//" + directory + label
	} else if _, _, named := strings.Cut(strings.TrimPrefix(label, "//"), ":"); !named {
		label += ":" + path.Base(label)
	}
	graph.add(sourceEdge{from: from, to: label, evidence: evidence})
}

func (graph *sourceGraph) embeds(file *sourceFile) {
	for index, line := range strings.Split(file.text, "\n") {
		directive, ok := strings.CutPrefix(strings.TrimSpace(line), "//go:embed ")
		if !ok {
			continue
		}
		for _, pattern := range strings.Fields(directive) {
			pattern = path.Join(path.Dir(file.name), strings.TrimPrefix(strings.Trim(pattern, "\"`"), "all:"))
			for name := range graph.files {
				if matchesGlob(pattern, name) || strings.HasPrefix(name, pattern+"/") {
					graph.add(sourceEdge{from: file.name, to: name, evidence: sourceEvidence{file.name, "embeds", name, index + 1}, starts: true})
				}
			}
		}
	}
}

// build records the sources of each target. Only a native test rule shows that a target is a test:
// a loaded rule can do anything with its inputs.
func (graph *sourceGraph) build(file *sourceFile) {
	directory := path.Dir(file.name)
	if directory == "." {
		directory = ""
	}
	tokens := programTexts(file.text, 1, true).tokens
	loaded := map[string]bool{}
	for i := 0; i < len(tokens); {
		if i+1 >= len(tokens) || tokens[i].value == "\n" || tokens[i+1].value != "(" {
			i++
			continue
		}
		rule, start := tokens[i], i+2
		for depth, j := 1, start; ; j++ {
			if j == len(tokens) {
				return
			}
			if tokens[j].value == "(" {
				depth++
			} else if tokens[j].value == ")" {
				depth--
			}
			if depth == 0 {
				i = j + 1
				break
			}
		}
		body := tokens[start : i-1]
		if rule.value == "load" {
			for _, part := range body {
				loaded[part.value] = true
			}
			continue
		}
		attributes, finite := targetAttributes(body)
		native := !loaded[rule.value] && nativeTests[rule.value]
		target := fmt.Sprintf("%s:%d", file.name, rule.line)
		if name := targetName(body); name != "" {
			target = "//" + directory + ":" + name
		}
		if loaded[rule.value] && strings.HasSuffix(rule.value, "_test") {
			graph.tests[target] = fmt.Sprintf("%s:%d: %s %s", file.name, rule.line, rule.value, target)
		}
		if !finite || len(attributes["name"]) != 1 || loaded[rule.value] {
			for _, part := range body {
				if part.string {
					graph.input(target, directory, part.value, sourceEvidence{file.name, "gives " + rule.value, part.value, part.line})
				}
			}
			continue
		}
		evidence := rule.value + " " + target
		if native {
			graph.tests[target] = fmt.Sprintf("%s:%d: %s", file.name, rule.line, evidence)
		}
		for _, attribute := range slices.Sorted(maps.Keys(attributes)) {
			if attribute != "name" {
				for _, value := range attributes[attribute] {
					graph.scripts[path.Join(directory, value)] = graph.scripts[path.Join(directory, value)] || native && attribute == "srcs"
					graph.input(target, directory, value, sourceEvidence{file.name, evidence + " reads", value, rule.line})
				}
			}
		}
	}
}

var nativeTests = map[string]bool{"sh_test": true, "py_test": true, "go_test": true}

func (graph *sourceGraph) input(from, directory, value string, evidence sourceEvidence) {
	if strings.HasPrefix(value, "//") || strings.HasPrefix(value, ":") {
		graph.label(from, value, evidence)
	} else if name := path.Join(directory, value); graph.files[name] != nil {
		graph.add(sourceEdge{from: from, to: name, evidence: evidence})
	}
}

// targetName reads the name of a target, also where the other attributes are not finite.
func targetName(tokens []sourceToken) string {
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i].value == "name" && !tokens[i].string && tokens[i+1].value == "=" && tokens[i+2].string {
			return tokens[i+2].value
		}
	}
	return ""
}

func targetAttributes(tokens []sourceToken) (map[string][]string, bool) {
	attributes := map[string][]string{}
	for i := 0; i < len(tokens); {
		if tokens[i].value == "\n" || tokens[i].value == "," {
			i++
			continue
		}
		if i+2 >= len(tokens) || tokens[i].string || tokens[i+1].value != "=" {
			return nil, false
		}
		key := tokens[i].value
		if _, exists := attributes[key]; exists {
			return nil, false
		}
		i += 2
		values := []string{}
		if tokens[i].string {
			values = append(values, tokens[i].value)
			i++
		} else if tokens[i].value == "[" {
			i++
			for i < len(tokens) && tokens[i].value != "]" {
				if tokens[i].string {
					values = append(values, tokens[i].value)
				} else if tokens[i].value != "," && tokens[i].value != "\n" {
					return nil, false
				}
				i++
			}
			if i == len(tokens) {
				return nil, false
			}
			i++
		} else if tokens[i].value == "True" || tokens[i].value == "False" {
			i++
		} else {
			return nil, false
		}
		attributes[key] = values
		if i < len(tokens) && tokens[i].value != "," && tokens[i].value != "\n" {
			return nil, false
		}
	}
	return attributes, true
}
