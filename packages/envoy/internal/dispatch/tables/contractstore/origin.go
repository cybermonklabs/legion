package contractstore

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type origins struct {
	files    map[string]*sourceFile
	bases    map[string][]string
	scripts  map[string][]*shellScript
	seen     map[string]bool
	searched []*sourceFile
	called   map[string][]*sourceFile
	inputs   map[*shellCall]string
	calls    map[string][]scopedCall
	spelled  map[string][]string
}

type scopedCall struct {
	script *shellScript
	call   *shellCall
}

func (o *origins) invoked(script *shellScript, function string) []scopedCall {
	scope := o.scope(script)
	if len(scope) == 1 {
		return callsOf(scope, function)
	}
	key := script.source + "\x00" + function
	calls, known := o.calls[key]
	if !known {
		calls = callsOf(scope, function)
		o.calls[key] = calls
	}
	return calls
}

func callsOf(scope []*shellScript, function string) []scopedCall {
	var calls []scopedCall
	for _, script := range scope {
		for _, call := range script.calls {
			if len(call.words) != 0 && call.words[0].text == function && len(call.words[0].holes) == 0 {
				calls = append(calls, scopedCall{script, call})
			}
		}
	}
	return calls
}

func (o *origins) share(sourced map[string][]string) {
	reached, users := map[string][]string{}, map[string][]string{}
	for name := range sourced {
		seen := map[string]bool{name: true}
		list := []string{name}
		for index := 0; index < len(list); index++ {
			for _, library := range sourced[list[index]] {
				if !seen[library] {
					seen[library] = true
					list = append(list, library)
				}
			}
		}
		reached[name] = list
		for _, library := range list[1:] {
			users[library] = append(users[library], name)
		}
	}
	for _, names := range []map[string][]string{reached, users} {
		for name := range names {
			held := map[string]bool{name: true}
			for _, user := range append([]string{name}, users[name]...) {
				for _, library := range reached[user] {
					held[library] = true
				}
			}
			var scripts []*shellScript
			for _, other := range slices.Sorted(maps.Keys(held)) {
				scripts = append(scripts, o.files[other].scripts[0])
			}
			o.scripts[name] = scripts
		}
	}
}

func (o *origins) enter(kind string, script *shellScript, function, name string) (func(), bool) {
	key := kind + "\x00" + script.source + "\x00" + function + "\x00" + name
	if o.seen[key] {
		return nil, false
	}
	o.seen[key] = true
	return func() { delete(o.seen, key) }, true
}

func (o *origins) scope(script *shellScript) []*shellScript {
	if scope := o.scripts[script.source]; len(scope) != 0 && slices.Contains(scope, script) {
		return scope
	}
	return []*shellScript{script}
}

func (o *origins) bindings(script *shellScript, function, name string) []shellBinding {
	if script.locals[localName(function, name)] {
		return slices.DeleteFunc(slices.Clone(script.values[name]), func(binding shellBinding) bool { return binding.function != function })
	}
	var bindings []shellBinding
	for _, other := range o.scope(script) {
		bindings = append(bindings, other.values[name]...)
	}
	return bindings
}

func (o *origins) operands(script *shellScript, function, parameter string) []sourceText {
	var given []sourceText
	for _, caller := range o.invoked(script, function) {
		words := caller.call.words[1:]
		if parameter == "@" || parameter == "*" {
			given = append(given, words...)
			continue
		}
		position := int(parameter[0] - '0')
		for index, word := range words {
			if index+1 == position || index+1 < position && word.alone() && (word.holes[0].name == "@" || word.holes[0].name == "*") {
				given = append(given, word)
			}
		}
	}
	return given
}

func databasePart(target sourceText) sourceText {
	start, end := 0, len(target.text)
	if at := strings.LastIndex(target.text, "dbname="); at >= 0 {
		start = at + len("dbname=")
		if next := strings.IndexByte(target.text[start:], ' '); next >= 0 {
			end = start + next
		}
	} else if strings.Contains(target.text, "://") {
		if options := strings.IndexByte(target.text, '?'); options >= 0 {
			end = options
		}
		start = strings.LastIndexByte(target.text[:end], '/') + 1
	}
	before := strings.Count(target.text[:start], string(hole))
	return sourceText{text: target.text[start:end], holes: target.holes[before : before+strings.Count(target.text[start:end], string(hole))], line: target.line}
}

