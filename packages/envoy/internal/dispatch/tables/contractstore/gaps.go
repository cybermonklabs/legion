package contractstore

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// sourceGap is a place where a name or a statement can come from elsewhere than the text of the tree.
type sourceGap struct {
	source, reason string
	line           int
	// name is the pattern of a name that is open, "" where a whole statement is, or any column.
	name   string
	column bool
	// statement is the text around an open column, where that text is a statement of its own.
	statement string
}

func (g sourceGap) reaches(change Change) bool {
	target := change.Table
	if g.column {
		if target = change.Column; target == "" || g.statement != "" && !strings.Contains(g.statement, strings.ToLower(change.Table)) {
			return false
		}
	}
	target = strings.ToLower(target)
	known, _, _ := strings.Cut(g.name, "*")
	return g.name == "" || matchesGlob(g.name, target) || strings.HasPrefix(known, target)
}

const relationPlaces = `(?:from|join|into|update|table|truncate|copy|vacuum)`

var (
	openRelation  = regexp.MustCompile(`\b(` + relationPlaces + `)(?:\s*\([^()]*\))?(?:\s+(?:only|table|if\s+(?:not\s+)?exists|full|freeze|verbose|analyze|concurrently|lateral))*\s+["'\\]*([\w$."\\]*\x00[\w$."\\\x00]*)`)
	openClass     = regexp.MustCompile(`'([^'\x00]*\x00[^']*)'\s*::\s*(?:pg_catalog\.)?regclass|to_regclass\(\s*'([^'\x00]*\x00[^']*)'|regclass\s*'([^'\x00]*\x00[^']*)'|(\x00)\s*::\s*(?:pg_catalog\.)?regclass|\b(?:grant|revoke)\b[^;\x00]*\bon\s+(?:table\s+)?["\\]*([\w$."\\]*\x00[\w$."\\\x00]*)`)
	openColumn    = regexp.MustCompile(`\b(?:select(?:\s+distinct)?|set|by|where|returning|and|or)\s+["\\]*(?:[a-z_]+\.)?(\x00)["\\]*\s*(?:=|,|from\b|is\b|in\b|;|$)|\(\s*(\x00)\s*(?:,[^()]*)?\)\s*values|,\s*(\x00)\s+from\b|^\s*(\x00)\s+from\s+[a-z_."\x00]+(?:\s+(?:as\s+)?[a-z_]+)?\s*(?:$|[,;)]|\b(?:where|join|left|right|inner|full|cross|natural|group|order|limit|offset|union|having|for|window|on|using|tablesample)\b)`)
	openVariable  = regexp.MustCompile(`\b(?:(` + relationPlaces + `)|select|set|by|where)\s+(:"?[a-z_][a-z0-9_]*"?)`)
	storedQuery   = regexp.MustCompile(`\bexecute\s+(?:immediate\s+)?([a-z_][a-z0-9_.]*)\s*(\(|;|into\b|using\b|$)`)
	runsRows      = regexp.MustCompile(`([^;\\]*)\\gexec`)
	writesQuery   = regexp.MustCompile(`\b(format|concat|pg_get_[a-z]+)\s*\(|'[^']*'\s*\|\|`)
	statementVerb = regexp.MustCompile(`\b(select|insert|update|delete|copy|truncate|drop|alter|create|vacuum|lock|merge|analyze|reindex|refresh)\b`)
	valueFrom     = regexp.MustCompile(`(?:\b(?:extract|substring|trim|overlay|position)\s*\([^()]*|\bdistinct\s+)$`)
	catalogFrom   = regexp.MustCompile(`\b(?:from|join)\s+(?:lateral\s+)?([a-z_."]+)`)
)

