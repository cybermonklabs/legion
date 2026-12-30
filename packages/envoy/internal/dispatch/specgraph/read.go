package specgraph

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"gopkg.in/yaml.v3"
)

//go:embed schema/spec-node.schema.json
var schemaJSON []byte

const schemaID = "urn:dispatch:spec-node"

var nodeSchema = sync.OnceValue(func() *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaJSON))
	if err != nil {
		panic(fmt.Sprintf("specgraph: the node schema is not JSON: %v", err))
	}
	compiler := jsonschema.NewCompiler()
	compiler.UseRegexpEngine(schemaRegexp)
	if err := compiler.AddResource(schemaID, doc); err != nil {
		panic(fmt.Sprintf("specgraph: the node schema: %v", err))
	}
	schema, err := compiler.Compile(schemaID)
	if err != nil {
		panic(fmt.Sprintf("specgraph: the node schema does not compile: %v", err))
	}
	return schema
})

// linePattern is the pattern of a line in the node schema: one or more characters, none of them
// NUL, LF or CR.
const linePattern = `^[^\x00\n\r]+$`

// schemaRegexp is the regexp engine of the node schema. It compiles each pattern as the default
// engine of jsonschema does (regexp.Compile), but linePattern to lineRegexp, which tests a line of
// one mebibyte with three searches of strings.IndexByte and no step of regexp for each rune.
func schemaRegexp(pattern string) (jsonschema.Regexp, error) {
	if pattern == linePattern {
		return lineRegexp{}, nil
	}
	return regexp.Compile(pattern)
}

// lineRegexp matches the texts that regexp.MustCompile(linePattern) matches. In Go's regexp, ^ and
// $ with no m flag are the start and the end of the text, and an invalid UTF-8 byte reads as U+FFFD,
// which [^\x00\n\r] holds. A byte below 0x80 is never part of another rune, so the text holds one of
// the three runes exactly where it holds its byte.
type lineRegexp struct{}

func (lineRegexp) String() string { return linePattern }

func (lineRegexp) MatchString(s string) bool {
	return s != "" && strings.IndexByte(s, 0) < 0 && strings.IndexByte(s, '\n') < 0 && strings.IndexByte(s, '\r') < 0
}

var english = message.NewPrinter(language.English)

var yamlLine = regexp.MustCompile(`^line ([0-9]+):`)

var readerFaults = map[string]bool{
	"control characters are not allowed": true,
	"incomplete UTF-8 octet sequence":    true,
	"invalid leading UTF-8 octet":        true,
	"invalid length of a UTF-8 sequence": true,
	"invalid trailing UTF-8 octet":       true,
	"invalid Unicode character":          true,
}

func refusedLine(data []byte) int {
	for offset := 0; offset < len(data); {
		r, width := utf8.DecodeRune(data[offset:])
		if r == utf8.RuneError && width == 1 || !yamlCharacter(r) {
			return lineOf(lineStarts(data), offset)
		}
		offset += width
	}
	return 0
}

// lineLeads are the bytes that a line break of lineBreak starts with: CR, LF, and the first byte of
// U+0085 (C2 85) and of U+2028 and U+2029 (E2 80 A8, E2 80 A9).
var lineLeads = [...]byte{'\r', '\n', 0xC2, 0xE2}

// lineStarts gives the offset of each line of data: after each break that lineBreak reads, from
// the start of the data, at each offset that no earlier break holds. lineBreak reads no break at a
// byte other than lineLeads, so lineStarts skips to the next of those bytes, which
// bytes.IndexByte finds, and tests lineBreak there alone.
func lineStarts(data []byte) []int {
	starts := []int{0}
	var next [len(lineLeads)]int // the offset of the next byte lineLeads[k] at or after i, or len(data)
	for k := range next {
		next[k] = -1
	}
	for i := 0; i < len(data); {
		at := len(data)
		for k, lead := range lineLeads {
			if next[k] < i {
				next[k] = len(data)
				if j := bytes.IndexByte(data[i:], lead); j >= 0 {
					next[k] = i + j
				}
			}
			at = min(at, next[k])
		}
		if at == len(data) {
			break
		}
		n := lineBreak(data[at:])
		if n == 0 {
			i = at + 1
			continue
		}
		i = at + n
		starts = append(starts, i)
	}
	return starts
}

