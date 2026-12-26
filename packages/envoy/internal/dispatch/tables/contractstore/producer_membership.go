package contractstore

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

type producerScope struct {
	kind     string
	evidence []string
}

type producerCaller struct {
	source, evidence string
}

type producerGraph struct {
	files   map[string]*producerFile
	callers map[string][]producerCaller
	roots   map[string]producerScope
	gaps    []string
}

func producerMembership(files map[string]*producerFile, sites []ProducerSite, diagnostics []string) (map[string]producerScope, []string) {
	graph := producerGraph{files: files, callers: map[string][]producerCaller{}, roots: map[string]producerScope{}}
	graph.gaps = append(graph.gaps, diagnostics...)
	for _, site := range sites {
		if site.Kind == "parse-error" && files[site.Source].exclusion == "" {
			graph.gaps = append(graph.gaps, fmt.Sprintf("%s:%d: %s", site.Source, site.Line, strings.Join(site.Unknown, "; ")))
		}
	}
	names := slices.Sorted(maps.Keys(files))
	for _, name := range names {
		file := files[name]
		if file.target != "" && file.target != name {
			if files[file.target] == nil {
				graph.gaps = append(graph.gaps, fmt.Sprintf("%s: resolved canonical producer source %s is missing", name, file.target))
			} else {
				graph.callers[file.target] = append(graph.callers[file.target], producerCaller{source: name, evidence: file.linkEvidence})
			}
		}
	}
	for _, name := range names {
		file := files[name]
		if file.exclusion != "" {
			continue
		}
		if file.language == "build" {
			graph.build(file)
		}
	}
	for _, name := range names {
		file := files[name]
		if file.exclusion != "" || file.language == "build" || file.language == "sql" {
			continue
		}
		if file.language == "shell" {
			graph.shell(file)
			continue
		}
		if file.language == "python" {
			if !producerLiteralPrint(file.tokens) {
				graph.gaps = append(graph.gaps, name+": Python imports, callbacks and process arguments need a complete caller summary")
			}
		} else if file.language == "go" {
			graph.gaps = append(graph.gaps, name+": Go-to-producer build and runtime edges need an independent caller summary")
		} else {
			graph.gaps = append(graph.gaps, name+": unsupported caller language or metadata cannot prove producer isolation")
		}
		tokens := file.tokens
		if file.language == "go" {
			tokens, _ = producerTokens(file.text)
		}
		for _, token := range tokens {
			if token.literal || strings.Contains(token.value, "/") || strings.Contains(token.value, ".") {
				graph.reference(file.name, token.value, fmt.Sprintf("%s:%d: source reference to %q", file.name, token.line, token.value))
			}
		}
	}
	scopes := maps.Clone(graph.roots)
	dependents := map[string][]string{}
	var queue []string
	for target, callers := range graph.callers {
		for _, caller := range callers {
			dependents[caller.source] = append(dependents[caller.source], target)
		}
	}
	all := map[string]bool{}
	for _, name := range names {
		all[name] = true
	}
	for target, callers := range graph.callers {
		all[target] = true
		for _, caller := range callers {
			all[caller.source] = true
		}
	}
	for name := range all {
		if _, ok := scopes[name]; ok {
			queue = append(queue, name)
		} else if len(graph.callers[name]) == 0 {
			scopes[name] = producerScope{kind: "unknown", evidence: []string{name + ": no caller or operational boundary evidence; discovery is not membership"}}
			queue = append(queue, name)
		}
	}
	for offset := 0; offset < len(queue); offset++ {
		caller := queue[offset]
		for _, target := range dependents[caller] {
			current, incoming := scopes[target], scopes[caller]
			kind := incoming.kind
			if current.kind == "operational" || current.kind == "unknown" && kind == "test-only" {
				continue
			}
			if kind == "test-only" {
				for _, parent := range graph.callers[target] {
					if scopes[parent.source].kind != "test-only" {
						kind = ""
						break
					}
				}
			}
			if kind != "" && kind != current.kind {
				scopes[target] = producerScope{kind: kind, evidence: []string{target + ": caller boundary reached through " + caller}}
				queue = append(queue, target)
			}
		}
	}
	for name := range all {
		scope := scopes[name]
		if scope.kind == "" {
			scope = producerScope{kind: "unknown", evidence: []string{name + ": caller cycle has no established boundary"}}
		}
		for _, caller := range graph.callers[name] {
			scope.evidence = append(scope.evidence, caller.evidence)
		}
		if scope.kind == "test-only" && len(graph.gaps) != 0 {
			scope.kind = "unknown"
			scope.evidence = append(scope.evidence, "test isolation requires complete caller evidence; see MembershipUnknown: "+graph.gaps[0])
		}
		if scope.kind == "test-only" {
			visited := map[string]bool{}
			ancestors := []string{name}
			for offset := 0; offset < len(ancestors); offset++ {
				ancestor := ancestors[offset]
				if visited[ancestor] {
					continue
				}
				visited[ancestor] = true
				scope.evidence = append(scope.evidence, graph.roots[ancestor].evidence...)
				for _, caller := range graph.callers[ancestor] {
					scope.evidence = append(scope.evidence, caller.evidence)
					ancestors = append(ancestors, caller.source)
				}
			}
		}
		scopes[name] = scope
	}
	return scopes, graph.gaps
}