// gaps lists where the sources that the search covers leave something open.
func (t *sourceTree) gaps(judged Judged) []sourceGap {
	origin := t.origins()
	var gaps []sourceGap
	for _, file := range t.searched() {
		if file.foreign {
			continue
		}
		t.other(origin, file)
		if file.language == "binary" {
			if file.reader != "" && file.sealed {
				gaps = append(gaps, sourceGap{source: file.name, line: 1, reason: "a packed file, which can hold any name and which " + file.reader + " reads", name: "*"})
			}
			continue
		}
		for _, text := range file.texts {
			if text.part || len(file.other) != 0 && file.other[text.place()] {
				continue
			}
			if open := openPlaces(origin, file, text); len(open) != 0 && (file.language != "go" || !judged.Sites[fmt.Sprintf("%s:%d", file.name, text.line)] && !text.judged(judged.Texts)) {
				gaps = append(gaps, open...)
			}
		}
		for _, script := range file.scripts {
			gaps = append(gaps, clientGaps(origin, file, script)...)
		}
		gaps = append(gaps, driverGaps(origin, file)...)
	}
	slices.SortFunc(gaps, func(a, b sourceGap) int {
		if n := strings.Compare(a.source, b.source); n != 0 {
			return n
		}
		if a.line != b.line {
			return a.line - b.line
		}
		return strings.Compare(a.reason+a.name, b.reason+b.name)
	})
	return slices.Compact(gaps)
}

func (t *sourceTree) origins() *origins {
	origin := &origins{files: t.files, bases: map[string][]string{}, scripts: map[string][]*shellScript{}, seen: map[string]bool{}, searched: t.searched(), inputs: map[*shellCall]string{}, calls: map[string][]scopedCall{}, spelled: map[string][]string{}}
	for _, name := range t.names {
		if t.files[name].exclusion != "test" {
			base := name[strings.LastIndexByte(name, '/')+1:]
			origin.bases[base] = append(origin.bases[base], name)
		}
	}
	sourced := map[string][]string{}
	for _, name := range t.names {
		if file := t.files[name]; file.language == "shell" && len(file.scripts) != 0 {
			for _, call := range file.scripts[0].calls {
				if command := call.name(); (command == "." || command == "source") && len(call.words) > 1 {
					if library := origin.find(call.words[1]); library != "" && library != name && len(t.files[library].scripts) != 0 {
						sourced[name] = append(sourced[name], library)
					}
				}
			}
		}
	}
	origin.share(sourced)
	return origin
}

func (text sourceText) holeAt(index int) sourceHole {
	return text.holes[strings.Count(text.text[:index], string(hole))]
}

// judged reports a text of Go whose known pieces all are in statements that the Go reader judged.
func (text sourceText) judged(statements string) bool {
	worded := false
	for piece := range strings.SplitSeq(text.text, string(hole)) {
		if !strings.Contains(statements, piece) {
			return false
		}
		worded = worded || strings.ContainsFunc(piece, unicode.IsLetter)
	}
	return worded
}

// statementWords are the words of which each statement that names a relation has one.
var statementWords = []string{"from", "where", "select", "insert", "update", "delete", "copy", "truncate", "drop", "alter", "create", "vacuum", "lock", "merge", "analyze", "reindex", "refresh", "regclass", "gexec", "execute", "grant", "revoke"}

var (
	// aStatement is SQL that names a relation, or leaves the name open.
	aStatement = regexp.MustCompile(`\bselect\b[^;]*[^-\w]from\b|\binsert\s+into\b|\bdelete\s+from\b|\bupdate\b[^;]*\bset\b|\bcopy\b[^;]*\b(?:from|to)\b|\b(?:truncate|vacuum|reindex)\s|\b(?:drop|alter|create|lock|refresh)\s+(?:unique\s+|materialized\s+)?(?:table|index|view|trigger|sequence)\b|\bmerge\s+into\b|\bfrom\s+[a-z_."]+(?:\s+[a-z_]+)?\s+(?:where|join|limit|order\s+by|group\s+by)\b|regclass`)
	// fullStatement is a text that starts with a statement and names its relations itself.
	fullStatement = regexp.MustCompile(`^\s*(?:with\b[^;]*|select\b[^;]*\bfrom|insert\s+into|delete\s+from|update\b[^;]*\bset)\s+[a-z_"$]`)
	// aSentence is a word of a statement as prose writes it.
	aSentence = regexp.MustCompile(`\b(?:Select|Update|Insert|Delete|From|Into|Copy|Table|Join|Set|Where|Merge|Truncate|Drop|Create|Alter|Lock|Vacuum|Analyze|Refresh)\b`)
)

