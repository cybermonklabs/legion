package contractstore

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// hole stands in a text for a part that the source computes.
const hole = '\x00'

type sourceHole struct {
	name     string
	function string
	// also lists the texts that take the place of an empty variable.
	also   []sourceText
	output []*shellCall
	number bool
	path   bool
	// script or program is where the variable or the expression is written.
	script  *shellScript
	program *sourceFile
	// at is the place of the string that holds the expression among the program's tokens.
	at int
}

// sourceText is one text of a source: a word, a string, a here-document, a statement or a code block.
type sourceText struct {
	text  string
	holes []sourceHole
	line  int
	// open marks a text that the source joins more text to, and part one that is in another's text.
	open, part bool
}

func (t sourceText) exact() (string, bool) { return t.text, len(t.holes) == 0 && !t.open }

func (t sourceText) alone() bool {
	return len(t.holes) == 1 && strings.Trim(t.text, " \n\t") == string(hole)
}

type shellInput struct {
	text *sourceText
	file *sourceText
	from []*shellCall
}

type shellCall struct {
	function string
	line     int
	words    []sourceText
	env      []string
	input    *shellInput
	files    []sourceText
	// message marks an echo or a printf that writes to the standard error.
	message bool
}

func (c *shellCall) name() string {
	if len(c.words) == 0 {
		return ""
	}
	return commandName(c.words[0])
}

func commandName(word sourceText) string {
	text := word.text
	if at := strings.LastIndexByte(text, hole); at >= 0 && !strings.HasPrefix(text[at+1:], "/") {
		return ""
	}
	return path.Base(text)
}

type shellBinding struct {
	text    sourceText
	unknown string
	// input is what a read takes the value from.
	input *shellInput
	// function is where the value is given, "" outside every function.
	function string
}

type shellScript struct {
	source    string
	line      int
	texts     []sourceText
	calls     []*shellCall
	values    map[string][]shellBinding
	functions map[string][]*shellCall
	broken    []string
	// locals marks each variable that a function declares its own.
	locals map[string]bool
	// outer holds the gaps of the text that this script is.
	outer []sourceHole
}

func readShell(source string, text sourceText) *shellScript {
	script := &shellScript{source: source, line: max(text.line, 1), values: map[string][]shellBinding{}, functions: map[string][]*shellCall{}, locals: map[string]bool{}, outer: text.holes}
	var written strings.Builder
	at := 0
	for index := range len(text.text) {
		if text.text[index] != hole {
			written.WriteByte(text.text[index])
			continue
		}
		fmt.Fprintf(&written, "${%s%d}", outerGap, at)
		at++
	}
	for statement, err := range syntax.NewParser().StmtsSeq(strings.NewReader(written.String())) {
		if err != nil {
			script.broken = append(script.broken, err.Error())
			break
		}
		script.statement(statement, "", nil)
	}
	return script
}

// outerGap names a gap of the text that a script is, while the parser reads it.
const outerGap = "contract_gap_"

var outerGaps = regexp.MustCompile(`\$\{` + outerGap + `([0-9]+)\}`)

// literal writes a text that the shell does not read, with the gaps that the text around it has.
func (s *shellScript) literal(text *sourceText, written *strings.Builder, value string) {
	last := 0
	for _, match := range outerGaps.FindAllStringSubmatchIndex(value, -1) {
		written.WriteString(value[last:match[0]])
		written.WriteByte(hole)
		text.holes = append(text.holes, s.outerHole(value[match[2]:match[3]]))
		last = match[1]
	}
	written.WriteString(value[last:])
}

func (s *shellScript) outerHole(number string) sourceHole {
	at, _ := strconv.Atoi(number)
	return s.outer[at]
}

func (s *shellScript) at(node syntax.Node) int { return s.line + int(node.Pos().Line()) - 1 }

func (s *shellScript) statements(list []*syntax.Stmt, function string, input *shellInput) []*shellCall {
	var written []*shellCall
	for _, statement := range list {
		written = append(written, s.statement(statement, function, input)...)
	}
	return written
}

