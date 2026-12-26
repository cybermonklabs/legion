package contractstore

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// elsewhere finds a call or a value that brings a text from outside the program.
var elsewhere = regexp.MustCompile(`^(os\.environ|os\.getenv|sys\.stdin|input|open|json\.loads?|requests|urllib|urlopen|subprocess|process\.env|fetch|Bun\.file|readFile(Sync)?|fs\.readFile(Sync)?)\b|\.(read|read_text|read_bytes|text|json|stdout|environ|fetchone|fetchall)$`)

func (o *origins) expressionTokens(computed sourceHole) []sourceToken {
	if computed.program == nil {
		return nil
	}
	return programTexts(computed.name, 1, computed.program.language == "python").tokens
}

// expressionGap says why a statement, or a part of one, that an expression gives is not known.
func (o *origins) expressionGap(computed sourceHole, whole bool) string {
	if computed.program == nil {
		return ""
	}
	tokens := o.expressionTokens(computed)
	if gap, read := o.namedStatement(computed.program, tokens); read {
		return gap
	}
	if !whole {
		if computed.program.language == "document" {
			return ""
		}
		return o.outside(computed.program, tokens)
	}
	if o.known(computed.program, tokens) {
		return o.outside(computed.program, tokens)
	}
	if computed.program.language == "document" {
		return ""
	}
	return "a statement that " + shortened(computed.name) + " gives"
}

// namedStatement judges each text that the program gives a name, and answers false for a name that can
// hold anything else.
func (o *origins) namedStatement(file *sourceFile, tokens []sourceToken) (string, bool) {
	tokens = trimmed(tokens)
	if len(tokens) != 1 || !nameStart(tokens[0].value) || file.language == "document" {
		return "", false
	}
	leave, entered := o.enterExpression("statement", file, tokens[0].value)
	if !entered {
		return "", true
	}
	defer leave()
	bindings := o.expressionBindings(file, tokens[0].value)
	for _, binding := range bindings {
		given := trimmed(binding.tokens)
		gap, read := "", false
		if at := leadingString(given); at >= 0 && !slices.ContainsFunc(given[at+1:], func(part sourceToken) bool { return !part.string && part.value == "." }) {
			gap, read = o.statementGap(binding.file.texts[given[at].text]), true
		} else {
			gap, read = o.namedStatement(binding.file, given)
		}
		if !read || gap != "" {
			return gap, read
		}
	}
	return "", len(bindings) != 0
}

func shortened(text string) string {
	if len(text) > 60 {
		return text[:60] + "…"
	}
	return text
}

func (o *origins) enterExpression(kind string, file *sourceFile, name string) (func(), bool) {
	key := kind + "\x00" + file.name + "\x00" + name
	if o.seen[key] {
		return nil, false
	}
	o.seen[key] = true
	return func() { delete(o.seen, key) }, true
}

// outside says which text from outside the program can be in the value of an expression.
func (o *origins) outside(file *sourceFile, tokens []sourceToken) string {
	for index, part := range tokens {
		if part.string || !nameStart(part.value) {
			continue
		}
		if elsewhere.MatchString(part.value) {
			return "a text that " + part.value + " gives"
		}
		if index+1 < len(tokens) && tokens[index+1].value == "(" && !strings.Contains(part.value, ".") {
			continue
		}
		leave, entered := o.enterExpression("outside", file, part.value)
		if !entered {
			continue
		}
		for _, binding := range o.expressionBindings(file, part.value) {
			if gap := o.outside(binding.file, binding.tokens); gap != "" {
				leave()
				return gap
			}
		}
		leave()
	}
	return ""
}

func nameStart(text string) bool {
	return text != "" && (text[0] == '_' || text[0] >= 'a' && text[0] <= 'z' || text[0] >= 'A' && text[0] <= 'Z')
}

