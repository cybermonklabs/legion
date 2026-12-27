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
	yamlBlock      = regexp.MustCompile(`^(\s*)(?:-\s+)*(?:([\w./-]+):\s*)?[|>][-+0-9]*\s*$`)
	yamlRun        = regexp.MustCompile(`^\s*(?:-\s+)*run:\s+([^|>\s].*)$`)
	yamlExpression = regexp.MustCompile(`\$\{\{.*?\}\}`)
)

func (f *sourceFile) blocks() {
	lines := strings.Split(f.text, "\n")
	for index := 0; index < len(lines); index++ {
		if match := yamlRun.FindStringSubmatch(lines[index]); match != nil {
			if f.script(yamlText(match[1], index+1)) {
				lines[index] = ""
			}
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
		if (match[2] == "run" || clientCommand.MatchString(body)) && f.script(yamlText(body, start+1)) {
			clear(lines[start:end])
		}
		index = end - 1
	}
	f.commands(lines)
	f.inner()
	f.texts = append(f.texts, plainText(strings.Join(lines, "\n"), 1))
}

func (f *sourceFile) commands(lines []string) {
	if !slices.ContainsFunc(lines, func(line string) bool {
		return slices.ContainsFunc(clientNames, func(client string) bool { return strings.Contains(line, client) })
	}) {
		return
	}
	written := map[int][]*yaml.Node{}
	read := map[int]bool{}
	var walk func(node *yaml.Node)
	walk = func(node *yaml.Node) {
		if node.Kind == yaml.ScalarNode && node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) == 0 {
			if strings.ContainsAny(node.Value, " \n") && clientCommand.MatchString(node.Value) && f.script(f.filled(node.Value, node.Line)) {
				read[node.Line] = true
				return
			}
			written[node.Line] = append(written[node.Line], node)
		}
		if node.Kind == yaml.SequenceNode {
			at := slices.IndexFunc(node.Content, func(item *yaml.Node) bool { return slices.Contains(clientNames, path.Base(item.Value)) })
			if at >= 0 && at+1 < len(node.Content) && f.script(f.list(node.Content[at:])) {
				for _, item := range node.Content[at:] {
					read[item.Line] = true
				}
				return
			}
		}
		for _, item := range node.Content {
			walk(item)
		}
	}
	for decoder := yaml.NewDecoder(strings.NewReader(f.text)); ; {
		var document yaml.Node
		if err := decoder.Decode(&document); err != nil {
			if !errors.Is(err, io.EOF) {
				return
			}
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

var (
	composeFile  = regexp.MustCompile(`compose[^/]*\.ya?ml$`)
	composeValue = regexp.MustCompile(`\$\$|\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*`)
	podValue     = regexp.MustCompile(`\$\(([A-Za-z_][A-Za-z0-9_]*)\)`)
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