func (o *origins) targetGap(script *shellScript, word sourceText) string {
	for _, computed := range databasePart(word).holes {
		switch {
		case positional(computed.name), dispatchSetting.MatchString(computed.name), computed.name == brokerDatabase:
			continue
		case computed.script == nil:
			return "an archive restored to the database that " + shortened(computed.name) + " gives"
		case computed.output != nil:
			if gap := o.outputsGap(script, computed.output); gap != "" {
				return gap
			}
			continue
		}
		leave, entered := o.enter("target", script, computed.function, computed.name)
		if !entered {
			return ""
		}
		defer leave()
		bindings := o.bindings(script, computed.function, computed.name)
		if len(bindings) == 0 {
			return "an archive restored to the database " + computed.name + ", which nothing here names"
		}
		for _, binding := range bindings {
			if binding.unknown != "" {
				return binding.unknown
			}
			if gap := o.targetGap(script, binding.text); gap != "" {
				return gap
			}
		}
	}
	return ""
}

func positional(name string) bool {
	return name == "@" || name == "*" || len(name) == 1 && name[0] >= '0' && name[0] <= '9'
}

const besideGap = " in "

func (o *origins) statementGap(text sourceText) string {
	quoted, at := false, 0
	whole := text.alone()
	named := relationGaps(text.text)
	for index := range len(text.text) {
		switch text.text[index] {
		case '\'':
			quoted = !quoted
		case hole:
			computed := text.holes[at]
			at++
			if quoted || named[index] || !whole && valuePlace(text.text, index) {
				continue
			}
			if gap := o.holeGap(computed, whole); gap != "" {
				if !whole && !strings.Contains(gap, besideGap) {
					gap += besideGap + strconv.Quote(strings.TrimSpace(strings.ReplaceAll(text.text[max(0, index-40):min(index+40, len(text.text))], string(hole), "…")))
				}
				return gap
			}
		}
	}
	return ""
}

var (
	beforeValue = regexp.MustCompile(`(?i)(?:[=<>+]|\|\||\b(?:rename\s+to|limit|offset|interval|in\s*\(|any\s*\(|values\s*\(|(?:database|role|user)(?:\s+if\s+(?:not\s+)?exists)?|owner(?:\s+to)?|template)|[\x00\d']\s*,)\s*["\\]*$`)
	afterValue  = regexp.MustCompile(`^["\\]*(?:\s|[),;:]|$)`)
)

var printedLine = regexp.MustCompile(`^\s*\\(?:warn|echo|qecho)\s`)

var rolePlace = regexp.MustCompile(`(?i)^\s*(?:(?:grant|revoke)\b.*\b(?:to|from)|set\s+(?:local\s+|session\s+)?role)\s+["\\]*$`)

func valuePlace(text string, at int) bool {
	start := strings.LastIndexAny(text[:at], ";\n") + 1
	if printedLine.MatchString(text[start:at]) || rolePlace.MatchString(text[start:at]) {
		return true
	}
	for start < at && isNamePart(text[at-1]) {
		at--
	}
	end := at
	for end < len(text) && isNamePart(text[end]) {
		end++
	}
	return !(text[at] >= '0' && text[at] <= '9') && beforeValue.MatchString(text[start:at]) && afterValue.MatchString(text[end:])
}

func isNamePart(char byte) bool {
	return char == hole || char == '_' || char == '-' || char >= '0' && char <= '9' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
}

func relationGaps(text string) map[int]bool {
	found := map[int]bool{}
	for _, match := range openRelation.FindAllStringSubmatchIndex(strings.ToLower(text), -1) {
		for index := match[4]; index < match[5]; index++ {
			if text[index] == hole {
				found[index] = true
			}
		}
	}
	return found
}