// known reports an expression whose text starts with a string of the program.
func (o *origins) known(file *sourceFile, tokens []sourceToken) bool {
	tokens = trimmed(tokens)
	if len(tokens) == 0 {
		return false
	}
	if leadingString(tokens) >= 0 {
		return true
	}
	if !nameStart(tokens[0].value) {
		return false
	}
	name := tokens[0].value
	if len(tokens) > 1 && tokens[1].value == "(" {
		returned := o.returns(file, name)
		return len(returned) != 0 && !slices.ContainsFunc(returned, func(value expressionBinding) bool { return !o.known(value.file, value.tokens) })
	}
	leave, entered := o.enterExpression("known", file, name)
	if !entered {
		return true
	}
	defer leave()
	bindings := o.expressionBindings(file, name)
	return len(bindings) != 0 && !slices.ContainsFunc(bindings, func(value expressionBinding) bool { return !o.known(value.file, value.tokens) })
}

func trimmed(tokens []sourceToken) []sourceToken {
	for len(tokens) != 0 && !tokens[0].string && (tokens[0].value == "(" || tokens[0].value == "[" || tokens[0].value == "\n" || tokens[0].value == "await") {
		tokens = tokens[1:]
	}
	return tokens
}

type expressionBinding struct {
	file   *sourceFile
	tokens []sourceToken
}

func statementEnd(tokens []sourceToken, start int) int {
	depth := 0
	for index := afterInner(tokens, start); index < len(tokens); index++ {
		if tokens[index].string {
			continue
		}
		switch tokens[index].value {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth == 0 {
				return index
			}
			depth--
		case "\n", ";":
			if depth == 0 {
				return index
			}
		}
	}
	return len(tokens)
}

// expressionBindings lists what a program gives a name: each value it assigns, each list that a loop
// takes it from, and each argument of a function whose parameter it is.
func (o *origins) expressionBindings(file *sourceFile, name string) []expressionBinding {
	var found []expressionBinding
	tokens := file.tokens
	for index, part := range tokens {
		if part.string || index+1 >= len(tokens) {
			continue
		}
		if list, method, ok := cutLast(part.value); ok && list == name && slices.Contains(listAdditions, method) && tokens[index+1].value == "(" {
			found = append(found, expressionBinding{file, tokens[index+2 : argumentsEnd(tokens, index+2)]})
			continue
		}
		if part.value != name {
			continue
		}
		next := index + 1
		if tokens[next].value == ":" && file.language == "javascript" {
			for next < len(tokens) && tokens[next].value != "=" && tokens[next].value != ";" && tokens[next].value != "," && tokens[next].value != ")" {
				next++
			}
		}
		if next+1 < len(tokens) && tokens[next].value == "=" && !tokens[next].string && tokens[next+1].value != "=" && tokens[next+1].value != ">" {
			found = append(found, expressionBinding{file, tokens[next+1 : statementEnd(tokens, next+1)]})
			continue
		}
		if list := loopList(tokens, index); list != nil {
			found = append(found, expressionBinding{file, list})
			continue
		}
		if function, position := parameterOf(tokens, index); function != "" {
			found = append(found, o.arguments(file, function, name, position)...)
		}
	}
	if len(found) == 0 {
		if other := o.imported(file, name); other != nil {
			return o.expressionBindings(other, name)
		}
	}
	return found
}

// imported finds the source of the tree that an import takes a name from.
func (o *origins) imported(file *sourceFile, name string) *sourceFile {
	for index, part := range file.tokens {
		if part.string || part.value != name {
			continue
		}
		for at := index + 1; at+1 < len(file.tokens) && at-index < 400; at++ {
			value := file.tokens[at].value
			if file.tokens[at].string || value != "," && value != "}" && value != "\n" && !nameStart(value) {
				break
			}
			if value != "from" || !file.tokens[at+1].string {
				continue
			}
			base := path.Join(path.Dir(file.name), file.tokens[at+1].value)
			for _, end := range []string{"", ".ts", ".tsx", ".js", "/index.ts"} {
				if other := o.files[base+end]; other != nil && other != file && len(other.tokens) != 0 {
					return other
				}
			}
			return nil
		}
	}
	return nil
}

