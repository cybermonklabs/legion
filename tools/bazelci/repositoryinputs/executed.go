package repositoryinputs

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

type Execution struct {
	Files []string
	Data  []string
	Tools []string
}

var (
	repoPath      = regexp.MustCompile(`(?:\.github|bazel|scripts|tools|packages)/[\w./@-]*[\w-]`)
	localUses     = regexp.MustCompile(`uses:\s*['"]?\./(\.github/[\w./-]+)`)
	sibling       = regexp.MustCompile(`[\w-]+(?:\.[\w-]+)*\.(?:sh|bash|py|js|mjs|ts)`)
	siblingFile   = regexp.MustCompile(`[\w-]+(?:\.[\w-]+)*\.[A-Za-z][\w-]*`)
	variableEnd   = regexp.MustCompile(`(?:\$\{?\w+\}?|\}\}|\$\(dirname\s[^)]*\))/$`)
	climb         = regexp.MustCompile(`(?:\.\./)+[\w.@-]+(?:/[\w.@-]+)*`)
	proseKey      = regexp.MustCompile(`^(\s*)(?:-\s+)?(?:description|name):\s*(.*)$`)
	messageLine   = regexp.MustCompile(`^\s*(?:(?:\|\||&&|then|else|do)\s+)?(?:echo|printf|fail|die|error|warn|note|log)\b|::(?:error|warning|notice)`)
	inlineComment = regexp.MustCompile(`\s#\s.*$`)
	bazelRun      = regexp.MustCompile(`(?:^|[^\w/.-])(?:bazel|\$\{?BAZEL\}?)(?:\s+[^\s;|&]+)*?\s+run\s+([^;|&\n]*)`)
	bazelLabel    = regexp.MustCompile(`//(?:[\w./+~-]+(?::[\w.+~/-]+)?|:[\w.+~/-]+)`)
)

