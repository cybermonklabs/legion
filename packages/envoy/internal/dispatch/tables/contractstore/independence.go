package contractstore

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

type sourceEdge struct {
	from, to         string
	possible, starts bool
}

type sourceGraph struct {
	files   map[string]*sourceFile
	bases   map[string][]string
	out, in map[string][]sourceEdge
	tests   map[string]bool
	scripts map[string]bool
	tasks   map[string][]string
	globs   []sourceEdge
	origins *origins
}

func newSourceGraph(files map[string]*sourceFile) *sourceGraph {
	graph := &sourceGraph{
		files: files, bases: map[string][]string{}, out: map[string][]sourceEdge{}, in: map[string][]sourceEdge{}, tests: map[string]bool{}, scripts: map[string]bool{}, tasks: map[string][]string{},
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
				graph.mention(name+"#"+task, name, strings.Trim(word, `"'();`), true)
			}
		}
	}
	for _, name := range names {
		if file := files[name]; file.exclusion == "" {
			graph.read(file)
		}
	}
	graph.match(names)
	return graph
}

func (graph *sourceGraph) independent() map[string]bool {
	names := slices.Sorted(maps.Keys(graph.files))
	return graph.isolate(graph.reach(names), names)
}

func (graph *sourceGraph) add(edge sourceEdge) {
	graph.out[edge.from] = append(graph.out[edge.from], edge)
	graph.in[edge.to] = append(graph.in[edge.to], edge)
}

func (graph *sourceGraph) reach(names []string) map[string]bool {
	operational := map[string]bool{}
	var pending []string
	for _, name := range names {
		if supported(graph.files[name]) && !graph.runsTests(name) {
			operational[name] = true
			pending = append(pending, name)
		}
	}
	for len(pending) != 0 {
		name := pending[0]
		pending = pending[1:]
		for _, edge := range graph.out[name] {
			if !operational[edge.to] && !graph.tests[edge.to] && !graph.mentions(edge) {
				operational[edge.to] = true
				pending = append(pending, edge.to)
			}
		}
	}
	return operational
}

func (graph *sourceGraph) mentions(edge sourceEdge) bool {
	file := graph.files[edge.from]
	return file != nil && file.language == "document" && (!edge.starts || testPlace(edge.from))
}

func (graph *sourceGraph) runsTests(name string) bool {
	return graph.scripts[name] && !slices.ContainsFunc(graph.in[name], func(edge sourceEdge) bool { return !graph.tests[edge.from] })
}