func lineBreak(data []byte) int {
	switch {
	case bytes.HasPrefix(data, []byte("\r\n")):
		return 2
	case data[0] == '\r' || data[0] == '\n':
		return 1
	case bytes.HasPrefix(data, []byte("\u0085")):
		return 2
	case bytes.HasPrefix(data, []byte("\u2028")) || bytes.HasPrefix(data, []byte("\u2029")):
		return 3
	}
	return 0
}

func lineOf(starts []int, offset int) int {
	i, found := slices.BinarySearch(starts, offset)
	if found {
		return i + 1
	}
	return i
}

func textLines(text string) []string {
	starts := lineStarts([]byte(text))
	all := make([]string, 0, len(starts))
	for i, start := range starts {
		end := len(text)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		if start < end {
			all = append(all, text[start:end])
		}
	}
	return all
}

func yamlCharacter(r rune) bool {
	return r == 0x09 || r == 0x0A || r == 0x0D || 0x20 <= r && r <= 0x7E || r == 0x85 ||
		0xA0 <= r && r <= 0xD7FF || 0xE000 <= r && r <= 0xFFFD || 0x10000 <= r && r <= 0x10FFFF
}

type problemKind int

const (
	yamlStops problemKind = iota
	yamlDocument
	noJSONForm
	yamlNull
	noNode
	schemaDropped
	schemaKept
	timeLimitDropped
	notPrinted
	numProblemKinds
)

var problemKinds = [numProblemKinds]struct {
	effect Effect
	format string
}{
	yamlStops:        {LosesNode, "bad-yaml: %s"},
	yamlDocument:     {LosesNode, "bad-yaml: %s"},
	noJSONForm:       {LosesNode, "bad-yaml: the document holds a value that JSON cannot hold"},
	yamlNull:         {LosesNode, "bad-yaml: %s is null"},
	noNode:           {KeepsEachNode, "no-node: a spec file holds one or more nodes"},
	schemaDropped:    {LosesNode, "schema: %s"},
	schemaKept:       {KeepsEachNode, "schema: %s"},
	timeLimitDropped: {LosesNode, "bad-time-limit: %q is not a positive Go duration"},
	notPrinted:       {LosesNode, "not-printed: %s"},
}

func readerProblem(pos Position, id string, kind problemKind, args ...any) Problem {
	k := problemKinds[kind]
	p := idProblem(pos, id, fmt.Sprintf(k.format, args...))
	p.Effect = k.effect
	return p
}

type document struct {
	line int
	data []byte
	// value is the value that yaml.v3 decodes and data is the JSON form of, kept when
	// directValue(value) holds, so that readNode reads it with no other pass over data.
	value any
}

type yamlStop struct {
	line  int
	fault string
}

func readDocuments(name string, data []byte) (documents []document, problems []Problem, stop *yamlStop) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc yaml.Node
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			line := 1
			if readerFaults[strings.TrimPrefix(err.Error(), "yaml: ")] {
				line = max(refusedLine(data), 1)
			}
			stop = &yamlStop{}
			stop.line, stop.fault = yamlFault(err.Error(), line)
			problems = append(problems, readerProblem(Position{File: name, Line: stop.line}, "", yamlStops, stop.fault))
			break
		}
		d := document{line: doc.Line}
		var value any
		var typeErr *yaml.TypeError
		switch err := doc.Decode(&value); {
		case errors.As(err, &typeErr):
			for _, entry := range typeErr.Errors {
				problems = append(problems, yamlProblem(name, yamlDocument, entry, d.line))
			}
		case err != nil:
			problems = append(problems, yamlProblem(name, yamlDocument, err.Error(), d.line))
		default:
			js, err := json.Marshal(value)
			if err != nil || !stringKeys(value) {
				problems = append(problems, readerProblem(Position{File: name, Line: d.line}, "", noJSONForm))
				break
			}
			if directValue(value, 0) {
				d.data, d.value = js, value
				break
			}
			place, null, err := nullPlace(js)
			if err != nil {
				problems = append(problems, readerProblem(Position{File: name, Line: d.line}, "", noJSONForm))
				break
			}
			if null {
				where := "the document"
				if place != "" {
					where = "the value at " + quoted(place)
				}
				problems = append(problems, readerProblem(Position{File: name, Line: d.line}, "", yamlNull, where))
				break
			}
			d.data = js
		}
		documents = append(documents, d)
	}
	if len(documents) == 0 && len(problems) == 0 {
		problems = append(problems, readerProblem(Position{File: name, Line: 1}, "", noNode))
	}
	return documents, problems, stop
}