func (o *origins) holeGap(computed sourceHole, whole bool) string {
	script := computed.script
	switch {
	case computed.number:
		return ""
	case computed.output != nil:
		return o.outputsGap(script, computed.output)
	case script == nil && computed.program != nil && computed.program.language == "yaml":
		return "the expression " + computed.name
	case script == nil:
		return o.expressionGap(computed, whole)
	case computed.name == "":
		return "a variable that the script names with another"
	}
	leave, entered := o.enter("statement", script, computed.function, computed.name)
	if !entered {
		return ""
	}
	defer leave()
	if positional(computed.name) {
		if computed.function == "" {
			if whole {
				return ""
			}
			return "an argument that is a part of a statement"
		}
		for _, word := range o.operands(script, computed.function, computed.name) {
			if gap := o.statementGap(word); gap != "" {
				return gap
			}
		}
		return ""
	}
	bindings := o.bindings(script, computed.function, computed.name)
	if len(bindings) == 0 {
		return "the setting " + computed.name + ", which nothing here writes"
	}
	for _, other := range computed.also {
		bindings = append(bindings, shellBinding{text: other})
	}
	for _, binding := range bindings {
		if binding.unknown != "" {
			if binding.input == nil || o.inputGap(script, binding.input) != "" {
				return binding.unknown
			}
			continue
		}
		if gap := o.statementGap(binding.text); gap != "" {
			return gap
		}
	}
	return ""
}

func (o *origins) outputsGap(script *shellScript, calls []*shellCall) string {
	for _, call := range calls {
		if gap := o.outputGap(script, call); gap != "" {
			return gap
		}
	}
	return ""
}

var quietCommands = map[string]bool{
	"[": true, "[[": true, "test": true, ":": true, "true": true, "false": true, "cd": true, "set": true, "local": true, "export": true, "return": true, "exit": true,
	"shift": true, "trap": true, "mkdir": true, "rm": true, "chmod": true, "wait": true, "kill": true, "sleep": true, "break": true, "continue": true, "unset": true, "shopt": true, "umask": true,
}

var plainCommands = map[string]bool{
	"pwd": true, "date": true, "mktemp": true, "openssl": true, "od": true, "basename": true, "dirname": true, "hostname": true, "id": true, "uname": true, "wc": true, "nproc": true,
	"sha256sum": true, "realpath": true, "readlink": true, "seq": true, "uuidgen": true, "stat": true, "du": true,
}

var textFilters = map[string]bool{
	"cat": true, "sed": true, "tr": true, "grep": true, "sort": true, "uniq": true, "head": true, "tail": true, "cut": true, "tee": true, "envsubst": true, "awk": true, "paste": true,
}

func (o *origins) outputGap(script *shellScript, call *shellCall) string {
	name := call.name()
	switch {
	case quietCommands[name], plainCommands[name], name == "pg_restore", name == "pg_dump":
		return ""
	case name == "echo" || name == "printf":
		for _, word := range call.words[1:] {
			if gap := o.statementGap(word); gap != "" {
				return gap
			}
		}
		return ""
	case textFilters[name]:
		read := false
		for index, word := range call.words[1:] {
			if strings.HasPrefix(word.text, "-") {
				continue
			}
			if name == "cat" || (name == "head" || name == "tail" || name == "sort") && index == len(call.words)-2 && !digits.MatchString(word.text) {
				read = true
				if gap := o.fileGap(script, word); gap != "" {
					return gap
				}
			} else if gap := o.statementGap(word); gap != "" {
				return gap
			}
		}
		if read {
			return ""
		}
		return o.inputGap(script, call.input)
	}
	for _, other := range o.scope(script) {
		if written, ok := other.functions[name]; ok && len(call.words[0].holes) == 0 {
			leave, entered := o.enter("output", script, name, "")
			if !entered {
				return ""
			}
			defer leave()
			return o.outputsGap(other, written)
		}
	}
	for _, word := range call.words {
		if o.program(word) {
			return ""
		}
	}
	if name == "" {
		return "the output of a command that the script computes"
	}
	return "the output of " + name
}

var digits = regexp.MustCompile(`^[0-9]+$`)

func (o *origins) program(word sourceText) bool {
	name := o.find(word)
	if name == "" && word.alone() && word.holes[0].script != nil {
		bindings := o.bindings(word.holes[0].script, word.holes[0].function, word.holes[0].name)
		return len(bindings) != 0 && !slices.ContainsFunc(bindings, func(binding shellBinding) bool {
			return binding.unknown != "" || binding.text.alone() || !o.program(binding.text)
		})
	}
	return name != "" && o.files[name].language != "sql" && o.files[name].language != "document"
}