// ExecutedByCI identifies code and inputs that CI executes outside the test graph.
func ExecutedByCI(root string) (Execution, error) {
	const workflow = ".github/workflows/ci.yaml"
	if _, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(workflow))); err != nil {
		return Execution{}, fmt.Errorf("read %s: %w", workflow, err)
	}
	files, data, tools := map[string]bool{}, map[string]bool{}, map[string]bool{}
	queue := []string{workflow}
	for len(queue) > 0 {
		file := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		file = path.Clean(file)
		if files[file] {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(file))
		info, err := os.Stat(full)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return Execution{}, fmt.Errorf("stat %s: %w", file, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		text, err := os.ReadFile(full)
		if err != nil {
			return Execution{}, fmt.Errorf("read %s: %w", file, err)
		}
		files[file] = true
		here := path.Dir(file)
		ext := path.Ext(file)
		isYAML := ext == ".yaml" || ext == ".yml"
		var lines []string
		if isYAML {
			lines = yamlCode(string(text))
		} else if ext == ".py" {
			lines = pythonCode(string(text))
		} else {
			lines = shellCode(string(text))
		}
		for _, line := range lines {
			if isYAML {
				if match := localUses.FindStringSubmatch(line); match != nil {
					target := match[1]
					info, err := os.Stat(filepath.Join(root, filepath.FromSlash(target)))
					if err == nil && info.IsDir() {
						queue = append(queue, path.Join(target, "action.yml"), path.Join(target, "action.yaml"))
					} else {
						queue = append(queue, target)
					}
					continue
				}
			}
			for _, loc := range repoPath.FindAllStringIndex(line, -1) {
				// Inside `../scripts/x.sh` the tail is no path from the checkout's root; the
				// climb below names it.
				if !nameEnd(line, loc[1]) || strings.HasSuffix(line[:loc[0]], "../") {
					continue
				}
				candidate := path.Clean(line[loc[0]:loc[1]])
				if isScript(candidate) && (isYAML || strings.HasPrefix(candidate, ".github/") || strings.HasPrefix(candidate, "bazel/")) {
					queue = append(queue, candidate)
				}
				if strings.HasPrefix(candidate, ".github/") && !strings.HasPrefix(candidate, ".github/workflows/") && !isScript(candidate) && !isTest(candidate) {
					info, err := os.Stat(filepath.Join(root, filepath.FromSlash(candidate)))
					if err == nil && info.Mode().IsRegular() {
						data[candidate] = true
					} else if err != nil && !os.IsNotExist(err) {
						return Execution{}, fmt.Errorf("stat %s: %w", candidate, err)
					}
				}
			}
			for _, loc := range sibling.FindAllStringIndex(line, -1) {
				if !nameEnd(line, loc[1]) || !siblingStart(line, loc[0]) {
					continue
				}
				candidate := path.Join(here, line[loc[0]:loc[1]])
				if isScript(candidate) {
					queue = append(queue, candidate)
				}
			}
			// A file beside a script that the script names by its own directory, as `$here/x` or
			// `$(dirname ...)/x`, is data it reads (setup-bazel's sandbox-rc.sh reads sandbox.bazelrc
			// beside it). A bare name ("BUILD.bazel") may name a file anywhere, so it is not one.
			if !isYAML && strings.HasPrefix(here, ".github/") {
				for _, loc := range siblingFile.FindAllStringIndex(line, -1) {
					if !nameEnd(line, loc[1]) || loc[0] == 0 || !variableEnd.MatchString(line[:loc[0]]) {
						continue
					}
					candidate := path.Join(here, line[loc[0]:loc[1]])
					if isScript(candidate) || isTest(candidate) {
						continue
					}
					info, err := os.Stat(filepath.Join(root, filepath.FromSlash(candidate)))
					if err == nil && info.Mode().IsRegular() {
						data[candidate] = true
					} else if err != nil && !os.IsNotExist(err) {
						return Execution{}, fmt.Errorf("stat %s: %w", candidate, err)
					}
				}
			}
			// A path that climbs from a file's own directory, as
			// `$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh`, names the file it cleans to.
			for _, loc := range climb.FindAllStringIndex(line, -1) {
				if !nameEnd(line, loc[1]) || loc[0] == 0 || !variableEnd.MatchString(line[:loc[0]]) {
					continue
				}
				candidate := path.Join(here, line[loc[0]:loc[1]])
				if candidate == ".." || strings.HasPrefix(candidate, "../") || isTest(candidate) {
					continue
				}
				if isScript(candidate) {
					queue = append(queue, candidate)
					continue
				}
				if !strings.HasPrefix(candidate, ".github/") {
					continue
				}
				info, err := os.Stat(filepath.Join(root, filepath.FromSlash(candidate)))
				if err == nil && info.Mode().IsRegular() {
					data[candidate] = true
				} else if err != nil && !os.IsNotExist(err) {
					return Execution{}, fmt.Errorf("stat %s: %w", candidate, err)
				}
			}
			if ext == ".py" && strings.HasPrefix(line, "import ") {
				module := strings.SplitN(strings.TrimPrefix(line, "import "), ".", 2)[0]
				queue = append(queue, path.Join(here, module+".py"))
			}
		}
		// Continued shell commands are one command, not separate tool invocations.
		joined := strings.ReplaceAll(strings.Join(lines, "\n"), "\\\n", " ")
		for _, match := range bazelRun.FindAllStringSubmatch(joined, -1) {
			if label := bazelLabel.FindString(match[1]); label != "" {
				tools[label] = true
			}
		}
	}
	for file := range files {
		delete(data, file)
	}
	return Execution{Files: sortedKeys(files), Data: sortedKeys(data), Tools: sortedKeys(tools)}, nil
}

func sortedKeys(set map[string]bool) []string {
	result := make([]string, 0, len(set))
	for key := range set {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}

func isTest(file string) bool {
	name := path.Base(file)
	return strings.Contains(name, ".test.") || strings.HasSuffix(name, "_test.py") || strings.Contains("/"+file+"/", "/testdata/")
}

func isScript(file string) bool {
	if isTest(file) {
		return false
	}
	switch path.Ext(file) {
	case ".sh", ".bash", ".py", ".js", ".mjs", ".ts":
		return true
	}
	return false
}

func nameEnd(line string, end int) bool {
	if end == len(line) {
		return true
	}
	c := line[end]
	if c == '\'' {
		return !(strings.HasPrefix(line[end:], "'s") && (end+2 == len(line) || !isWord(line[end+2])))
	}
	return strings.ContainsRune(" \t\r\n\"`\x29];|&}>", rune(c))
}

func isWord(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func siblingStart(line string, start int) bool {
	if start == 0 {
		return true
	}
	c := line[start-1]
	return !isWord(c) && !strings.ContainsRune("/.$-", rune(c)) || variableEnd.MatchString(line[:start])
}

func yamlCode(text string) []string {
	lines := []string{}
	proseIndent := -1
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeftFunc(line, unicode.IsSpace)
		indent := len(line) - len(trimmed)
		if proseIndent >= 0 {
			if strings.TrimSpace(line) == "" || indent > proseIndent {
				continue
			}
			proseIndent = -1
		}
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if match := proseKey.FindStringSubmatch(line); match != nil {
			value := strings.TrimSpace(match[2])
			if strings.HasPrefix(value, "|") || strings.HasPrefix(value, ">") {
				proseIndent = len(match[1])
			}
			continue
		}
		lines = append(lines, inlineComment.ReplaceAllString(line, ""))
	}
	return lines
}

func shellCode(text string) []string {
	lines := []string{}
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") && !messageLine.MatchString(line) {
			lines = append(lines, inlineComment.ReplaceAllString(line, ""))
		}
	}
	return lines
}

