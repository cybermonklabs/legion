package contractstore

import (
	"errors"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	yamlBlock      = regexp.MustCompile(`^(\s*)(?:-\s+)*(?:["']?([\w./-]+)["']?:\s*)?([|>])[-+0-9]*(?:\s+#.*|\s*)$`)
	yamlRun        = regexp.MustCompile(`^(\s*(?:-\s+)*)["']?run["']?:\s+([^|>\s].*)$`)
	yamlExpression = regexp.MustCompile(`\$\{\{.*?\}\}`)
)

func (f *sourceFile) blocks() {
	lines := strings.Split(f.text, "\n")
	for index := 0; index < len(lines); index++ {
		if match := yamlRun.FindStringSubmatch(lines[index]); match != nil {
			end, held := index+1, []string{match[2]}
			for ; end < len(lines); end++ {
				text := strings.TrimSpace(lines[end])
				if text != "" && strings.Index(lines[end], text) <= len(match[1]) {
					break
				}
				held = append(held, text)
			}
			text := yamlText(folded(held), index+1)
			text.folded = true
			if f.runs(text) {
				clear(lines[index:end])
			}
			index = end - 1
			continue
		}
		match := yamlBlock.FindStringSubmatch(lines[index])
		if match == nil {
			continue
		}
		start, end, indent := index+1, index+1, -1
		for ; end < len(lines); end++ {
			text := strings.TrimLeft(lines[end], " ")
			if text == "" {
				continue
			}
			if indent < 0 {
				indent = len(lines[end]) - len(text)
			}
			if len(lines[end])-len(text) < indent || indent <= len(match[1]) {
				break
			}
		}
		held := make([]string, 0, end-start)
		for _, line := range lines[start:end] {
			held = append(held, line[min(max(indent, 0), len(line)):])
		}
		body := strings.Join(held, "\n")
		if match[2] == "run" || clientCommand.MatchString(body) {
			if match[3] == ">" {
				body = folded(held)
			}
			text := f.filled(body, start+1)
			text.folded = match[3] == ">"
			if match[2] == "run" && f.runs(text) || match[2] != "run" && f.script(text) {
				clear(lines[start:end])
			}
		}
		index = end - 1
	}
	f.commands(lines)
	f.inner()
	f.texts = append(f.texts, plainText(strings.Join(lines, "\n"), 1))
}

func folded(lines []string) string {
	joins := func(line string) bool { return line != "" && line[0] != ' ' && line[0] != '\t' }
	var written strings.Builder
	for index, line := range lines {
		switch {
		case index == 0:
		case joins(lines[index-1]) && joins(line):
			written.WriteByte('\t')
		default:
			written.WriteByte('\n')
		}
		written.WriteString(strings.ReplaceAll(line, "\t", " "))
	}
	return written.String()
}

func (f *sourceFile) commands(lines []string) {
	if !slices.ContainsFunc(lines, func(line string) bool {
		return slices.ContainsFunc(clientNames, func(client string) bool { return strings.Contains(line, client) })
	}) {
		return
	}
	written := map[int][]*yaml.Node{}
	read := map[int]bool{}
	client := func(items []*yaml.Node) bool {
		at := slices.IndexFunc(items, func(item *yaml.Node) bool { return slices.Contains(clientNames, path.Base(item.Value)) })
		if at < 0 || at+1 == len(items) || !f.script(f.list(items[at:])) {
			return false
		}
		for _, item := range items[at:] {
			read[item.Line] = true
		}
		return true
	}
	joined := map[*yaml.Node]bool{}
	var walk func(node *yaml.Node)
	walk = func(node *yaml.Node) {
		if node.Kind == yaml.ScalarNode && node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) == 0 {
			if strings.ContainsAny(node.Value, " \n") && clientCommand.MatchString(node.Value) && f.script(f.filled(node.Value, node.Line)) {
				read[node.Line] = true
				return
			}
			written[node.Line] = append(written[node.Line], node)
		}
		if node.Kind == yaml.SequenceNode && client(node.Content) {
			return
		}
		if node.Kind == yaml.MappingNode {
			for _, keys := range [][2]string{{"command", "args"}, {"entrypoint", "command"}} {
				program, given := listOf(node, keys[0]), listOf(node, keys[1])
				if program != nil && given != nil && client(slices.Concat(program.Content, given.Content)) {
					joined[program], joined[given] = true, true
				}
			}
		}
		for _, item := range node.Content {
			if !joined[item] {
				walk(item)
			}
		}
	}
	for decoder := yaml.NewDecoder(strings.NewReader(f.text)); ; {
		var document yaml.Node
		if err := decoder.Decode(&document); err != nil {
			f.sealed = !errors.Is(err, io.EOF)
			break
		}
		walk(&document)
	}
	for line := range read {
		if line > len(lines) {
			continue
		}
		lines[line-1] = ""
		for _, node := range written[line] {
			f.texts = append(f.texts, plainText(node.Value, line))
		}
	}
}

func listOf(mapping *yaml.Node, key string) *yaml.Node {
	for at := 0; at+1 < len(mapping.Content); at += 2 {
		if mapping.Content[at].Value == key && mapping.Content[at+1].Kind == yaml.SequenceNode {
			return mapping.Content[at+1]
		}
	}
	return nil
}

var (
	composeFile  = regexp.MustCompile(`compose[^/]*\.ya?ml$`)
	composeValue = regexp.MustCompile(`\$\$|\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*`)
	podValue     = regexp.MustCompile(`\$\(([A-Z_][A-Z0-9_]*)\)`)
	valueName    = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

func (f *sourceFile) filled(value string, line int) sourceText {
	if !composeFile.MatchString(f.name) {
		return yamlText(podValue.ReplaceAllString(value, "$${$1}"), line)
	}
	text := sourceText{line: line}
	text.text = composeValue.ReplaceAllStringFunc(value, func(found string) string {
		if found == "$$" {
			return "$"
		}
		text.holes = append(text.holes, sourceHole{name: valueName.FindString(found)})
		return string(hole)
	})
	return text
}

var listQuotes = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`")

func (f *sourceFile) list(items []*yaml.Node) sourceText {
	list := sourceText{line: items[0].Line}
	for _, item := range items {
		word := f.filled(item.Value, item.Line)
		list.text += `"` + listQuotes.Replace(word.text) + `" `
		list.holes = append(list.holes, word.holes...)
	}
	return list
}

var brokerValue = regexp.MustCompile(`BROKER_DATABASE_URL["']?[ \t]*(?:[:=]|\n\s*value:)[ \t]*["']?([^\s"']*)`)

func (f *sourceFile) ownBroker() bool {
	return f.language != "yaml" || !slices.ContainsFunc(brokerValue.FindAllStringSubmatch(f.text, -1), func(match []string) bool {
		return match[1] != "" && !strings.Contains(match[1], brokerDatabase) && (!strings.HasPrefix(match[1], "postgres") || strings.Contains(match[1], "$"))
	})
}

func yamlText(body string, line int) sourceText {
	text := sourceText{line: line}
	text.text = yamlExpression.ReplaceAllStringFunc(body, func(found string) string {
		text.holes = append(text.holes, sourceHole{name: strings.TrimSpace(found[3 : len(found)-2])})
		return string(hole)
	})
	return text
}