func yamlProblem(name string, kind problemKind, msg string, line int) Problem {
	line, msg = yamlFault(msg, line)
	return readerProblem(Position{File: name, Line: line}, "", kind, msg)
}

func yamlFault(msg string, line int) (int, string) {
	msg = strings.TrimPrefix(msg, "yaml: ")
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		line, _ = strconv.Atoi(m[1])
	}
	return line, cutYAMLValues(msg)
}

var yamlValues = []struct {
	message  *regexp.Regexp
	goQuoted bool
}{
	{regexp.MustCompile(`^line [0-9]+: mapping key ("(?:[^"\\]|\\.)*") already defined at line [0-9]+$`), true},
	{regexp.MustCompile(`^unknown anchor '(.*)' referenced$`), false},
	{regexp.MustCompile(`^anchor '(.*)' value contains itself$`), false},
	{regexp.MustCompile(`^invalid map key: (.*)$`), false},
	{regexp.MustCompile("^cannot decode !!\\w+ `(.*)` as a !!\\w+$"), false},
}

func cutYAMLValues(msg string) string {
	for _, v := range yamlValues {
		m := v.message.FindStringSubmatchIndex(msg)
		if m == nil {
			continue
		}
		value := msg[m[2]:m[3]]
		cut := Cut(value)
		if v.goQuoted {
			if unquoted, err := strconv.Unquote(value); err == nil {
				cut = quoted(unquoted)
			}
		}
		return msg[:m[2]] + cut + msg[m[3]:]
	}
	return msg
}

func stringKeys(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for _, item := range v {
			if !stringKeys(item) {
				return false
			}
		}
	case []any:
		for _, item := range v {
			if !stringKeys(item) {
				return false
			}
		}
	case map[any]any:
		return false
	}
	return true
}

// directDepth bounds the depth of a value that directValue takes, far under the depth of 10,000
// that encoding/json and jsontext refuse.
const directDepth = 100

// directValue reports whether value, which yaml.v3 decodes and json.Marshal writes, is a tree that
// instanceOf reads and whose JSON form holds no null: objects of keys in UTF-8, arrays, texts,
// bools, and the numbers and times of yaml.v3, at most directDepth deep, none of them nil. For such
// a value json.Marshal writes valid UTF-8, one member for each key and no null, so nullPlace finds
// no null and no fault, and readDocuments does not run it.
func directValue(value any, depth int) bool {
	if depth > directDepth {
		return false
	}
	switch v := value.(type) {
	case map[string]any:
		if v == nil {
			return false
		}
		for key, item := range v {
			if !utf8.ValidString(key) || !directValue(item, depth+1) {
				return false
			}
		}
		return true
	case []any:
		if v == nil {
			return false
		}
		for _, item := range v {
			if !directValue(item, depth+1) {
				return false
			}
		}
		return true
	case string, bool, int, int64, uint64, float64, time.Time:
		return true
	}
	return false
}

// instanceOf gives what jsonschema.UnmarshalJSON reads from json.Marshal(value) for a value that
// directValue takes. An object, an array, a bool and a text in UTF-8 read back as they are; each
// other leaf, a number, a time or a text that is not UTF-8, is that leaf's own json.Marshal read
// by jsonschema.UnmarshalJSON, as both write and read a leaf alone with no state of its place.
func instanceOf(value any) (any, bool) {
	switch v := value.(type) {
	case map[string]any:
		inst := make(map[string]any, len(v))
		for key, item := range v {
			i, ok := instanceOf(item)
			if !ok {
				return nil, false
			}
			inst[key] = i
		}
		return inst, true
	case []any:
		inst := make([]any, len(v))
		for k, item := range v {
			i, ok := instanceOf(item)
			if !ok {
				return nil, false
			}
			inst[k] = i
		}
		return inst, true
	case bool, nil:
		return v, true
	case string:
		if utf8.ValidString(v) {
			return v, true
		}
	}
	js, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
	if err != nil {
		return nil, false
	}
	return inst, true
}

// memberText gives the text at the member key of the object inst, or "".
func memberText(inst any, key string) string {
	object, _ := inst.(map[string]any)
	text, _ := object[key].(string)
	return text
}