// statement records a statement, and lists the calls that write to its standard output.
func (s *shellScript) statement(statement *syntax.Stmt, function string, input *shellInput) []*shellCall {
	var files []sourceText
	silent := false
	for _, redirect := range statement.Redirs {
		word := s.word(redirect.Word, function)
		switch redirect.Op {
		case syntax.RdrIn, syntax.RdrInOut:
			input = &shellInput{file: &word}
		case syntax.WordHdoc:
			input = &shellInput{text: &word}
		case syntax.Hdoc, syntax.DashHdoc:
			document := s.document(redirect, function)
			input = &shellInput{text: &document}
		case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.RdrAll, syntax.AppAll:
			if redirect.N == nil || redirect.N.Value == "1" {
				files, silent = append(files, word), true
			}
		case syntax.DplOut:
			silent = silent || (redirect.N == nil || redirect.N.Value == "1") && word.text != "1"
		}
	}
	written := s.command(statement.Cmd, function, input)
	if statement.Cmd == nil && input != nil {
		written = []*shellCall{{function: function, line: s.at(statement), words: []sourceText{{text: "cat"}}, input: input}}
	}
	for _, call := range written {
		call.files = append(call.files, files...)
		call.message = silent && len(files) == 0 && (call.name() == "echo" || call.name() == "printf")
	}
	if silent {
		return nil
	}
	return written
}

func (s *shellScript) command(command syntax.Command, function string, input *shellInput) []*shellCall {
	switch command := command.(type) {
	case *syntax.CallExpr:
		return s.call(command, function, input)
	case *syntax.BinaryCmd:
		left := s.statement(command.X, function, input)
		if command.Op == syntax.Pipe || command.Op == syntax.PipeAll {
			return s.statement(command.Y, function, &shellInput{from: left})
		}
		return append(left, s.statement(command.Y, function, input)...)
	case *syntax.Block:
		return s.statements(command.Stmts, function, input)
	case *syntax.Subshell:
		return s.statements(command.Stmts, function, input)
	case *syntax.IfClause:
		var written []*shellCall
		for clause := command; clause != nil; clause = clause.Else {
			written = append(written, s.statements(clause.Cond, function, input)...)
			written = append(written, s.statements(clause.Then, function, input)...)
		}
		return written
	case *syntax.WhileClause:
		return append(s.statements(command.Cond, function, input), s.statements(command.Do, function, input)...)
	case *syntax.ForClause:
		if loop, ok := command.Loop.(*syntax.WordIter); ok {
			for _, item := range loop.Items {
				s.bind(loop.Name.Value, function, shellBinding{text: s.word(item, function)})
			}
			if len(loop.Items) == 0 {
				s.bind(loop.Name.Value, function, shellBinding{text: sourceText{text: string(hole), holes: []sourceHole{{name: "@", function: function, script: s}}, line: s.at(command)}})
			}
		}
		return s.statements(command.Do, function, input)
	case *syntax.CaseClause:
		s.word(command.Word, function)
		var written []*shellCall
		for _, item := range command.Items {
			written = append(written, s.statements(item.Stmts, function, input)...)
		}
		return written
	case *syntax.FuncDecl:
		name := command.Name.Value
		s.functions[name] = append(s.functions[name], s.statement(command.Body, name, nil)...)
	case *syntax.DeclClause:
		for _, assign := range command.Args {
			if function != "" && assign.Name != nil && command.Variant.Value != "export" && command.Variant.Value != "readonly" {
				s.locals[localName(function, assign.Name.Value)] = true
			}
			s.assign(assign, function)
		}
	case *syntax.TimeClause:
		if command.Stmt != nil {
			return s.statement(command.Stmt, function, input)
		}
	case *syntax.CoprocClause:
		return s.statement(command.Stmt, function, input)
	case *syntax.TestClause:
		syntax.Walk(command, func(node syntax.Node) bool {
			if word, ok := node.(*syntax.Word); ok {
				s.word(word, function)
				return false
			}
			return true
		})
	}
	return nil
}

func localName(function, name string) string { return function + "\x00" + name }

func (s *shellScript) bind(name, function string, binding shellBinding) {
	binding.function = function
	s.values[name] = append(s.values[name], binding)
}

func (s *shellScript) assign(assign *syntax.Assign, function string) {
	if assign.Name == nil {
		if assign.Value != nil {
			s.word(assign.Value, function)
		}
		return
	}
	if assign.Value != nil {
		s.bind(assign.Name.Value, function, shellBinding{text: s.word(assign.Value, function)})
	}
	if assign.Array != nil {
		for _, element := range assign.Array.Elems {
			if element.Value != nil {
				s.bind(assign.Name.Value, function, shellBinding{text: s.word(element.Value, function)})
			}
		}
	}
}

