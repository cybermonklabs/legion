package specgraph

// The reader as it was before INFRA-9347 cut its passes over each byte: the tests of
// readpasses_test.go compare the reader with these copies, which they keep unchanged.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"gopkg.in/yaml.v3"
)

// oldNodeSchema compiles the node schema with the default regexp engine of jsonschema.
var oldNodeSchema = sync.OnceValue(func() *jsonschema.Schema {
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

func oldRefusedLine(data []byte) int {
	for offset := 0; offset < len(data); {
		r, width := utf8.DecodeRune(data[offset:])
		if r == utf8.RuneError && width == 1 || !yamlCharacter(r) {
			return lineOf(oldLineStarts(data), offset)
		}
		offset += width
	}
	return 0
}

func oldLineStarts(data []byte) []int {
	starts := []int{0}
	for i := 0; i < len(data); {
		n := oldLineBreak(data[i:])
		if n == 0 {
			i++
			continue
		}
		i += n
		starts = append(starts, i)
	}
	return starts
}

func oldLineBreak(data []byte) int {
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

func oldTextLines(text string) []string {
	starts := oldLineStarts([]byte(text))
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

func oldQuotedScalar(s string) bool {
	return strings.ContainsAny(s, "\u2028\u2029") || nonStringPlain.MatchString(s)
}

func oldReadDocuments(name string, data []byte) (documents []document, problems []Problem, stop *yamlStop) {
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
				line = max(oldRefusedLine(data), 1)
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

func oldReadFile(name string, data []byte) (documents []Document, problems []Problem, uncounted string) {
	read, problems, stopped := oldReadDocuments(name, data)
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
		node, found := oldReadNode(name, d)
		problems = append(problems, found...)
		if node != nil {
			nodes = append(nodes, node)
			lines = append(lines, d.line)
		}
	}
	if !slices.ContainsFunc(problems, func(p Problem) bool { return p.Effect == LosesNode }) {
		if u := oldFirstUnprinted(data, nodes, lines); u.line > 0 {
			problems = append(problems, readerProblem(Position{File: name, Line: u.line}, u.id(), notPrinted, u.detail()))
		}
	}
	documents, uncounted = oldSplitFile(data, read, nodes, lines, stop, fault)
	return documents, problems, uncounted
}

func oldSplitFile(data []byte, documents []document, nodes []Node, lines []int, stop int, fault string) ([]Document, string) {
	text := string(data)
	starts := oldLineStarts(data)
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

func oldSchemaRefusals(inst any) []schemaRefusal {
	var refused *jsonschema.ValidationError
	if !errors.As(oldNodeSchema().Validate(inst), &refused) {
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

func oldReadNode(name string, d document) (Node, []Problem) {
	pos := Position{File: name, Line: d.line}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(d.data))
	if err != nil {
		return nil, []Problem{readerProblem(pos, "", noJSONForm)}
	}
	var head struct {
		ID   string `json:"id,case:strict"`
		Type string `json:"type,case:strict"`
	}
	_ = json.Unmarshal(d.data, &head)
	id := head.ID
	node, keptKind, droppedLimit := nodeOf(d.data, head.Type, pos)
	var problems []Problem
	for _, r := range oldSchemaRefusals(inst) {
		problems = append(problems, readerProblem(pos, id, r.problemKind(node != nil, keptKind), r.detail))
	}
	if droppedLimit != "" {
		problems = append(problems, readerProblem(pos, id, timeLimitDropped, Cut(droppedLimit)))
	}
	return node, problems
}

func oldFirstUnprinted(data []byte, nodes []Node, lines []int) unprinted {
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
	got, want := oldTextLines(string(data)), oldTextLines(printed.String())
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

// oldLayout and oldJudge are ReadLayout and Judge over oldReadFile, with no kept reads.
func oldLayout(files map[string][]byte) (Layout, []Problem) {
	l := Layout{Files: make(map[string][]Document, len(files))}
	var problems []Problem
	for _, name := range slices.Sorted(maps.Keys(files)) {
		documents, found, uncounted := oldReadFile(name, files[name])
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

func oldJudge(files map[string][]byte, o Options) (Tree, []Problem) {
	l, problems := oldLayout(files)
	tree := l.tree()
	problems = append(problems, Validate(tree, o)...)
	SortProblems(problems)
	return tree, problems
}