func (graph *producerGraph) reference(from, value, evidence string) bool {
	if strings.HasPrefix(value, "@") {
		return false
	}
	if strings.HasPrefix(value, "//") {
		label := strings.TrimPrefix(value, "//")
		if _, _, ok := strings.Cut(label, ":"); !ok {
			label += ":" + path.Base(label)
		}
		graph.callers["//"+label] = append(graph.callers["//"+label], producerCaller{source: from, evidence: evidence})
		return true
	}
	if strings.HasPrefix(value, ":") {
		target := "//" + strings.TrimPrefix(path.Dir(strings.TrimPrefix(from, "//")), ".") + value
		graph.callers[target] = append(graph.callers[target], producerCaller{source: from, evidence: evidence})
		return true
	}
	found := false
	for _, candidate := range []string{path.Clean(value), path.Join(path.Dir(from), value)} {
		if candidate == from || graph.files[candidate] == nil {
			continue
		}
		graph.callers[candidate] = append(graph.callers[candidate], producerCaller{source: from, evidence: evidence})
		found = true
	}
	return found
}

func (graph *producerGraph) shell(file *producerFile) {
	for _, line := range file.shell.unsupported {
		graph.gaps = append(graph.gaps, fmt.Sprintf("%s:%d: shell assignments, expansion, redirection and control flow need resolved caller provenance", file.name, line))
	}
	for _, words := range file.shell.commands {
		executable := words[0]
		target, sourced := executable, false
		switch executable.value {
		case "psql", "pg_dump", "pg_dumpall", "echo", "printf", "true", "false", ":":
			continue
		case ".", "source", "sh", "bash", "dash", "python", "python3":
			if len(words) == 1 {
				graph.gaps = append(graph.gaps, fmt.Sprintf("%s:%d: missing source or interpreter input", file.name, executable.line))
				continue
			}
			target, sourced = words[1], executable.value == "." || executable.value == "source"
		}
		evidence := fmt.Sprintf("%s:%d: command %q with input %q", file.name, executable.line, executable.value, target.value)
		resolved := !target.dynamic && graph.reference(file.name, target.value, evidence)
		if !resolved || !sourced {
			graph.gaps = append(graph.gaps, evidence+": unresolved caller semantics")
		}
	}
	for _, word := range file.shell.words {
		for operand := range producerShellOperands(word.value) {
			if word.literal || strings.ContainsAny(operand, "/.") {
				graph.reference(file.name, operand, fmt.Sprintf("%s:%d: source reference to %q", file.name, word.line, operand))
			}
		}
	}
}