func (s *shellScript) call(command *syntax.CallExpr, function string, input *shellInput) []*shellCall {
	if len(command.Args) == 0 {
		for _, assign := range command.Assigns {
			s.assign(assign, function)
		}
		return nil
	}
	call := &shellCall{function: function, line: s.at(command), input: input}
	for _, assign := range command.Assigns {
		s.assign(assign, function)
		if assign.Name != nil {
			call.env = append(call.env, assign.Name.Value)
		}
	}
	for _, argument := range command.Args {
		call.words = append(call.words, s.word(argument, function))
	}
	s.calls = append(s.calls, call)
	switch call.name() {
	case "read", "mapfile", "readarray", "getopts":
		for _, word := range call.words[1:] {
			if name, exact := word.exact(); exact && syntax.ValidName(name) {
				s.bind(name, function, shellBinding{unknown: "what " + call.name() + " reads", text: sourceText{line: call.line}, input: call.input})
			}
		}
	case "printf":
		if len(call.words) > 3 && call.words[1].text == "-v" {
			for _, word := range call.words[3:] {
				s.bind(call.words[2].text, function, shellBinding{text: word})
			}
		}
	}
	return []*shellCall{call}
}

func (s *shellScript) word(word *syntax.Word, function string) sourceText {
	text := sourceText{line: s.at(word)}
	var written strings.Builder
	s.parts(&text, &written, word.Parts, function, false)
	text.text = written.String()
	s.texts = append(s.texts, text)
	return text
}

func (s *shellScript) document(redirect *syntax.Redirect, function string) sourceText {
	text := sourceText{line: s.at(redirect)}
	if redirect.Hdoc == nil {
		return text
	}
	text.line = s.at(redirect.Hdoc)
	quoted := slices.ContainsFunc(redirect.Word.Parts, func(part syntax.WordPart) bool { _, plain := part.(*syntax.Lit); return !plain })
	var written strings.Builder
	if literal, ok := redirect.Hdoc.Parts[0].(*syntax.Lit); ok && quoted {
		s.literal(&text, &written, literal.Value)
	} else {
		s.parts(&text, &written, redirect.Hdoc.Parts, function, true)
	}
	text.text = written.String()
	s.texts = append(s.texts, text)
	return text
}

func (s *shellScript) parts(text *sourceText, written *strings.Builder, parts []syntax.WordPart, function string, quoted bool) {
	add := func(computed sourceHole) {
		computed.function, computed.script = function, s
		text.holes = append(text.holes, computed)
		written.WriteByte(hole)
	}
	for _, part := range parts {
		switch part := part.(type) {
		case *syntax.Lit:
			for i := 0; i < len(part.Value); i++ {
				if part.Value[i] == '\\' && i+1 < len(part.Value) && (!quoted || strings.IndexByte("\\\"$`\n", part.Value[i+1]) >= 0) {
					if i++; part.Value[i] == '\n' {
						continue
					}
				}
				written.WriteByte(part.Value[i])
			}
		case *syntax.SglQuoted:
			value := part.Value
			if part.Dollar {
				value = strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\'`, "'", `\\`, `\`).Replace(value)
			}
			s.literal(text, written, value)
		case *syntax.DblQuoted:
			s.parts(text, written, part.Parts, function, true)
		case *syntax.ParamExp:
			if number, outer := strings.CutPrefix(part.Param.Value, outerGap); outer {
				text.holes = append(text.holes, s.outerHole(number))
				written.WriteByte(hole)
				continue
			}
			computed := sourceHole{number: part.Length || slices.Contains([]string{"#", "?", "$", "!", "RANDOM", "SECONDS", "LINENO", "EPOCHSECONDS"}, part.Param.Value)}
			if !part.Excl {
				computed.name = part.Param.Value
			}
			if part.Exp != nil && part.Exp.Word != nil {
				word := s.word(part.Exp.Word, function)
				switch part.Exp.Op {
				case syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AssignUnset, syntax.AssignUnsetOrNull, syntax.AlternateUnset, syntax.AlternateUnsetOrNull:
					computed.also = append(computed.also, word)
				}
			}
			if part.Repl != nil && part.Repl.With != nil {
				computed.also = append(computed.also, s.word(part.Repl.With, function))
			}
			add(computed)
		case *syntax.CmdSubst:
			add(sourceHole{output: append([]*shellCall{}, s.statements(part.Stmts, function, nil)...)})
		case *syntax.ProcSubst:
			add(sourceHole{output: append([]*shellCall{}, s.statements(part.Stmts, function, nil)...), path: true})
		case *syntax.ArithmExp:
			add(sourceHole{number: true})
		case *syntax.ExtGlob:
			written.WriteString(part.Pattern.Value)
		}
	}
}