func readFile(name string, data []byte) (documents []Document, problems []Problem, uncounted string) {
	read, problems, stopped := readDocuments(name, data)
	stop, fault := 0, ""
	if stopped != nil {
		stop, fault = stopped.line, stopped.fault
	}
	var nodes []Node
	var lines []int
	for _, d := range read {
		if d.data == nil {
			continue
		}
		node, found := readNode(name, d)
		problems = append(problems, found...)
		if node != nil {
			nodes = append(nodes, node)
			lines = append(lines, d.line)
		}
	}
	if !slices.ContainsFunc(problems, func(p Problem) bool { return p.Effect == LosesNode }) {
		if u := firstUnprinted(data, nodes, lines); u.line > 0 {
			problems = append(problems, readerProblem(Position{File: name, Line: u.line}, u.id(), notPrinted, u.detail()))
		}
	}
	documents, uncounted = splitFile(data, read, nodes, lines, stop, fault)
	return documents, problems, uncounted
}

func splitFile(data []byte, documents []document, nodes []Node, lines []int, stop int, fault string) ([]Document, string) {
	text := string(data)
	starts := lineStarts(data)
	offset := func(line int) int { return starts[min(max(line, 1), len(starts))-1] }
	uncounted := ""
	switch {
	case bytes.HasPrefix(data, []byte("\xff\xfe")) || bytes.HasPrefix(data, []byte("\xfe\xff")):
		uncounted = "the YAML library reads it as UTF-16, and the reader counts the lines of UTF-8 only"
	case stop > 0:
		uncounted = fmt.Sprintf("the YAML library stops at line %d (%s), so the reader does not know the documents after that line", stop, fault)
	}
	cuts := make([]int, 0, len(documents)+1)
	for i, d := range documents {
		at := offset(d.line)
		switch {
		case i == 0:
			at = 0
		case uncounted == "" && (d.line > len(starts) || d.line <= documents[i-1].line):
			uncounted = fmt.Sprintf("the YAML library reads a document at line %d, which the reader does not count after the document at line %d", d.line, documents[i-1].line)
		}
		cuts = append(cuts, at)
	}
	if stop > 0 {
		rest := len(text)
		if len(documents) == 0 {
			rest = 0
		} else {
			for line := documents[len(documents)-1].line + 1; line <= len(starts); line++ {
				if l := text[offset(line):]; strings.HasPrefix(l, "---") || strings.HasPrefix(l, "...") {
					rest = offset(line)
					break
				}
			}
		}
		cuts = append(cuts, rest)
	}
	var result []Document
	k := 0
	for i, at := range cuts {
		end := len(text)
		if i+1 < len(cuts) {
			end = cuts[i+1]
		}
		if at == end && i == len(documents) {
			continue
		}
		d := Document{Text: text[at:end]}
		if i < len(documents) && k < len(lines) && lines[k] == documents[i].line {
			d.Node = nodes[k]
			k++
		}
		result = append(result, d)
	}
	if len(result) == 0 && len(text) > 0 {
		result = []Document{{Text: text}}
	}
	return result, uncounted
}

type schemaRefusal struct {
	detail    string
	dropped   bool
	kindPlace bool
}

func (r schemaRefusal) problemKind(node, keptKind bool) problemKind {
	if !node || r.dropped || r.kindPlace && !keptKind {
		return schemaDropped
	}
	return schemaKept
}

func schemaRefusals(inst any) []schemaRefusal {
	var refused *jsonschema.ValidationError
	if !errors.As(nodeSchema().Validate(inst), &refused) {
		return nil
	}
	var all []schemaRefusal
	for _, leaf := range schemaLeaves(refused) {
		_, extra := leaf.ErrorKind.(*kind.AdditionalProperties)
		_, otherType := leaf.ErrorKind.(*kind.Type)
		all = append(all, schemaRefusal{detail: schemaDetail(leaf), dropped: extra || otherType,
			kindPlace: slices.Equal(leaf.InstanceLocation, []string{"kind"})})
	}
	slices.SortFunc(all, func(a, b schemaRefusal) int { return strings.Compare(a.detail, b.detail) })
	return slices.CompactFunc(all, func(a, b schemaRefusal) bool { return a.detail == b.detail })
}

func schemaProblems(tree Tree) []Problem {
	var problems []Problem
	for _, n := range Nodes(tree) {
		file, _ := n.file()
		js, err := json.Marshal(file)
		if err != nil {
			continue
		}
		inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
		if err != nil {
			continue
		}
		for _, r := range schemaRefusals(inst) {
			problems = append(problems, readerProblem(n.NodePos(), n.NodeID(), r.problemKind(true, true), r.detail))
		}
	}
	return problems
}

