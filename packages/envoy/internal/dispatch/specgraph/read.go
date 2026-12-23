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
	if err := compiler.AddResource(schemaID, doc); err != nil {
		panic(fmt.Sprintf("specgraph: the node schema: %v", err))
	}
	schema, err := compiler.Compile(schemaID)
	if err != nil {
		panic(fmt.Sprintf("specgraph: the node schema does not compile: %v", err))
	}
	return schema
})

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

func lineStarts(data []byte) []int {
	starts := []int{0}
	for i := 0; i < len(data); {
		n := lineBreak(data[i:])
		if n == 0 {
			i++
			continue
		}
		i += n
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
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(d.data))
	if err != nil {
		return nil, []Problem{readerProblem(pos, "", noJSONForm)}
	}
	object, _ := inst.(map[string]any)
	id, _ := object["id"].(string)
	typ, _ := object["type"].(string)
	node, keptKind, droppedLimit := nodeOf(d.data, typ, pos)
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

// ReadLayout reads the spec files, keyed by their names directly in the spec directory, as Parse
// does, and keeps each document of each file with its node and its text, so Layout.Bytes gives
// each file back byte for byte. Parse is ReadLayout and the tree of its documents, so one reader
// serves both. Uncounted names each file whose documents the reader cannot say for certain. The
// problems are sorted by SortProblems. Each file's read is fileReads', which says what a caller may
// write into.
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

// Parse reads the spec files, keyed by their names directly in the spec directory, and gives the
// tree they hold, each list sorted by ID then Pos, and every problem, sorted by SortProblems.
//
// A spec file holds one or more nodes, one YAML document for each. The reader decodes each
// document with yaml.v3 (bad-yaml for YAML it does not read, a key written two times, a value
// that JSON cannot hold, or a null at any place, which gives no node), checks its data against the
// schema of schema/spec-node.schema.json (schema, with the JSON pointer of the value it refuses),
// and reads a positive Go duration from a time limit (bad-time-limit). A document that the schema
// refuses still gives its node when its keys have the schema's types, so one fault gives one
// problem. A file with no document is no-node, and a file with no other problem must be exactly
// the documents that Print writes for its nodes, in its order (not-printed): the reader normalizes
// nothing, so one node has one spelling in git. A node is at the line of its document's "---".
// Print writes no comment, anchor, tag, flow list, block scalar, other order of keys, other
// quotes, carriage return or byte order mark, so the reader refuses each of them as not-printed
// (TestReadRefuses). What a caller may write into is fileReads' rule.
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