// loopList is the list that a loop takes a name from.
// nearestLoop finds the list of the loop that gives a variable its value at a place, where nothing
// between them sets the variable again.
func nearestLoop(tokens []sourceToken, at int, name string) []sourceToken {
	for index := at - 1; index > 0; index-- {
		if tokens[index].string || tokens[index].value != name {
			continue
		}
		if list := loopList(tokens, index); list != nil {
			return list
		}
		if next := tokens[index+1].value; next == "=" || next == ":" || next == "+" {
			return nil
		}
		if function, _ := parameterOf(tokens, index); function != "" {
			return nil
		}
	}
	return nil
}

func loopList(tokens []sourceToken, index int) []sourceToken {
	start := index
	for start > 0 && index-start < 12 && tokens[start].value != "for" {
		if value := tokens[start].value; tokens[start].string || value == "\n" || value == ";" || value == "in" || value == "of" {
			return nil
		}
		start--
	}
	if tokens[start].value != "for" {
		return nil
	}
	for at := index; at < len(tokens) && at-index < 12; at++ {
		if value := tokens[at].value; !tokens[at].string && (value == "in" || value == "of") {
			end := at + 1
			for depth := 0; end < len(tokens); end++ {
				if tokens[end].string {
					continue
				}
				value := tokens[end].value
				if value == "(" || value == "[" || value == "{" {
					depth++
				} else if value == ")" || value == "]" || value == "}" {
					if depth == 0 {
						break
					}
					depth--
				} else if depth == 0 && (value == ":" || value == "if" || value == "\n") {
					break
				}
			}
			return tokens[at+1 : end]
		}
	}
	return nil
}

// parameterOf answers the function whose parameter a name is, and its place.
func parameterOf(tokens []sourceToken, index int) (string, int) {
	position, depth := 0, 0
	for at := index - 1; at >= 0 && index-at < 400; at-- {
		if tokens[at].string {
			continue
		}
		switch tokens[at].value {
		case ")", "]", "}":
			depth++
		case "[", "{":
			if depth == 0 {
				return "", 0
			}
			depth--
		case ",":
			if depth == 0 {
				position++
			}
		case "(":
			if depth != 0 {
				depth--
				continue
			}
			if at >= 2 && (tokens[at-2].value == "def" || tokens[at-2].value == "function") {
				return tokens[at-1].value, position
			}
			if at >= 2 && tokens[at-1].value == "=" {
				return tokens[at-2].value, position
			}
			if at >= 3 && tokens[at-1].value == "async" && tokens[at-2].value == "=" {
				return tokens[at-3].value, position
			}
			return "", 0
		case "\n", ";":
			return "", 0
		}
	}
	return "", 0
}

// arguments lists what each call of a function gives for one parameter.
func (o *origins) arguments(file *sourceFile, function, parameter string, position int) []expressionBinding {
	var given []expressionBinding
	for _, other := range o.callers(file, function) {
		tokens := other.tokens
		for index, part := range tokens {
			if part.string || part.value[strings.LastIndexByte(part.value, '.')+1:] != function || index+1 >= len(tokens) || tokens[index+1].value != "(" || index > 0 && (tokens[index-1].value == "def" || tokens[index-1].value == "function") {
				continue
			}
			count := 0
			for at := index + 1; at < len(tokens) && (at == index+1 || tokens[at].value == ","); count++ {
				end := argumentEnd(tokens, at+1)
				argument := tokens[at+1 : end]
				named := len(argument) > 2 && argument[1].value == "=" && nameStart(argument[0].value)
				if named && argument[0].value == parameter {
					given = append(given, expressionBinding{other, argument[2:]})
				} else if !named && count == position && len(argument) != 0 {
					given = append(given, expressionBinding{other, argument})
				}
				at = end
			}
		}
	}
	return given
}

// callers lists the files of the same language that call a function by its name.
func (o *origins) callers(file *sourceFile, function string) []*sourceFile {
	if o.called == nil {
		o.called = map[string][]*sourceFile{}
		for _, other := range o.searched {
			for index := 1; index < len(other.tokens); index++ {
				if name := other.tokens[index-1]; !name.string && other.tokens[index].value == "(" && nameStart(name.value) {
					called := name.value[strings.LastIndexByte(name.value, '.')+1:]
					if files := o.called[called]; len(files) == 0 || files[len(files)-1] != other {
						o.called[called] = append(files, other)
					}
				}
			}
		}
	}
	var callers []*sourceFile
	for _, other := range o.called[function] {
		if other.language == file.language {
			callers = append(callers, other)
		}
	}
	return callers
}