func readNode(name string, d document) (Node, []Problem) {
	pos := Position{File: name, Line: d.line}
	var head struct {
		ID   string `json:"id,case:strict"`
		Type string `json:"type,case:strict"`
	}
	inst, direct := any(nil), false
	if d.value != nil {
		inst, direct = instanceOf(d.value)
	}
	if direct {
		// json.Unmarshal into head reads the text at the member of exactly that name, and leaves a
		// field "" for a value of another type; d.data has one member for each name.
		head.ID, head.Type = memberText(inst, "id"), memberText(inst, "type")
	} else {
		var err error
		if inst, err = jsonschema.UnmarshalJSON(bytes.NewReader(d.data)); err != nil {
			return nil, []Problem{readerProblem(pos, "", noJSONForm)}
		}
		_ = json.Unmarshal(d.data, &head)
	}
	id := head.ID
	node, keptKind, droppedLimit := nodeOf(d.data, head.Type, pos)
	var problems []Problem
	for _, r := range schemaRefusals(inst) {
		problems = append(problems, readerProblem(pos, id, r.problemKind(node != nil, keptKind), r.detail))
	}
	if droppedLimit != "" {
		problems = append(problems, readerProblem(pos, id, timeLimitDropped, Cut(droppedLimit)))
	}
	return node, problems
}

func nodeOf(data []byte, typ string, pos Position) (node Node, keptKind bool, droppedLimit string) {
	switch typ {
	case "requirement":
		var f requirementFile
		if json.Unmarshal(data, &f) != nil {
			return nil, true, ""
		}
		return Statement{ID: f.ID, Text: joinLines(f.Text), Kind: Kind(f.Kind), Parent: f.Parent, Serves: f.Serves, About: f.About, Pos: pos}, true, ""
	case "check":
		var f checkFile
		if json.Unmarshal(data, &f) != nil {
			return nil, true, ""
		}
		c := Check{
			ID: f.ID, Serves: f.Serves, Claim: f.Claim, ProcedureText: joinLines(f.ProcedureText), FailingExample: joinLines(f.FailingExample),
			Subject: Subject(f.Subject), Procedure: Procedure(f.Procedure), Pos: pos,
		}
		if f.Test != nil {
			c.Test = &Test{Runner: f.Test.Runner, Selector: f.Test.Selector, Job: f.Test.Job}
		}
		if f.TimeLimit != "" {
			limit, err := time.ParseDuration(f.TimeLimit)
			if err != nil || limit <= 0 {
				return c, true, f.TimeLimit
			}
			c.TimeLimit = limit
		}
		return c, true, ""
	case "component":
		var f componentFile
		if json.Unmarshal(data, &f) != nil {
			return nil, true, ""
		}
		holds := f.Kind == "" || f.Kind == "component" || f.Kind == "interface"
		return Component{ID: f.ID, Name: f.Name, Purpose: joinLines(f.Purpose), Parent: f.Parent, Interface: f.Kind == "interface", Joins: f.Joins, Pos: pos}, holds, ""
	case "term":
		var f termFile
		if json.Unmarshal(data, &f) != nil {
			return nil, true, ""
		}
		return Term{ID: f.ID, Name: f.Name, Definition: joinLines(f.Definition), Pos: pos}, true, ""
	}
	return nil, true, ""
}

func schemaLeaves(e *jsonschema.ValidationError) []*jsonschema.ValidationError {
	if len(e.Causes) == 0 {
		return []*jsonschema.ValidationError{e}
	}
	var leaves []*jsonschema.ValidationError
	for _, cause := range e.Causes {
		leaves = append(leaves, schemaLeaves(cause)...)
	}
	return leaves
}

func schemaDetail(leaf *jsonschema.ValidationError) string {
	where := Cut(jsonPointer(leaf.InstanceLocation))
	if where == "" {
		where = "node"
	}
	switch k := leaf.ErrorKind.(type) {
	case *kind.FalseSchema:
		return where + ": the node takes no such key"
	case *kind.Pattern:
		return where + ": " + (&kind.Pattern{Got: Cut(k.Got), Want: k.Want}).LocalizedString(english)
	case *kind.AdditionalProperties:
		msg := k.LocalizedString(english)
		const before, after = "additional properties ", " not allowed"
		if list, found := strings.CutPrefix(msg, before); found {
			if list, found = strings.CutSuffix(list, after); found {
				msg = before + Cut(list) + after
			}
		}
		return where + ": " + msg
	}
	return where + ": " + leaf.ErrorKind.LocalizedString(english)
}

var pointerEscape = strings.NewReplacer("~", "~0", "/", "~1")