// queries reports a text that can be SQL: it is a statement, or it is a part of one in a source that
// holds statements.
func (f *sourceFile) queries(text, lower string) bool {
	if strings.HasSuffix(f.name, ".tsx") && !databaseDriver.MatchString(f.text) {
		return false
	}
	if aStatement.MatchString(lower) {
		return true
	}
	if aSentence.MatchString(text) {
		return false
	}
	if f.sql == nil {
		held := len(f.scripts) != 0 || f.language == "sql" || slices.ContainsFunc(f.texts, func(other sourceText) bool { return aStatement.MatchString(strings.ToLower(other.text)) })
		f.sql = &held
	}
	return *f.sql
}

// openPlaces lists the names that a statement leaves open.
func openPlaces(origin *origins, file *sourceFile, text sourceText) []sourceGap {
	if len(text.holes) == 0 && !strings.ContainsAny(text.text, ":\\$") {
		return nil
	}
	lower := strings.ToLower(text.text)
	if !slices.ContainsFunc(statementWords, func(word string) bool { return strings.Contains(lower, word) }) {
		return nil
	}
	var gaps []sourceGap
	line := func(at int) int { return text.line + strings.Count(lower[:at], "\n") }
	if gap, at := storedGap(lower); gap != "" {
		gaps = append(gaps, sourceGap{source: file.name, line: line(at), reason: gap})
	}
	places := append(textPlaces(lower, string(hole), openRelation, openClass, openColumn), textPlaces(lower, " :", openVariable)...)
	places = slices.DeleteFunc(places, func(place textPlace) bool {
		return place.pattern != openClass && !startsStatement(lower, place.match[0], place.match[1])
	})
	if len(places) == 0 || !file.queries(text.text, lower) {
		return gaps
	}
	whole := ""
	if fullStatement.MatchString(lower) {
		whole = lower
	}
	for _, place := range places {
		match := place.match
		before := lower[strings.LastIndexByte(lower[:match[0]], ';')+1 : match[0]]
		switch place.pattern {
		case openVariable:
			gaps = append(gaps, sourceGap{source: file.name, line: line(match[4]), reason: "a name in the psql variable " + lower[match[4]:match[5]], name: "*", column: match[2] < 0})
			continue
		case openRelation:
			if word := lower[match[2]:match[3]]; !statementVerb.MatchString(before+word) || word == "from" && valueFrom.MatchString(before) {
				continue
			}
			match = []int{match[4], match[5]}
		case openColumn:
			if whole != "" && !statementVerb.MatchString(before+lower[match[0]:match[1]]) {
				continue
			}
			match = match[2:]
		default:
			match = match[2:]
		}
		for group := 0; group < len(match); group += 2 {
			if match[group] >= 0 {
				for _, gap := range openNames(origin, text, lower, match[group], match[group+1], place.pattern == openColumn) {
					gap.source, gap.line = file.name, line(match[group])
					if gap.column {
						gap.statement = whole
					}
					gaps = append(gaps, gap)
				}
			}
		}
	}
	return gaps
}