func (o *origins) find(word sourceText) string {
	text := word.text[strings.LastIndexByte(word.text, hole)+1:]
	text = strings.TrimPrefix(strings.TrimPrefix(text, "./"), "/")
	for strings.HasPrefix(text, "../") {
		text = strings.TrimPrefix(text, "../")
	}
	if text == "" || !strings.Contains(path.Base(text), ".") {
		return ""
	}
	if o.files[text] != nil {
		return text
	}
	for _, candidate := range o.bases[path.Base(text)] {
		if strings.HasSuffix(candidate, "/"+text) {
			return candidate
		}
	}
	return ""
}

func (o *origins) inputGap(script *shellScript, input *shellInput) string {
	switch {
	case input == nil:
		return ""
	case input.text != nil:
		return o.statementGap(*input.text)
	case input.file != nil:
		return o.fileGap(script, *input.file)
	}
	return o.outputsGap(script, input.from)
}

var placeholderPath = regexp.MustCompile(`<[^<>]+>`)

func (o *origins) fileGap(script *shellScript, word sourceText) string {
	text := word.text
	if len(word.holes) == 0 && (text == "-" || text == "/dev/stdin" || text == "/dev/null" || placeholderPath.MatchString(text)) || o.find(word) != "" {
		return ""
	}
	if word.alone() && word.holes[0].script == nil {
		return o.expressionFile(word.holes[0])
	}
	if word.alone() {
		computed := word.holes[0]
		script = computed.script
		if computed.output != nil {
			if computed.path {
				return o.outputsGap(script, computed.output)
			}
			return "a file whose path a command gives"
		}
		if positional(computed.name) {
			if computed.function == "" {
				return ""
			}
			leave, entered := o.enter("file", script, computed.function, computed.name)
			if !entered {
				return ""
			}
			defer leave()
			for _, given := range o.operands(script, computed.function, computed.name) {
				if gap := o.fileGap(script, given); gap != "" {
					return gap
				}
			}
			return ""
		}
	}
	return o.writtenGap(script, word)
}

var readOnlyCommands = map[string]bool{
	"cat": true, "rm": true, "wc": true, "grep": true, "chmod": true, "[": true, "[[": true, "test": true, "head": true, "tail": true, "ls": true, "stat": true, "shred": true,
	"sha256sum": true, "cmp": true, "diff": true, "jq": true, "echo": true, "printf": true, "touch": true, "psql": true, "mktemp": true, "trap": true, "du": true, "awk": true, "sort": true,
}

func (o *origins) writtenGap(script *shellScript, file sourceText) string {
	leave, entered := o.enter("written", script, spelled(file), "")
	if !entered {
		return ""
	}
	defer leave()
	name := spelled(file)
	gap, written := o.writers(script, name)
	if gap != "" {
		return gap
	}
	if file.alone() && file.holes[0].name != "" {
		for _, binding := range o.bindings(script, file.holes[0].function, file.holes[0].name) {
			if binding.unknown != "" {
				return binding.unknown
			}
			if made := binding.text; len(made.holes) == 1 && made.alone() && made.holes[0].output != nil {
				continue
			}
			if gap := o.fileGap(script, binding.text); gap != "" {
				if path, exact := binding.text.exact(); exact && written {
					if _, known := o.writers(script, path); !known {
						continue
					}
				}
				return gap
			}
			written = true
		}
	}
	if !written {
		return "the file " + strings.ReplaceAll(file.text, string(hole), "…") + ", which nothing here writes"
	}
	return ""
}

func (o *origins) writers(script *shellScript, name string) (gap string, written bool) {
	for _, other := range o.scope(script) {
		for _, call := range other.calls {
			for _, target := range call.files {
				if spelled(target) == name {
					written = true
					if gap := o.outputGap(other, call); gap != "" {
						return gap, true
					}
				}
			}
			for index, word := range call.words {
				if index == 0 || spelled(word) != name && !strings.HasSuffix(spelled(word), "="+name) || readOnlyCommands[call.name()] {
					continue
				}
				switch command := call.name(); {
				case command == "pg_restore" || command == "pg_dump":
					output, held := optionValue(call.words, "-f", "--file")
					written = written || held && spelled(output) == name
				case command == "tee":
					written = true
					if gap := o.inputGap(other, call.input); gap != "" {
						return gap, true
					}
				case (command == "cp" || command == "mv" || command == "install") && index == len(call.words)-1:
					written = true
					if gap := o.fileGap(other, call.words[index-1]); gap != "" {
						return gap, true
					}
				case slices.ContainsFunc(call.words, o.program):
					written = true
				case command == "cp" || command == "mv":
				default:
					if o.function(other, command) {
						continue
					}
					return fmt.Sprintf("a file that %s can write", command), true
				}
			}
		}
	}
	return "", written
}