func jsonPointer(tokens []string) string {
	var b strings.Builder
	for _, token := range tokens {
		b.WriteString("/" + pointerEscape.Replace(token))
	}
	return b.String()
}

type unprinted struct {
	line      int
	node      Node
	got, want string
	refused   error
}

func (u unprinted) detail() string {
	if u.refused != nil {
		return fmt.Sprintf("print writes no document for the node at line %d: %v", u.line, u.refused)
	}
	got, want := "past the end of the file", "nothing"
	if u.got != "" {
		got = quoted(u.got)
	}
	if u.want != "" {
		want = quoted(u.want)
	}
	return fmt.Sprintf("line %d is %s, and print writes %s there (%s); spec-check print writes each node in that form", u.line, got, want, lineDifference(u.got, u.want))
}

func lineDifference(got, want string) string {
	if got == "" {
		return "the file ends before this line"
	}
	if want == "" {
		return "a line after the last node"
	}
	if strings.Contains(got, "\ufeff") {
		return "a byte order mark"
	}
	body := strings.TrimRight(got, "\r\n\u0085\u2028\u2029")
	wantBody := strings.TrimSuffix(want, "\n")
	switch end := got[len(body):]; {
	case end == "\n":
	case strings.HasPrefix(end, "\r"):
		return "a carriage return: print ends each line with a line feed only"
	case end != "":
		r, _ := utf8.DecodeRuneInString(end)
		return fmt.Sprintf("the character %U, which YAML reads as a line break", r)
	case body == wantBody:
		return "no line break at the end of the file"
	}
	key := func(line string) string {
		if k, _, found := strings.Cut(line, ":"); found && !strings.HasPrefix(line, " ") {
			return k
		}
		return ""
	}
	switch {
	case strings.TrimRight(body, " \t") == wantBody:
		return "a space at the end of the line"
	case strings.Contains(body, "\t"):
		return "a tab"
	case strings.HasPrefix(strings.TrimLeft(body, " "), "#") || strings.Contains(body, " #") && !strings.Contains(wantBody, " #"):
		return "a comment"
	case quoteMarks.Replace(body) == quoteMarks.Replace(wantBody):
		return "other quotes"
	case strings.TrimLeft(body, " ") == strings.TrimLeft(wantBody, " "):
		return "another indent"
	case strings.Join(strings.Fields(body), " ") == strings.Join(strings.Fields(wantBody), " "):
		return "other spaces"
	case key(body) != "" && key(wantBody) != "" && key(body) != key(wantBody):
		return "another order of keys"
	}
	return "another spelling"
}

var quoteMarks = strings.NewReplacer(`'`, "", `"`, "")

func firstUnprinted(data []byte, nodes []Node, lines []int) unprinted {
	if printsAsIs(data, nodes) {
		return unprinted{}
	}
	return firstUnprintedByPrint(data, nodes, lines)
}

// standInLeast and standInMost bound the length of a text that printsAsIs stands in for.
const standInLeast, standInMost = 64, 1 << 30