// pythonCode lexes strings and import statements separately so prose cannot invent imports.
func pythonCode(text string) []string {
	lines := []string{}
	tokens := []string{}
	depth := 0
	flush := func() {
		lines = append(lines, pythonImports(tokens)...)
		tokens = tokens[:0]
	}
	for i := 0; i < len(text); {
		c := text[i]
		if c == '#' {
			for i < len(text) && text[i] != '\n' {
				i++
			}
			continue
		}
		if c == '\\' && i+1 < len(text) && text[i+1] == '\n' {
			i += 2
			continue
		}
		if c == '\\' && i+2 < len(text) && text[i+1] == '\r' && text[i+2] == '\n' {
			i += 3
			continue
		}
		if c == '\n' || c == ';' {
			if depth == 0 {
				flush()
			}
			i++
			continue
		}
		if c == '\'' || c == '"' {
			prefixStart := i
			for prefixStart > 0 && isWord(text[prefixStart-1]) {
				prefixStart--
			}
			prefix := strings.ToLower(text[prefixStart:i])
			quote := c
			triple := i+2 < len(text) && text[i+1] == quote && text[i+2] == quote
			width := 1
			if triple {
				width = 3
			}
			start := i + width
			i = start
			for i < len(text) {
				if text[i] == '\\' && i+1 < len(text) {
					i += 2
					continue
				}
				if text[i] == quote && (!triple || i+2 < len(text) && text[i+1] == quote && text[i+2] == quote) {
					break
				}
				i++
			}
			value := text[start:i]
			if !strings.Contains(prefix, "b") && !strings.ContainsFunc(value, unicode.IsSpace) {
				if !strings.Contains(prefix, "r") {
					if decoded, err := strconv.Unquote("\"" + strings.ReplaceAll(value, "\"", "\\\"") + "\""); err == nil {
						value = decoded
					}
				}
				if !strings.ContainsFunc(value, unicode.IsSpace) {
					lines = append(lines, value)
				}
			}
			if i < len(text) {
				i += width
			}
			tokens = append(tokens, "<string>")
			continue
		}
		if isWord(c) && !(c >= '0' && c <= '9') {
			start := i
			for i < len(text) && isWord(text[i]) {
				i++
			}
			tokens = append(tokens, text[start:i])
			continue
		}
		if c == '(' || c == '[' || c == '{' {
			depth++
		}
		if (c == ')' || c == ']' || c == '}') && depth > 0 {
			depth--
		}
		if !unicode.IsSpace(rune(c)) {
			tokens = append(tokens, string(c))
		}
		i++
	}
	flush()
	return lines
}

func pythonImports(tokens []string) []string {
	imports := []string{}
	for start := range tokens {
		if tokens[start] != "import" && tokens[start] != "from" {
			continue
		}
		if start > 0 && tokens[start-1] != ":" {
			continue
		}
		if tokens[start] == "from" {
			i := start + 1
			relative := false
			for i < len(tokens) && tokens[i] == "." {
				relative = true
				i++
			}
			bareRelative := relative && i < len(tokens) && tokens[i] == "import"
			if i < len(tokens) && tokens[i] != "import" {
				imports = append(imports, "import "+tokens[i])
				for i < len(tokens) && tokens[i] != "import" {
					i++
				}
			} else if !relative {
				return imports
			}
			if i >= len(tokens) {
				return imports
			}
			if bareRelative {
				imports = append(imports, importedNames(tokens[i+1:])...)
			}
			return imports
		}
		return append(imports, importedNames(tokens[start+1:])...)
	}
	return imports
}

func importedNames(tokens []string) []string {
	imports := []string{}
	wantName := true
	for _, token := range tokens {
		if token == "(" || token == ")" {
			continue
		}
		if token == "," {
			wantName = true
			continue
		}
		if wantName && len(token) > 0 && (isWord(token[0]) && !(token[0] >= '0' && token[0] <= '9')) {
			imports = append(imports, "import "+token)
			wantName = false
		}
	}
	return imports
}