// returns lists what a function of the program answers.
func (o *origins) returns(file *sourceFile, function string) []expressionBinding {
	var found []expressionBinding
	tokens := file.tokens
	for index := 1; index < len(tokens); index++ {
		if tokens[index].value != function || tokens[index-1].value != "def" && tokens[index-1].value != "function" {
			continue
		}
		for at := index + 1; at < len(tokens); at++ {
			if !tokens[at].string && (tokens[at].value == "def" || tokens[at].value == "function" || tokens[at].value == "class") {
				break
			}
			if !tokens[at].string && tokens[at].value == "return" {
				found = append(found, expressionBinding{file, tokens[at+1 : statementEnd(tokens, at+1)]})
			}
		}
	}
	return found
}

var listFunctions = []string{"sorted", "list", "tuple", "set", "reversed", "Object.keys", "Object.values", "Object.entries"}

// listAdditions put their arguments into their list.
var listAdditions = []string{"push", "unshift", "append", "extend", "add", "insert", "update"}

// expressionName says why an expression can give a name that the program does not write.
func (o *origins) expressionName(computed sourceHole) string {
	if computed.program == nil {
		return "a name that a person gives"
	}
	if computed.program.language == "document" {
		return "a name that a person gives"
	}
	if computed.program.language == "jq" {
		return "a name that jq reads"
	}
	if loop := nearestLoop(computed.program.tokens, computed.at, computed.name); loop != nil {
		return o.literalNames(computed.program, loop, computed.name)
	}
	return o.literalNames(computed.program, o.expressionTokens(computed), computed.name)
}

func (o *origins) literalNames(file *sourceFile, tokens []sourceToken, expression string) string {
	refuse := "a name that " + shortened(expression) + " gives"
	if len(tokens) == 0 {
		return refuse
	}
	for index, part := range tokens {
		if part.string {
			if strings.IndexByte(part.value, hole) >= 0 {
				return refuse
			}
			continue
		}
		if !nameStart(part.value) || slices.Contains(listFunctions, part.value) {
			if strings.Contains("+%", part.value) {
				return refuse
			}
			continue
		}
		name := part.value
		for _, suffix := range []string{".items", ".keys", ".values", ".entries"} {
			name = strings.TrimSuffix(name, suffix)
		}
		key := index > 0 && index+1 < len(tokens) && tokens[index+1].value == ":" && (tokens[index-1].value == "{" || tokens[index-1].value == ",")
		if key || name == "as" || name == "const" || index+1 < len(tokens) && tokens[index+1].value == "=" {
			continue
		}
		leave, entered := o.enterExpression("names", file, name)
		if !entered {
			continue
		}
		bindings := o.expressionBindings(file, name)
		if len(bindings) == 0 {
			leave()
			return refuse
		}
		for _, binding := range bindings {
			if gap := o.literalNames(binding.file, binding.tokens, name); gap != "" {
				leave()
				return gap
			}
		}
		leave()
	}
	return ""
}

func cutLast(name string) (string, string, bool) {
	at := strings.LastIndexByte(name, '.')
	if at < 0 {
		return name, "", false
	}
	return name[:at], name[at+1:], true
}

// expressionFile says why the content of a file that an expression names is not known.
func (o *origins) expressionFile(computed sourceHole) string {
	if computed.program == nil || computed.program.language == "document" {
		return ""
	}
	return "a file that " + shortened(computed.name) + " names"
}

// argumentsEnd is the parenthesis that ends the arguments of a call.
func argumentsEnd(tokens []sourceToken, start int) int {
	end := start
	for end < len(tokens) && (tokens[end].string || tokens[end].value != ")") {
		if end = argumentEnd(tokens, end); end < len(tokens) && tokens[end].value == "," {
			end++
		}
	}
	return end
}