func archive(call *shellCall) bool { return call.name() == "pg_restore" || call.name() == "pg_dump" }

func (o *origins) archived(script *shellScript, call *shellCall, files []sourceText) bool {
	if call.input != nil && slices.ContainsFunc(call.input.from, archive) {
		return true
	}
	for _, other := range o.scope(script) {
		for _, from := range other.calls {
			if output, held := optionValue(from.words, "-f", "--file"); held && archive(from) && slices.ContainsFunc(files, func(file sourceText) bool { return spelled(file) == spelled(output) }) {
				return true
			}
		}
	}
	return false
}

func (o *origins) function(script *shellScript, name string) bool {
	return slices.ContainsFunc(o.scope(script), func(other *shellScript) bool { _, ok := other.functions[name]; return ok })
}

func spelled(text sourceText) string {
	var written strings.Builder
	at := 0
	for index := range len(text.text) {
		if text.text[index] != hole {
			written.WriteByte(text.text[index])
			continue
		}
		computed := text.holes[at]
		at++
		written.WriteString("${" + computed.name)
		if positional(computed.name) {
			written.WriteString("@" + computed.function)
		}
		written.WriteByte('}')
	}
	return written.String()
}

func (o *origins) nameGap(computed sourceHole, column bool) string {
	script := computed.script
	switch {
	case computed.number:
		return ""
	case computed.output != nil:
		if catalogRead(computed.output) {
			return ""
		}
		return "a name that a command gives"
	case script == nil:
		return o.expressionName(computed)
	case computed.name == "":
		return "a name in a variable that the script names with another"
	}
	leave, entered := o.enter("name", script, computed.function, computed.name)
	if !entered {
		return ""
	}
	defer leave()
	var bindings []shellBinding
	if positional(computed.name) {
		if computed.function == "" {
			return "a name that an argument gives"
		}
		for _, word := range o.operands(script, computed.function, computed.name) {
			bindings = append(bindings, shellBinding{text: word})
		}
	} else if bindings = o.bindings(script, computed.function, computed.name); len(bindings) == 0 {
		return "a name in the setting " + computed.name + ", which nothing here writes"
	}
	for _, other := range computed.also {
		bindings = append(bindings, shellBinding{text: other})
	}
	for _, binding := range bindings {
		if binding.unknown != "" {
			if slices.Contains(o.readNames(binding.input), "*") {
				return "a name in " + binding.unknown
			}
			continue
		}
		text := binding.text
		text.text = strings.TrimPrefix(strings.Trim(text.text, `" `), "public.")
		switch {
		case len(text.holes) == 0:
		case column && strings.ContainsAny(text.text, " =("):
			if gap := o.statementGap(text); gap != "" {
				return gap
			}
		case text.alone():
			if gap := o.nameGap(text.holes[0], column); gap != "" {
				return gap
			}
		default:
			return "a name that the script joins from parts"
		}
	}
	return ""
}

func (o *origins) readNames(input *shellInput) []string {
	switch {
	case input == nil:
	case input.text != nil:
		var parts []string
		for _, text := range o.spell(*input.text, 1) {
			parts = append(parts, strings.FieldsFunc(text, func(char rune) bool { return !isNamePart(byte(min(char, 127))) && char != '*' && char != '.' })...)
		}
		return parts
	case input.file != nil && input.file.alone() && catalogRead(input.file.holes[0].output), input.from != nil && catalogRead(input.from):
		return nil
	}
	return []string{"*"}
}

var catalogQuery = regexp.MustCompile(`(?is)^\s*select\s+(distinct\s+)?((c|t|n)\.)?(relname|tablename|table_name)(::text)?\s+from\s+(pg_catalog\.)?(pg_class|pg_tables|information_schema\.tables)\b`)

func catalogRead(calls []*shellCall) bool {
	return len(calls) == 1 && calls[0].name() == "psql" && slices.ContainsFunc(calls[0].words, func(word sourceText) bool { return catalogQuery.MatchString(word.text) })
}