// printsAsIs reports whether data is the documents that printNode writes for nodes, one after
// another, so that firstUnprintedByPrint gives unprinted{}. It is sound: it gives true only then,
// and false where it cannot tell. printNode writes a text of a mebibyte one byte at a time.
// printsAsIs has the printer write, in place of each such text v that plainVerbatim takes, a short
// stand-in t of letters and digits that starts with a letter, and compares data with that print,
// where each t stands for its v. That print is printNode's with each t for its v, as yaml.v3
// v3.0.1 writes v and t each plain, as they are, at one place:
//   - resolve reads v and t as !!str: neither is a key of resolveMap, of 5 bytes or fewer, and a
//     text that starts with a letter is then !!str (resolve.go:157-171, 264). isBase60Float and
//     isOldBool are false for them (encode.go:292-322). So stringv asks for the plain style with
//     no tag (encode.go:340-361, 414-417).
//   - quotedScalar is false for v and t: neither holds U+2028 or U+2029, and each alternative of
//     nonStringPlain that starts with a letter is a word of 5 letters or fewer. So p.quote, which
//     file() sets from the texts of the node, is the same, and quoteScalars changes neither.
//   - With p.quote, Node.Encode prints the struct so and parses that print (yaml.go:259-271). A
//     plain scalar on one line ends at a break, ':' before a blank or '#' after a blank
//     (scannerc.go:2718, 2726), and keeps the spaces in it (scannerc.go:2753, 2789), so the node
//     holds v (or t) whole. v is a value or a sequence item, never at the column of the indent, so
//     its possible simple key is not required, and its length makes no error (scannerc.go:896-905,
//     916). The parser tags it with resolve's !!str (decode.go:170-179, 240-247), and the printer
//     of the node drops that tag and asks for the plain style (encode.go:440-454, 557-573).
//   - The emitter keeps the plain style asked for when block_plain_allowed holds and the value is
//     not empty (emitterc.go:1004-1032). yaml_emitter_analyze_scalar sets it false only for "---" or
//     "..." at the start, an indicator at the start, ':' before a blank or at the end, '#' after a
//     blank, a tab, a byte that is not printed as it is, a break, and a space at the start or the end
//     (emitterc.go:1255-1404; yamlprivateh.go:85-87). plainVerbatim(v) rules out each of them for v,
//     and t holds letters and digits only.
//   - yaml_emitter_write_plain_scalar writes each byte as it is, and breaks the line at a space only
//     past best_width columns (emitterc.go:1609-1666, 1620). yaml.v3 sets no width, so best_width
//     is 1<<31-1 (apic.go:111, 173-178, emitterc.go:331-336), and v of at most standInMost bytes,
//     after an indent and a key, ends before it.
//   - The emitter writes the same bytes around v as around t: after either it sets whitespace and
//     indention false (emitterc.go:1660-1661), so the next indent breaks the line at any column
//     (emitterc.go:1495). The emitter weighs the length of a key alone (yaml_emitter_check_simple_key),
//     and no text that printsAsIs stands in for is a key.
//
// Each t is in the print exactly once, or printsAsIs gives false, so the place of t is the place of v.
func printsAsIs(data []byte, nodes []Node) bool {
	s := standIns{nonce: strconv.FormatUint(rand.Uint64(), 36)}
	at := 0
	for _, n := range nodes {
		file, p := n.file()
		if p.err != nil || file == nil {
			return false
		}
		s.texts, s.names = s.texts[:0], s.names[:0]
		copied := reflect.New(reflect.TypeOf(file)).Elem()
		copied.Set(reflect.ValueOf(file))
		if !s.replace(copied) {
			return false
		}
		text, err := p.document(copied.Interface())
		if err != nil {
			return false
		}
		var ok bool
		if at, ok = s.match(data, at, text); !ok {
			return false
		}
	}
	return at == len(data)
}

// plainVerbatim reports whether yaml.v3 writes the text v of a node plain and as it is (see
// printsAsIs): v starts with an ASCII letter, each of its bytes is printable ASCII, 0x20 to 0x7E,
// it ends with neither a space nor ':', and it holds neither ": " nor " #".
func plainVerbatim(v string) bool {
	if v == "" || !('a' <= v[0] && v[0] <= 'z' || 'A' <= v[0] && v[0] <= 'Z') {
		return false
	}
	for i := range len(v) {
		if v[i] < 0x20 || v[i] > 0x7E {
			return false
		}
	}
	last := v[len(v)-1]
	return last != ' ' && last != ':' && !strings.Contains(v, ": ") && !strings.Contains(v, " #")
}

// standIns are the texts that printsAsIs stands in for in the file of one node, and their
// stand-ins, names[k] for texts[k].
type standIns struct {
	nonce        string
	count        int
	texts, names []string
}

// replace sets each text of v, the file of a node (nodes.go) or a part of it, that printsAsIs
// stands in for to a new stand-in. It copies each slice and pointer it goes into, so the node
// keeps its texts. It gives false for a value of a kind that no file holds.
func (s *standIns) replace(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		text := v.String()
		if len(text) < standInLeast || len(text) > standInMost || !plainVerbatim(text) {
			return true
		}
		if !v.CanSet() {
			return false
		}
		name := fmt.Sprintf("specgraphStandIn%dx%s", s.count, s.nonce)
		s.count++
		s.texts, s.names = append(s.texts, text), append(s.names, name)
		v.SetString(name)
		return true
	case reflect.Slice:
		if v.IsNil() {
			return true
		}
		c := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		reflect.Copy(c, v)
		for i := range c.Len() {
			if !s.replace(c.Index(i)) {
				return false
			}
		}
		if !v.CanSet() {
			return false
		}
		v.Set(c)
		return true
	case reflect.Pointer:
		if v.IsNil() {
			return true
		}
		c := reflect.New(v.Type().Elem())
		c.Elem().Set(v.Elem())
		if !s.replace(c.Elem()) || !v.CanSet() {
			return false
		}
		v.Set(c)
		return true
	case reflect.Struct:
		for i := range v.NumField() {
			if !s.replace(v.Field(i)) {
				return false
			}
		}
		return true
	}
	return false
}

