package contractstore

import (
	"errors"
	"iter"
	"path"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

type producerShell struct {
	words       []producerToken
	payloads    []producerToken
	commands    [][]producerToken
	unsupported []int
}

type producerShellReader struct {
	text  string
	line  int
	shell producerShell
}

func producerShellSource(text string, line int) (producerShell, []producerToken) {
	reader := producerShellReader{text: text, line: line}
	var statements []*syntax.Stmt
	var failures []producerToken
	for statement, err := range syntax.NewParser().StmtsSeq(strings.NewReader(text)) {
		if err == nil {
			statements = append(statements, statement)
		} else if len(failures) == 0 {
			failures = append(failures, reader.failure(err))
		}
	}
	for _, statement := range statements {
		syntax.Walk(statement, reader.visit)
	}
	return reader.shell, failures
}

func (reader *producerShellReader) failure(err error) producerToken {
	token := producerToken{value: "unsupported shell source: " + err.Error(), line: reader.line}
	var parse syntax.ParseError
	var language syntax.LangError
	if errors.As(err, &parse) {
		token.line = reader.at(parse.Pos)
		if parse.Incomplete {
			token.value = "unterminated shell source: " + err.Error()
		}
	} else if errors.As(err, &language) {
		token.line = reader.at(language.Pos)
	}
	return token
}

func (reader *producerShellReader) at(position syntax.Pos) int {
	return reader.line + int(position.Line()) - 1
}

func (reader *producerShellReader) unsupported(position syntax.Pos) {
	line := reader.at(position)
	if lines := reader.shell.unsupported; len(lines) == 0 || lines[len(lines)-1] != line {
		reader.shell.unsupported = append(lines, line)
	}
}

func (reader *producerShellReader) visit(node syntax.Node) bool {
	switch node := node.(type) {
	case nil:
		return false
	case *syntax.Stmt:
		reader.statement(node)
	case *syntax.Assign:
		reader.unsupported(node.Pos())
		if node.Value != nil {
			reader.shell.payloads = append(reader.shell.payloads, reader.word(node.Value))
		}
	case *syntax.ArrayElem:
		reader.unsupported(node.Pos())
		if node.Value != nil {
			reader.shell.payloads = append(reader.shell.payloads, reader.word(node.Value))
		}
	case *syntax.Redirect:
		reader.unsupported(node.Pos())
		syntax.Walk(node.Word, reader.visit)
		if node.Hdoc != nil {
			reader.shell.words = append(reader.shell.words, reader.document(node.Hdoc))
			for _, part := range node.Hdoc.Parts {
				syntax.Walk(part, reader.visit)
			}
		}
		return false
	case *syntax.Word:
		token := reader.word(node)
		reader.shell.words = append(reader.shell.words, token)
		for _, part := range node.Parts {
			if literal, ok := part.(*syntax.Lit); ok && strings.Contains(literal.Value, "=") {
				reader.unsupported(node.Pos())
				break
			}
		}
	case *syntax.ParamExp:
		if !node.Short {
			reader.unsupported(node.Pos())
		}
	case *syntax.CallExpr, *syntax.BinaryCmd, *syntax.CmdSubst, *syntax.ProcSubst, *syntax.Lit, *syntax.SglQuoted, *syntax.DblQuoted:
	default:
		reader.unsupported(node.Pos())
	}
	return true
}

func (reader *producerShellReader) statement(statement *syntax.Stmt) {
	if statement.Negated {
		reader.unsupported(statement.Pos())
	}
	var words []producerToken
	if call, ok := statement.Cmd.(*syntax.CallExpr); ok && len(call.Args) != 0 {
		for _, argument := range call.Args {
			words = append(words, reader.word(argument))
		}
		reader.shell.commands = append(reader.shell.commands, words)
	}
	if producerShellInert(words) {
		return
	}
	for _, redirect := range statement.Redirs {
		if redirect.Hdoc != nil {
			reader.shell.payloads = append(reader.shell.payloads, reader.document(redirect.Hdoc))
		} else if redirect.Op == syntax.WordHdoc {
			reader.shell.payloads = append(reader.shell.payloads, reader.word(redirect.Word))
		}
	}
}

func (reader *producerShellReader) word(word *syntax.Word) producerToken {
	token := producerToken{line: reader.at(word.Pos())}
	var value strings.Builder
	reader.render(&value, &token, word.Parts, false)
	token.value = value.String()
	return token
}

func (reader *producerShellReader) render(value *strings.Builder, token *producerToken, parts []syntax.WordPart, quoted bool) {
	for _, part := range parts {
		switch part := part.(type) {
		case *syntax.Lit:
			for i := 0; i < len(part.Value); i++ {
				if part.Value[i] == '\\' && i+1 < len(part.Value) && (!quoted || strings.IndexByte("\\\"$`", part.Value[i+1]) >= 0) {
					i++
				}
				value.WriteByte(part.Value[i])
			}
		case *syntax.SglQuoted:
			token.literal = true
			token.dynamic = token.dynamic || part.Dollar && strings.Contains(part.Value, "\\")
			value.WriteString(part.Value)
		case *syntax.DblQuoted:
			token.literal = true
			token.dynamic = token.dynamic || part.Dollar
			reader.render(value, token, part.Parts, true)
		default:
			token.dynamic = true
			value.WriteString(reader.text[part.Pos().Offset():part.End().Offset()])
		}
	}
}

func (reader *producerShellReader) document(word *syntax.Word) producerToken {
	var value strings.Builder
	for _, part := range word.Parts {
		if literal, ok := part.(*syntax.Lit); ok {
			value.WriteString(literal.Value)
		} else {
			value.WriteString(reader.text[part.Pos().Offset():part.End().Offset()])
		}
	}
	return producerToken{value: value.String(), line: reader.at(word.Pos()), literal: true}
}

func producerShellInert(words []producerToken) bool {
	if len(words) == 0 {
		return false
	}
	switch words[0].value {
	case "echo", "printf", "[", "test":
		return true
	case "command":
		return len(words) > 1 && (words[1].value == "-v" || words[1].value == "-V")
	}
	return false
}

func producerShellOperands(value string) iter.Seq[string] {
	return func(yield func(string) bool) {
		if !yield(value) {
			return
		}
		for {
			name, operand, found := strings.Cut(value, "=")
			if !found || strings.ContainsAny(name, " \t\n") || !yield(name) || !yield(operand) {
				return
			}
			value = operand
		}
	}
}

func producerShellProcess(words []producerToken, i int) string {
	switch path.Base(words[i].value) {
	case "sh", "bash", "dash", "python", "python3":
		return "process-input"
	}
	if i != 0 {
		return ""
	}
	switch words[i].value {
	case ".", "source", "eval", "exec", "command":
		if i+1 < len(words) {
			return "process-input"
		}
	}
	if words[i].dynamic {
		return "unresolved-process"
	}
	return ""
}

func producerShellSites(file *producerFile) []ProducerSite {
	var sites []ProducerSite
	for _, word := range file.shell.words {
		for operand := range producerShellOperands(word.value) {
			kind := ""
			if word.literal && sqlProducerText(operand) {
				kind = "sql-generation"
			} else if !word.literal && databaseProducer.MatchString(operand) {
				kind = "postgres-driver"
			}
			if kind != "" {
				sites = append(sites, producerUnresolvedSite(file.name, word.line, kind))
				break
			}
		}
	}
	for _, payload := range file.shell.payloads {
		sites = append(sites, producerShellSenders(file.name, payload)...)
	}
	for _, words := range file.shell.commands {
		if producerShellInert(words) {
			continue
		}
		for i, word := range words {
			if senders := producerShellSenders(file.name, word); len(senders) != 0 {
				sites = append(sites, senders...)
			} else if kind := producerShellProcess(words, i); kind != "" {
				sites = append(sites, producerUnresolvedSite(file.name, word.line, kind))
			}
		}
	}
	return sites
}

func producerShellSenders(source string, word producerToken) []ProducerSite {
	for operand := range producerShellOperands(word.value) {
		if operand == "load-card-corpus" {
			return []ProducerSite{producerUnresolvedSite(source, word.line, operand)}
		}
		if client := producerClient(operand); client != "" {
			sites := []ProducerSite{producerUnresolvedSite(source, word.line, client)}
			if word.literal {
				sites = append(sites, producerQuotedClients(source, operand, word.line)...)
			}
			return sites
		}
	}
	return nil
}

func producerQuotedClients(source, text string, line int) []ProducerSite {
	shell, failures := producerShellSource(text, line)
	var sites []ProducerSite
	for i, word := range shell.words {
		if client := producerClient(word.value); i > 0 && client != "" {
			sites = append(sites, ProducerSite{Source: source, Line: word.line, Kind: client, Unknown: []string{"quoted client execution input is unresolved"}})
		}
	}
	for _, failure := range failures {
		sites = append(sites, ProducerSite{Source: source, Line: failure.line, Kind: "parse-error", Unknown: []string{failure.value}})
	}
	return sites
}