func (graph *sourceGraph) isolate(operational map[string]bool, names []string) map[string]bool {
	serves := maps.Clone(graph.tests)
	for _, name := range names {
		if evaluations[name] != "" || !operational[name] && testPlace(name) {
			serves[name] = true
		}
	}
	nodes := slices.Sorted(maps.Keys(graph.in))
	for changed := true; changed; {
		changed = false
		for _, name := range nodes {
			if serves[name] || operational[name] {
				continue
			}
			users := graph.in[name]
			if slices.ContainsFunc(users, func(edge sourceEdge) bool { return !edge.possible }) && !slices.ContainsFunc(users, func(edge sourceEdge) bool { return !serves[edge.from] }) {
				serves[name], changed = true, true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, name := range nodes {
			if !serves[name] || graph.tests[name] || evaluations[name] != "" {
				continue
			}
			for _, edge := range graph.in[name] {
				if file := graph.files[edge.from]; edge.starts && file != nil && file.exclusion == "" && !serves[edge.from] && file.language != "document" {
					delete(serves, name)
					changed = true
					break
				}
			}
		}
	}
	return serves
}

func supported(file *sourceFile) bool {
	if file.exclusion != "" || testPlace(file.name) {
		return false
	}
	if file.language == "document" {
		return true
	}
	base := path.Base(file.name)
	switch {
	case strings.HasPrefix(file.name, ".github/workflows/"), strings.HasPrefix(file.name, ".github/actions/"),
		strings.HasPrefix(base, "Dockerfile"), strings.HasSuffix(base, ".Dockerfile"),
		deploymentManifest.MatchString(base), (strings.HasSuffix(base, ".yaml") || strings.HasSuffix(base, ".yml")) && clusterManifest.MatchString(file.text):
		return true
	}
	return slices.ContainsFunc(strings.Split(path.Dir(file.name), "/"), func(segment string) bool {
		return segment == "deploy" || segment == "infra" || segment == "docker"
	})
}

var (
	deploymentManifest = regexp.MustCompile(`^Pulumi.*\.yaml$|compose[^/]*\.ya?ml$|\.(service|timer|socket)$`)
	clusterManifest    = regexp.MustCompile(`(?m)^apiVersion:`)
)

var pageOfPast = regexp.MustCompile(`^docs/(?:(?:plans|solutions|superpowers|testing)/.+|testing)\.mdx?$|(?:^|/)(?:CHANGELOG\.md|\.changes/.+\.(?:md|yaml))$`)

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

func (graph *sourceGraph) read(file *sourceFile) {
	if file.target != "" && file.target != file.name {
		graph.add(sourceEdge{from: file.name, to: file.target, starts: true})
	}
	switch file.language {
	case "build":
		graph.build(file)
		return
	case "sql", "binary":
		return
	case "document":
		for line := range strings.SplitSeq(file.text, "\n") {
			for _, code := range documentCode.FindAllString(line, -1) {
				words := strings.Fields(strings.Trim(code, "`"))
				for _, word := range words {
					graph.mention(file.name, file.name, strings.Trim(word, `"'(),;`), len(words) > 1)
				}
			}
		}
		for _, block := range documentBlocks(file.text) {
			for line := range strings.SplitSeq(block.text, "\n") {
				command, _, _ := strings.Cut(line, " # ")
				for _, word := range strings.Fields(command) {
					graph.mention(file.name, file.name, strings.Trim(word, `"'(),;`), !strings.HasPrefix(strings.TrimSpace(line), "#"))
				}
			}
		}
		return
	}
	if (file.language == "unknown" || file.language == "yaml") && !supported(file) || path.Base(file.name) == "package.json" {
		return
	}
	if file.language == "go" {
		graph.embeds(file)
	}
	if len(file.texts) == 0 {
		graph.words(file.name, file.text)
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
			graph.words(file.name, spelled)
		}
	}
	for index, part := range file.tokens {
		if file.language == "python" && (part.value == "import" || index > 0 && file.tokens[index-1].value == "from") && !part.string {
			graph.module(file.name, file.tokens[index:])
		}
	}
}

const spelledPaths = 8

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

var openLast = regexp.MustCompile(`[^\s"'` + "`" + `]*/\x00(?:[\s"'` + "`" + `;)]|$)`)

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

func (graph *sourceGraph) words(from, text string) {
	for word := range strings.FieldsFuncSeq(text, func(char rune) bool {
		return !unicode.IsLetter(char) && !unicode.IsDigit(char) && !strings.ContainsRune("._-/@:*\x00", char)
	}) {
		graph.mention(from, from, word, true)
	}
}

func (graph *sourceGraph) module(from string, tokens []sourceToken) {
	for _, part := range tokens {
		if part.value == "\n" || part.string {
			return
		}
		if name := path.Join(path.Dir(from), strings.ReplaceAll(part.value, ".", "/")+".py"); graph.files[name] != nil {
			graph.name(sourceEdge{from: from, to: name, starts: true})
		}
	}
}

var documentCode = regexp.MustCompile("`[^`]+`")

func (graph *sourceGraph) mention(from, beside, word string, starts bool) {
	for _, task := range graph.tasks[word] {
		graph.name(sourceEdge{from: from, to: task, possible: true, starts: starts})
	}
	word = strings.TrimRight(word, ":")
	if strings.HasPrefix(word, "//") || strings.HasPrefix(word, ":") {
		graph.label(from, word)
		return
	}
	if strings.IndexByte(word, hole) >= 0 {
		graph.pattern(from, word, starts)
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
		if graph.path(from, beside, name, starts) {
			return
		}
	}
}

func (graph *sourceGraph) path(from, beside, word string, starts bool) bool {
	base := path.Base(word)
	if len(graph.bases[base]) == 0 || !strings.Contains(base, ".") && !strings.Contains(word, "/") {
		return false
	}
	runs := starts || !strings.HasSuffix(word, ".go")
	for _, candidate := range []string{path.Clean(word), path.Join(path.Dir(beside), word)} {
		if file := graph.files[candidate]; file != nil && file.exclusion == "" {
			if runs {
				graph.name(sourceEdge{from: from, to: candidate, starts: starts})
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
				graph.name(sourceEdge{from: from, to: candidate, possible: true, starts: starts})
			}
		}
	}
	return found
}

func (graph *sourceGraph) pattern(from, word string, starts bool) {
	last := word[strings.LastIndexByte(word, hole)+1:]
	if strings.HasPrefix(last, "/") && len(last) > 1 {
		graph.path(from, from, last, starts)
		return
	}
	if !strings.Contains(strings.Trim(word, string(hole)+"/"), "/") {
		return
	}
	glob := strings.TrimLeft(strings.ReplaceAll(word, string(hole), "*"), "*/")
	graph.globs = append(graph.globs, sourceEdge{from: from, to: glob, possible: true, starts: starts})
}

func (graph *sourceGraph) match(names []string) {
	names = slices.DeleteFunc(names, func(name string) bool { return graph.files[name].exclusion != "" })
	found := map[string][]string{}
	for _, edge := range graph.globs {
		found[edge.to] = nil
	}
	globs := slices.Sorted(maps.Keys(found))
	matched := make([][]string, len(globs))
	inParallel(len(globs), func(index int) {
		glob := globs[index]
		part := slices.MaxFunc(strings.Split(glob, "*"), func(a, b string) int { return len(a) - len(b) })
		for _, name := range names {
			if strings.Contains(name, part) && (matchesGlob(glob, name) || matchesGlob("*/"+glob, name)) {
				matched[index] = append(matched[index], name)
			}
		}
	})
	for index, glob := range globs {
		found[glob] = matched[index]
	}
	for _, edge := range graph.globs {
		for _, name := range found[edge.to] {
			edge.to = name
			graph.name(edge)
		}
	}
}

func (graph *sourceGraph) name(edge sourceEdge) {
	if edge.from != edge.to {
		graph.add(edge)
	}
}

func (graph *sourceGraph) label(from, label string) {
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
	graph.add(sourceEdge{from: from, to: label})
}

func (graph *sourceGraph) embeds(file *sourceFile) {
	for _, patterns := range embeds(file) {
		for name := range graph.files {
			if embedsFile(patterns, name) {
				graph.add(sourceEdge{from: file.name, to: name, starts: true})
			}
		}
	}
}

func embeds(file *sourceFile) [][]string {
	var directives [][]string
	for line := range strings.SplitSeq(file.text, "\n") {
		directive, ok := strings.CutPrefix(strings.TrimSpace(line), "//go:embed ")
		if !ok {
			continue
		}
		patterns := strings.Fields(directive)
		for index, pattern := range patterns {
			patterns[index] = path.Join(path.Dir(file.name), strings.TrimPrefix(strings.Trim(pattern, "\"`"), "all:"))
		}
		directives = append(directives, patterns)
	}
	return directives
}

func embedsFile(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		return matchesGlob(pattern, name) || strings.HasPrefix(name, pattern+"/")
	})
}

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
			graph.tests[target] = true
		}
		if !finite || len(attributes["name"]) != 1 || loaded[rule.value] {
			for _, part := range body {
				if part.string {
					graph.input(target, directory, part.value)
				}
			}
			continue
		}
		if native {
			graph.tests[target] = true
		}
		for _, attribute := range slices.Sorted(maps.Keys(attributes)) {
			if attribute != "name" {
				for _, value := range attributes[attribute] {
					graph.scripts[path.Join(directory, value)] = graph.scripts[path.Join(directory, value)] || native && attribute == "srcs"
					graph.input(target, directory, value)
				}
			}
		}
	}
}

var nativeTests = map[string]bool{"sh_test": true, "py_test": true, "go_test": true}

func (graph *sourceGraph) input(from, directory, value string) {
	if strings.HasPrefix(value, "//") || strings.HasPrefix(value, ":") {
		graph.label(from, value)
	} else if name := path.Join(directory, value); graph.files[name] != nil {
		graph.add(sourceEdge{from: from, to: name})
	}
}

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
