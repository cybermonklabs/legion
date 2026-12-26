package contractstore

import (
	"regexp"
	"strings"
)

var (
	yamlBlock      = regexp.MustCompile(`^(\s*)(?:-\s+)*(?:([\w./-]+):\s*)?[|>][-+0-9]*\s*$`)
	yamlRun        = regexp.MustCompile(`^\s*(?:-\s+)*run:\s+([^|>\s].*)$`)
	yamlExpression = regexp.MustCompile(`\$\{\{.*?\}\}`)
)

// blocks reads the shell scripts of a workflow or a manifest: each step that runs, and each other
// block of text that names a database client. The rest of the source stays one text.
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
	f.texts = append(f.texts, plainText(strings.Join(lines, "\n"), 1))
}

// yamlText reads each expression of a workflow as a gap.
func yamlText(body string, line int) sourceText {
	text := sourceText{line: line}
	text.text = yamlExpression.ReplaceAllStringFunc(body, func(found string) string {
		text.holes = append(text.holes, sourceHole{name: strings.TrimSpace(found[3 : len(found)-2])})
		return string(hole)
	})
	return text
}