func (graph *producerGraph) build(file *producerFile) {
	tokens, failures := producerTokens(file.text)
	for _, failure := range failures {
		graph.gaps = append(graph.gaps, fmt.Sprintf("%s:%d: %s", file.name, failure.line, failure.value))
	}
	for i := 0; i < len(tokens); {
		if tokens[i].value == "\n" {
			i++
			continue
		}
		start := i
		if i+1 >= len(tokens) || tokens[i+1].value != "(" {
			graph.gaps = append(graph.gaps, fmt.Sprintf("%s:%d: build expressions need evaluated dependency evidence", file.name, tokens[i].line))
			break
		}
		depth := 1
		i += 2
		body := i
		for i < len(tokens) && depth != 0 {
			switch tokens[i].value {
			case "(":
				depth++
			case ")":
				depth--
			}
			i++
		}
		if depth != 0 {
			graph.gaps = append(graph.gaps, fmt.Sprintf("%s:%d: unterminated build rule", file.name, tokens[start].line))
			break
		}
		kind := tokens[start].value
		switch kind {
		case "sh_test", "py_test", "sh_binary", "py_binary", "filegroup", "sh_library", "py_library", "test_suite":
		default:
			graph.gaps = append(graph.gaps, fmt.Sprintf("%s:%d: build rule %q needs evaluated dependency and test-boundary evidence", file.name, tokens[start].line, kind))
			continue
		}
		attributes, ok := producerBuildAttributes(tokens[body : i-1])
		if !ok || len(attributes["name"]) != 1 {
			graph.gaps = append(graph.gaps, fmt.Sprintf("%s:%d: build rule inputs are not finite literal dependencies", file.name, tokens[start].line))
			continue
		}
		known := true
		for attribute := range attributes {
			switch attribute {
			case "name", "srcs", "src", "deps", "data", "tests", "tools", "testonly", "visibility", "tags", "size", "timeout":
			default:
				known = false
			}
		}
		if !known {
			graph.gaps = append(graph.gaps, fmt.Sprintf("%s:%d: unsupported build attributes need dependency evidence", file.name, tokens[start].line))
			continue
		}
		dir := path.Dir(file.name)
		if dir == "." {
			dir = ""
		}
		target := "//" + dir + ":" + attributes["name"][0]
		evidence := fmt.Sprintf("%s:%d: %s %s", file.name, tokens[start].line, kind, target)
		if _, exists := graph.roots[target]; exists {
			graph.gaps = append(graph.gaps, evidence+": duplicate build target name")
			continue
		}
		switch kind {
		case "sh_test", "py_test", "test_suite":
			graph.roots[target] = producerScope{kind: "test-only", evidence: []string{evidence + ": explicit native test boundary"}}
		case "sh_binary", "py_binary":
			graph.roots[target] = producerScope{kind: "operational", evidence: []string{evidence + ": non-test executable build target"}}
		}
		for _, key := range []string{"srcs", "src", "deps", "data", "tests", "tools"} {
			values := attributes[key]
			for _, value := range values {
				if strings.HasPrefix(value, ":") {
					dependency := "//" + dir + value
					graph.callers[dependency] = append(graph.callers[dependency], producerCaller{source: target, evidence: evidence + ": " + key + " " + value})
				} else if strings.HasPrefix(value, "//") {
					graph.reference(target, value, evidence+": "+key+" "+value)
				} else if name := path.Join(dir, value); graph.files[name] != nil {
					graph.callers[name] = append(graph.callers[name], producerCaller{source: target, evidence: evidence + ": " + key + " " + value})
				} else {
					graph.gaps = append(graph.gaps, evidence+": unbound dependency "+value)
				}
			}
		}
	}
}

func producerBuildAttributes(tokens []producerToken) (map[string][]string, bool) {
	attributes := map[string][]string{}
	for i := 0; i < len(tokens); {
		if tokens[i].value == "\n" || tokens[i].value == "," {
			i++
			continue
		}
		if i+2 >= len(tokens) || tokens[i].literal || tokens[i+1].value != "=" {
			return nil, false
		}
		key := tokens[i].value
		if _, exists := attributes[key]; exists {
			return nil, false
		}
		i += 2
		values := []string{}
		if tokens[i].literal {
			values = append(values, tokens[i].value)
			i++
		} else if tokens[i].value == "[" {
			i++
			for i < len(tokens) && tokens[i].value != "]" {
				if tokens[i].literal {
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

func producerLiteralPrint(tokens []producerToken) bool {
	for i := 0; i < len(tokens); {
		if tokens[i].value == "\n" {
			i++
			continue
		}
		if i+3 >= len(tokens) || tokens[i].value != "print" || tokens[i+1].value != "(" || !tokens[i+2].literal || tokens[i+3].value != ")" {
			return false
		}
		i += 4
		if i < len(tokens) && tokens[i].value != "\n" {
			return false
		}
	}
	return true
}