// match compares data from the offset at with text, where each stand-in stands for its text, and
// gives the offset after it. It gives false unless each stand-in is in text exactly once.
func (s *standIns) match(data []byte, at int, text string) (int, bool) {
	places := make([]int, len(s.names))
	order := make([]int, len(s.names))
	for k, name := range s.names {
		i := strings.Index(text, name)
		if i < 0 || strings.Contains(text[i+1:], name) {
			return 0, false
		}
		places[k], order[k] = i, k
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(places[a], places[b]) })
	from := 0
	for _, k := range order {
		if places[k] < from {
			return 0, false
		}
		var ok bool
		if at, ok = hasAt(data, at, text[from:places[k]]); !ok {
			return 0, false
		}
		if at, ok = hasAt(data, at, s.texts[k]); !ok {
			return 0, false
		}
		from = places[k] + len(s.names[k])
	}
	return hasAt(data, at, text[from:])
}

// hasAt gives the offset after piece when data holds piece at the offset at.
func hasAt(data []byte, at int, piece string) (int, bool) {
	end := at + len(piece)
	if end > len(data) || string(data[at:end]) != piece {
		return 0, false
	}
	return end, true
}

// firstUnprintedByPrint prints nodes and gives the first line where data differs from the print.
func firstUnprintedByPrint(data []byte, nodes []Node, lines []int) unprinted {
	var printed strings.Builder
	for i, node := range nodes {
		document, err := printNode(node)
		if err != nil {
			return unprinted{line: lines[i], node: node, refused: err}
		}
		printed.WriteString(document)
	}
	if printed.String() == string(data) {
		return unprinted{}
	}
	got, want := textLines(string(data)), textLines(printed.String())
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	u := unprinted{line: i + 1}
	if i < len(got) {
		u.got = got[i]
	}
	if i < len(want) {
		u.want = want[i]
	}
	for k, start := range lines {
		if k == 0 || start <= u.line {
			u.node = nodes[k]
		}
	}
	return u
}

func (u unprinted) id() string {
	if u.node == nil {
		return ""
	}
	return u.node.NodeID()
}

const FileSuffix = ".yaml"

func IsFile(name string, entryKind notes.Kind) bool {
	return entryKind == notes.KindFile && !strings.Contains(name, "/") && strings.HasSuffix(name, FileSuffix)
}

func ReadLayout(files map[string][]byte) (Layout, []Problem) {
	return readLayout(&fileReads, files)
}

func readLayout(cache *fileReadCache, files map[string][]byte) (Layout, []Problem) {
	l := Layout{Files: make(map[string][]Document, len(files))}
	var problems []Problem
	for _, name := range slices.Sorted(maps.Keys(files)) {
		documents, found, uncounted := cache.read(name, files[name])
		l.Files[name] = documents
		problems = append(problems, found...)
		if uncounted != "" {
			if l.Uncounted == nil {
				l.Uncounted = map[string]string{}
			}
			l.Uncounted[name] = uncounted
		}
	}
	SortProblems(problems)
	return l, problems
}

func Parse(files map[string][]byte) (Tree, []Problem) {
	l, problems := ReadLayout(files)
	return l.tree(), problems
}

func (l Layout) tree() Tree {
	var tree Tree
	for _, name := range slices.Sorted(maps.Keys(l.Files)) {
		for _, d := range l.Files[name] {
			if d.Node != nil {
				d.Node.addTo(&tree)
			}
		}
	}
	byIDThenPos := func(aID, bID string, a, b Position) int {
		return cmp.Or(cmp.Compare(aID, bID), cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	}
	slices.SortStableFunc(tree.Statements, func(a, b Statement) int { return byIDThenPos(a.ID, b.ID, a.Pos, b.Pos) })
	slices.SortStableFunc(tree.Checks, func(a, b Check) int { return byIDThenPos(a.ID, b.ID, a.Pos, b.Pos) })
	slices.SortStableFunc(tree.Components, func(a, b Component) int { return byIDThenPos(a.ID, b.ID, a.Pos, b.Pos) })
	slices.SortStableFunc(tree.Terms, func(a, b Term) int { return byIDThenPos(a.ID, b.ID, a.Pos, b.Pos) })
	return tree
}