// openNames says why the name at a place of a statement is not known, once for each name that the
// source can put there. A name that one string writes whole is the search's to find.
func openNames(origin *origins, text sourceText, lower string, start, end int, column bool) []sourceGap {
	before := strings.Count(lower[:start], string(hole))
	place := sourceText{text: strings.TrimPrefix(strings.ReplaceAll(strings.Trim(lower[start:end], `"\`), `"`, ""), "public.")}
	place.holes = text.holes[before : before+strings.Count(place.text, string(hole))]
	computed := place.holes[0]
	reason := "a name that the source joins from parts"
	switch {
	case formatGap(computed) && strings.Trim(place.text, string(hole)+".") == "":
		from := strings.LastIndexByte(lower[:start], ';') + 1
		to := len(lower)
		if next := strings.IndexByte(lower[end:], ';'); next >= 0 {
			to = end + next
		}
		if !column && (catalogStatement(lower[from:to]) || catalogStatement(lower)) {
			return nil
		}
		reason = "a name that a format of SQL computes"
	case place.alone():
		if reason = origin.nameGap(computed, column); reason == "" {
			return nil
		}
	}
	var gaps []sourceGap
	for _, name := range origin.spell(place, 0) {
		gaps = append(gaps, sourceGap{reason: reason, name: strings.TrimPrefix(strings.ToLower(name), "public."), column: column})
	}
	return gaps
}

type textPlace struct {
	pattern *regexp.Regexp
	match   []int
}

const (
	reachBefore = 300
	reachAfter  = 120
)

// textPlaces finds each match of the patterns close to a mark. Each pattern needs the mark, so the
// rest of a long text is not read.
func textPlaces(lower, mark string, patterns ...*regexp.Regexp) []textPlace {
	var places []textPlace
	for at := strings.Index(lower, mark); at >= 0; {
		start := max(at-reachBefore, 0)
		if start > 0 {
			start += max(strings.IndexAny(lower[start:at], " \n\t("), 0)
		}
		end := at + len(mark)
		for {
			next := strings.Index(lower[end:min(end+reachAfter, len(lower))], mark)
			if next < 0 {
				break
			}
			end += next + len(mark)
		}
		last := min(end+reachAfter, len(lower))
		for _, pattern := range patterns {
			for _, match := range pattern.FindAllStringSubmatchIndex(lower[start:last], -1) {
				for index := range match {
					if match[index] >= 0 {
						match[index] += start
					}
				}
				places = append(places, textPlace{pattern, match})
			}
		}
		next := strings.Index(lower[end:], mark)
		if next < 0 {
			break
		}
		at = end + next
	}
	return places
}

var (
	statementStart = regexp.MustCompile(`^[\s"'\\()]*(?:\x00["'\\]*\s+)?(?:with|select|insert|update|delete|copy|truncate|drop|alter|create|vacuum|lock|merge|analyze|reindex|refresh|do|explain|begin|end|declare|set|for|if|execute|perform|return|from|left|right|inner|full|cross|join|where|and|or|union|order|group|on|into|values|table|using|returning|as|else|then|loop|language|exists|not|--|/\*|,|\x00\s*[,=<>|])(?:[^a-z_]|$)`)
	statementLine  = regexp.MustCompile(`(?m)^[ \t"'\\()]*(?:with|select|insert\s+into|update|delete\s+from|copy|truncate|drop|alter|create|vacuum|lock|merge|analyze|reindex|refresh|do|begin)\s`)
	innerQuery     = regexp.MustCompile(`[("'=]\s*(?:select|with|insert|update|delete|copy|truncate|drop|alter|create|vacuum)\s`)
	databaseWork   = regexp.MustCompile(`^[\s"'\\]*(?:create|drop|alter)\s+(?:database|role|user)\b`)
)

// startsStatement reports a place in a statement, or in a part of one, and not in a sentence that
// only uses such words.
func startsStatement(lower string, at, end int) bool {
	start := strings.LastIndexByte(lower[:at], ';') + 1
	if databaseWork.MatchString(lower[start:]) {
		return false
	}
	return statementStart.MatchString(lower[start:]) || innerQuery.MatchString(lower[start:end]) || statementLine.MatchString(lower[start:end])
}

// storedGap finds a statement that a database holds, which a text runs without writing it.
func storedGap(lower string) (string, int) {
	if strings.Contains(lower, "$$") || strings.Contains(lower, "plpgsql") {
		for _, match := range storedQuery.FindAllStringSubmatchIndex(lower, -1) {
			name := lower[match[2]:match[3]]
			if lower[match[4]:match[5]] == "(" || name == "function" || name == "procedure" || name == "on" {
				continue
			}
			made := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\s*(?::=|=)\s*(?:format\s*\(|'|concat)|for\s+` + regexp.QuoteMeta(name) + `\s+in\s+select\s+format\s*\(`)
			if !made.MatchString(lower) {
				return "a statement that the database holds in " + name, match[0]
			}
		}
	}
	if !strings.Contains(lower, `\gexec`) {
		return "", 0
	}
	for _, match := range runsRows.FindAllStringSubmatchIndex(lower, -1) {
		if !writesQuery.MatchString(lower[match[2]:match[3]]) {
			return "statements that the rows of a query hold", match[3]
		}
	}
	return "", 0
}

// formatGap reports a gap of SQL's own format function.
func formatGap(computed sourceHole) bool {
	return computed.script == nil && slices.Contains([]string{"I", "s", "", "%"}, computed.name)
}

// catalogStatement reports a text of SQL that reads only the catalogs and what it defines itself.
func catalogStatement(lower string) bool {
	found := false
	for _, match := range catalogFrom.FindAllStringSubmatch(lower, -1) {
		name := strings.Trim(match[1], `"`)
		switch {
		case strings.HasPrefix(name, "pg_"), strings.HasPrefix(name, "information_schema."):
			found = true
		case strings.Contains(lower, name+" as ("), strings.HasPrefix(name, "unnest"), strings.HasPrefix(name, "public."), strings.HasPrefix(name, "generate_series"):
		default:
			return false
		}
	}
	return found
}

// brokerDatabase is the setting that names the secrets broker's own database.
const brokerDatabase = "BROKER_DATABASE_URL"

// other marks the statements that a script gives to the database of another product. Only the
// product's own setting, which no source here writes, shows that database.
func (t *sourceTree) other(origin *origins, file *sourceFile) {
	file.other = map[string]bool{}
	for _, script := range file.scripts {
		for _, call := range script.calls {
			if call.name() == "jq" || origin.prints(script, call) {
				for _, word := range call.words {
					file.other[word.place()] = true
				}
			}
		}
		for _, client := range clientCalls(origin, script) {
			if client.client != "psql" || !slices.ContainsFunc(client.words, func(word sourceText) bool {
				return word.alone() && word.holes[0].name == brokerDatabase && word.holes[0].script != nil && len(origin.bindings(word.holes[0].script, word.holes[0].function, brokerDatabase)) == 0
			}) {
				continue
			}
			for _, word := range client.words {
				file.other[word.place()] = true
			}
			if input := client.call.input; input != nil && input.text != nil {
				file.other[input.text.place()] = true
			}
		}
	}
}

// prints reports a call of a function that only writes its arguments to the standard error.
func (o *origins) prints(script *shellScript, call *shellCall) bool {
	name := call.name()
	for _, other := range o.scope(script) {
		if _, held := other.functions[name]; !held {
			continue
		}
		leave, entered := o.enter("prints", script, name, "")
		if !entered {
			return true
		}
		defer leave()
		return !slices.ContainsFunc(other.calls, func(inner *shellCall) bool {
			return inner.function == name && !inner.message && !quietCommands[inner.name()] && !o.prints(other, inner)
		})
	}
	return false
}

func (text sourceText) place() string { return fmt.Sprintf("%d:%s", text.line, text.text) }

type clientCall struct {
	client string
	call   *shellCall
	words  []sourceText
}

var clientNames = []string{"psql", "pg_dump", "pg_dumpall", "pg_restore", "pgbench"}

// clientCalls finds the clients that a script starts, behind any command that runs another.
func clientCalls(origin *origins, script *shellScript) []clientCall {
	var found []clientCall
	for _, call := range script.calls {
		name := call.name()
		if name == "echo" || name == "printf" || name == "command" || name == "require_commands" || name == "type" || name == "which" || name == "grep" {
			continue
		}
		for index, word := range call.words {
			client := commandName(word)
			if !slices.Contains(clientNames, client) || strings.ContainsAny(word.text, " \n") {
				if index != 0 || !word.alone() || word.holes[0].script == nil {
					continue
				}
				client = ""
				for _, binding := range origin.bindings(word.holes[0].script, word.holes[0].function, word.holes[0].name) {
					if part := commandName(binding.text); slices.Contains(clientNames, part) {
						client = part
					}
				}
				if client == "" {
					continue
				}
			}
			for _, words := range expanded(origin, script, call, call.words[index+1:], 0) {
				found = append(found, clientCall{client, call, words})
			}
			break
		}
	}
	return found
}

// expanded lists the arguments of a call, once for each call of the function that passes its own on.
func expanded(origin *origins, script *shellScript, call *shellCall, words []sourceText, depth int) [][]sourceText {
	at := slices.IndexFunc(words, func(word sourceText) bool {
		return word.alone() && word.holes[0].script != nil && word.holes[0].name == "@"
	})
	if at < 0 || call.function == "" || depth > 4 {
		return [][]sourceText{words}
	}
	var all [][]sourceText
	for _, caller := range origin.invoked(script, call.function) {
		for _, given := range expanded(origin, caller.script, caller.call, caller.call.words[1:], depth+1) {
			all = append(all, slices.Concat(words[:at], given, words[at+1:]))
		}
	}
	return all
}

// clientGaps says for each client of a script which of its SQL is not known.
func clientGaps(origin *origins, file *sourceFile, script *shellScript) []sourceGap {
	var gaps []sourceGap
	add := func(line int, reason string) {
		if reason != "" {
			gaps = append(gaps, sourceGap{source: file.name, line: line, reason: reason})
		}
	}
	for _, client := range clientCalls(origin, script) {
		switch client.client {
		case "psql", "pgbench":
			commands, files := clientInputs(client.words)
			for _, command := range commands {
				add(client.call.line, origin.statementGap(command))
				add(client.call.line, metaGap(origin, command))
			}
			for _, input := range files {
				if text, exact := input.exact(); exact && text == "-" {
					add(client.call.line, callerInput(origin, script, client.call))
				} else {
					add(client.call.line, origin.fileGap(script, input))
				}
			}
			if len(commands)+len(files) == 0 {
				add(client.call.line, callerInput(origin, script, client.call))
			}
		case "pg_dump", "pg_restore":
			for index, word := range client.words {
				value, option := strings.CutPrefix(word.text, "--table=")
				if !option && index > 0 && (client.words[index-1].text == "-t" || client.words[index-1].text == "--table") {
					value, option = word.text, true
				}
				if option && strings.IndexByte(value, hole) >= 0 {
					add(client.call.line, origin.nameGap(word.holes[len(word.holes)-1], false))
				}
			}
		}
	}
	for _, call := range script.calls {
		add(call.line, unknownProgram(origin, call))
	}
	return gaps
}

// callerInput follows the standard input of a client to the callers of its function.
func callerInput(origin *origins, script *shellScript, call *shellCall) string {
	if known, ok := origin.inputs[call]; ok {
		return known
	}
	origin.inputs[call] = ""
	gap := ""
	if call.input != nil || call.function == "" {
		gap = origin.inputGap(script, call.input)
	} else {
		for _, caller := range origin.invoked(script, call.function) {
			if gap = callerInput(origin, caller.script, caller.call); gap != "" {
				break
			}
		}
	}
	origin.inputs[call] = gap
	return gap
}

var included = regexp.MustCompile(`(?m)^\s*\\(?:i|ir|include|include_relative)\s+(\S+)`)

// metaGap says why a file that a psql script includes is not known.
func metaGap(origin *origins, text sourceText) string {
	for _, match := range included.FindAllStringSubmatch(text.text, -1) {
		if name := strings.Trim(match[1], "'"); origin.find(sourceText{text: name}) == "" {
			return "the file " + name + ", which nothing here writes"
		}
	}
	return ""
}

// clientInputs lists the statements and the files that a psql call names.
func clientInputs(words []sourceText) (commands, files []sourceText) {
	take := func(kind byte, word sourceText) {
		switch kind {
		case 'c':
			commands = append(commands, word)
		case 'f':
			files = append(files, word)
		}
	}
	for index := 0; index < len(words); index++ {
		word := words[index]
		text := word.text
		switch {
		case strings.HasPrefix(text, "--"):
			name, value, joined := strings.Cut(text, "=")
			kind := map[string]byte{"--command": 'c', "--file": 'f'}[name]
			if joined {
				take(kind, sourceText{text: value, holes: word.holes, line: word.line})
			} else if kind != 0 && index+1 < len(words) {
				index++
				take(kind, words[index])
			}
		case strings.HasPrefix(text, "-") && len(text) > 1:
			for offset := 1; offset < len(text); offset++ {
				if strings.IndexByte("cfvFRTPLodhpUtDSbMjC", text[offset]) < 0 || text[offset] == 't' || text[offset] == 'S' || text[offset] == 'b' {
					continue
				}
				if offset+1 < len(text) {
					take(text[offset], sourceText{text: text[offset+1:], holes: word.holes, line: word.line})
				} else if index+1 < len(words) {
					index++
					take(text[offset], words[index])
				}
				break
			}
		}
	}
	return commands, files
}

var (
	databaseAddress = regexp.MustCompile(`postgres(ql)?://`)
	databaseName    = regexp.MustCompile(`(?i)(database_?url|_dsn$|^dsn$|(^|_)pg_?url|(^|_)db_?url|postgres_url)`)
)

func (o *origins) carriesAddress(word sourceText) bool {
	if databaseAddress.MatchString(word.text) {
		return true
	}
	return slices.ContainsFunc(word.holes, func(computed sourceHole) bool {
		if computed.script == nil || !positional(computed.name) || computed.function == "" {
			return databaseName.MatchString(computed.name)
		}
		leave, entered := o.enter("address", computed.script, computed.function, computed.name)
		if !entered {
			return false
		}
		defer leave()
		return slices.ContainsFunc(o.operands(computed.script, computed.function, computed.name), o.carriesAddress)
	})
}

// unknownProgram says why a program that nothing names can run a text from elsewhere on a database.
func unknownProgram(origin *origins, call *shellCall) string {
	if len(call.words) == 0 || !call.words[0].alone() || call.words[0].holes[0].script == nil {
		return ""
	}
	computed := call.words[0].holes[0]
	if computed.name == "@" || computed.name == "*" {
		return ""
	}
	bindings := origin.bindings(computed.script, computed.function, computed.name)
	if positional(computed.name) && computed.function != "" {
		for _, given := range origin.operands(computed.script, computed.function, computed.name) {
			bindings = append(bindings, shellBinding{text: given})
		}
	}
	if len(bindings) != 0 && !slices.ContainsFunc(bindings, func(binding shellBinding) bool { return !namesProgram(binding.text) }) {
		return ""
	}
	if !slices.ContainsFunc(call.words[1:], origin.carriesAddress) && !slices.ContainsFunc(call.env, databaseName.MatchString) {
		return ""
	}
	for _, word := range call.words[1:] {
		if origin.carriesAddress(word) || len(word.holes) == 0 {
			continue
		}
		if gap := origin.statementGap(word); gap != "" {
			return "a program that nothing names gets a database address and " + gap
		}
	}
	return ""
}

// namesProgram reports a text that says which program it is: by its own last part, by the default of
// a setting, or by the one word that a search for the program gets.
func namesProgram(text sourceText) bool {
	if commandName(text) != "" {
		return true
	}
	if !text.alone() {
		return false
	}
	if also := text.holes[0].also; len(also) != 0 {
		return !slices.ContainsFunc(also, func(other sourceText) bool { return !namesProgram(other) })
	}
	output := text.holes[0].output
	if len(output) != 1 || len(output[0].words) < 2 {
		return false
	}
	_, exact := output[0].words[len(output[0].words)-1].exact()
	return exact && (len(output[0].words) == 2 || slices.Contains([]string{"command", "which", "type"}, output[0].name()))
}

// lists reads the client commands that a program gives as a list of arguments.
func (f *sourceFile) lists() []*shellCall {
	var calls []*shellCall
	for index, part := range f.tokens {
		if !part.string || !slices.Contains(clientNames, part.value[strings.LastIndexByte(part.value, '/')+1:]) || index == 0 {
			continue
		}
		if before := f.tokens[index-1].value; before != "[" && before != "(" && before != "," && before != "{" {
			continue
		}
		call := &shellCall{line: part.line, words: []sourceText{{text: part.value}}}
		for at := index + 1; at < len(f.tokens) && f.tokens[at].value == ","; {
			end := argumentEnd(f.tokens, at+1)
			call.words = append(call.words, f.argument(f.tokens[at+1:end]))
			at = end
		}
		if len(call.words) > 1 {
			calls = append(calls, call)
		}
	}
	return calls
}

// argumentEnd finds the comma or the bracket that ends an argument.
func argumentEnd(tokens []sourceToken, start int) int {
	depth := 0
	for index := start; index < len(tokens); index++ {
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
		case ",":
			if depth == 0 {
				return index
			}
		}
	}
	return len(tokens)
}

// argument is one value that a program gives: a text, or a gap that an expression fills.
func (f *sourceFile) argument(tokens []sourceToken) sourceText {
	for len(tokens) > 1 && !tokens[0].string && tokens[0].value == "(" && argumentEnd(tokens, 1) == len(tokens)-1 {
		tokens = tokens[1 : len(tokens)-1]
	}
	if at := leadingString(tokens); at >= 0 && !slices.ContainsFunc(tokens[at+1:], func(part sourceToken) bool { return !part.string && part.value == "." }) {
		return f.texts[tokens[at].text]
	}
	tokens = slices.DeleteFunc(slices.Clone(tokens), func(part sourceToken) bool { return part.value == "\n" && !part.string })
	line := 0
	if len(tokens) != 0 {
		line = tokens[0].line
	}
	return sourceText{text: string(hole), holes: []sourceHole{{name: written(tokens), program: f}}, line: line}
}

var driverNames = []string{"psycopg", "asyncpg", "pg8000", "sqlalchemy", `"bun"`, `"pg"`, `"postgres"`, "Bun."}

var databaseDriver = regexp.MustCompile(`\b(psycopg\w*|asyncpg|pg8000|sqlalchemy)\b|from "(bun|pg|postgres)"|\bBun\.(sql|SQL)\b`)

// driverGaps says which statement a program gives a database driver is not known.
func driverGaps(origin *origins, file *sourceFile) []sourceGap {
	if file.language != "python" && file.language != "javascript" || !slices.ContainsFunc(driverNames, func(name string) bool { return strings.Contains(file.text, name) }) || !databaseDriver.MatchString(file.text) {
		return nil
	}
	var gaps []sourceGap
	for index, part := range file.tokens {
		if part.string || index+1 >= len(file.tokens) || file.tokens[index+1].value != "(" {
			continue
		}
		method := part.value[strings.LastIndexByte(part.value, '.')+1:]
		if method == part.value && (index == 0 || file.tokens[index-1].value != ".") || !slices.Contains([]string{"execute", "executemany", "unsafe"}, method) {
			continue
		}
		end := argumentEnd(file.tokens, index+2)
		if gap := origin.statementGap(file.argument(file.tokens[index+2 : end])); gap != "" {
			gaps = append(gaps, sourceGap{source: file.name, line: part.line, reason: gap})
		}
	}
	return gaps
}

// formats names what fills each gap of a string that the program formats.
func (f *sourceFile) formats() {
	for index, part := range f.tokens {
		if !part.string || index+1 >= len(f.tokens) || f.tokens[index+1].string {
			continue
		}
		text := &f.texts[part.text]
		switch f.tokens[index+1].value {
		case "%":
			f.fill(text, f.tokens[index+2:])
		case ".":
			if index+3 < len(f.tokens) && f.tokens[index+2].value == "format" {
				f.braces(text, f.tokens[index+3:])
			}
		}
	}
}

func (f *sourceFile) fill(text *sourceText, tokens []sourceToken) {
	var values []string
	if len(tokens) != 0 && tokens[0].value == "(" {
		for at := 0; at < len(tokens) && (at == 0 || tokens[at].value == ","); {
			end := argumentEnd(tokens, at+1)
			values = append(values, written(tokens[at+1:end]))
			at = end
		}
	} else if end := operandEnd(tokens, 0); end > 0 {
		values = append(values, written(tokens[:end]))
	}
	next := 0
	for index := range text.holes {
		if text.holes[index].name == "%" && next < len(values) {
			text.holes[index].name = values[next]
			next++
		}
	}
}

var braceGap = regexp.MustCompile(`\{([^{}:!]*)[^{}]*\}`)

func (f *sourceFile) braces(text *sourceText, tokens []sourceToken) {
	var values []string
	named := map[string]string{}
	for at := 0; at < len(tokens) && (at == 0 && tokens[at].value == "(" || at != 0 && tokens[at].value == ","); {
		end := argumentEnd(tokens, at+1)
		if argument := tokens[at+1 : end]; len(argument) > 2 && argument[1].value == "=" {
			named[argument[0].value] = written(argument[2:])
		} else {
			values = append(values, written(argument))
		}
		at = end
	}
	next := 0
	var holes []sourceHole
	replaced := braceGap.ReplaceAllStringFunc(text.text, func(found string) string {
		key := braceGap.FindStringSubmatch(found)[1]
		name := named[key]
		if key == "" && next < len(values) {
			name = values[next]
			next++
		}
		holes = append(holes, sourceHole{name: name})
		return string(hole)
	})
	if len(holes) != 0 && len(text.holes) == 0 {
		text.text, text.holes = replaced, holes
	}
}

func (g sourceGap) String() string { return fmt.Sprintf("%s:%d: %s", g.source, g.line, g.reason) }

// matchesGlob matches a text with a pattern of stars and question marks.
func matchesGlob(pattern, text string) bool {
	star, resume := -1, 0
	i, j := 0, 0
	for j < len(text) {
		switch {
		case i < len(pattern) && pattern[i] == '*':
			star, resume = i, j
			i++
		case i < len(pattern) && (pattern[i] == '?' || pattern[i] == text[j]):
			i++
			j++
		case star >= 0:
			resume++
			i, j = star+1, resume
		default:
			return false
		}
	}
	return strings.Trim(pattern[i:], "*") == ""
}
