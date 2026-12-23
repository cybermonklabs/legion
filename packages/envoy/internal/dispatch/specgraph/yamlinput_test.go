package specgraph

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"gopkg.in/yaml.v3"
)

var fullNodes = []Node{
	Statement{ID: "a-claim-survives-a-restart", Kind: KindBehavior, Parent: "legion-keeps-each-claim", Serves: []string{"legion-keeps-the-work"},
		About: []string{"legion"}, Text: "Legion keeps each claim after it starts again."},
	Check{ID: "a-restart-keeps-the-claim", Serves: "a-claim-survives-a-restart", Subject: SubjectCode, Procedure: ProcedureProgram,
		Test: &Test{Runner: "go", Selector: "example.com/acme/daemon TestARestartKeepsTheClaim", Job: "go-checks"}, TimeLimit: time.Hour,
		Claim: "The daemon reads the claim after it starts again.", ProcedureText: "The program claims one issue and starts the daemon again.",
		FailingExample: "A daemon with no store."},
	Component{ID: "legion", Name: "Legion", Parent: "acme", Purpose: "It runs the work."},
	Component{ID: "legion-to-dispatch", Name: "Legion to Dispatch", Interface: true, Joins: []string{"dispatch", "legion"}, Purpose: "Legion reads issues through it."},
	Term{ID: "work-unit", Name: "work unit", Definition: "A work unit is work."},
}

var nodeFileTypes = map[string]reflect.Type{
	"requirement": reflect.TypeFor[requirementFile](),
	"check":       reflect.TypeFor[checkFile](),
	"test":        reflect.TypeFor[testFile](),
	"component":   reflect.TypeFor[componentFile](),
	"term":        reflect.TypeFor[termFile](),
}

type yamlPlace struct {
	pointer string
	path    []int
	member  bool
}

func specDocuments(t *testing.T, data []byte) []*yaml.Node {
	t.Helper()
	var docs []*yaml.Node
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var doc yaml.Node
		if err := decoder.Decode(&doc); err != nil {
			if err.Error() == "EOF" {
				return docs
			}
			t.Fatalf("the spec file does not read: %v", err)
		}
		docs = append(docs, &doc)
	}
}

func writeDocuments(t *testing.T, docs []*yaml.Node) []byte {
	t.Helper()
	var b strings.Builder
	for _, doc := range docs {
		text, err := encodeYAML(doc)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString("---\n" + text)
	}
	return []byte(b.String())
}

func yamlPlaces(doc *yaml.Node) []yamlPlace {
	places := []yamlPlace{{pointer: "", path: []int{0}}}
	var walk func(n *yaml.Node, at yamlPlace)
	walk = func(n *yaml.Node, at yamlPlace) {
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				place := yamlPlace{pointer: at.pointer + "/" + pointerToken.Replace(n.Content[i].Value), path: append(slices.Clone(at.path), i+1), member: true}
				places = append(places, place)
				walk(n.Content[i+1], place)
			}
		case yaml.SequenceNode:
			for i, item := range n.Content {
				place := yamlPlace{pointer: at.pointer + "/" + strconv.Itoa(i), path: append(slices.Clone(at.path), i)}
				places = append(places, place)
				walk(item, place)
			}
		}
	}
	walk(doc.Content[0], places[0])
	return places
}

func copyNode(n *yaml.Node) *yaml.Node {
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		c.Content[i] = copyNode(child)
	}
	return &c
}

func holderAt(c *yaml.Node, place yamlPlace) (*yaml.Node, int) {
	parent := c
	for _, i := range place.path[:len(place.path)-1] {
		parent = parent.Content[i]
	}
	return parent, place.path[len(place.path)-1]
}

func changedAt(doc *yaml.Node, place yamlPlace, leftOut bool) *yaml.Node {
	c := copyNode(doc)
	parent, last := holderAt(c, place)
	if leftOut {
		parent.Content = slices.Delete(parent.Content, last-1, last+1)
	} else {
		parent.Content[last] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
	}
	return c
}

func nullDetail(pointer string) string {
	if pointer == "" {
		return "bad-yaml: the document is null"
	}
	return "bad-yaml: the value at " + quoted(pointer) + " is null"
}

func TestTheReaderRefusesANullAtEachPlaceOfADocument(t *testing.T) {
	t.Parallel()
	checked := 0
	for _, n := range append(slices.Clone(fullNodes), Term{ID: "null-term", Name: "null", Definition: "~"}) {
		printed, err := n.Print()
		if err != nil {
			t.Fatal(err)
		}
		if _, problems := Parse(map[string][]byte{"x.yaml": []byte(printed)}); len(problems) != 0 {
			t.Fatalf("the control %q: %+v", printed, problems)
		}
		docs := specDocuments(t, []byte(printed))
		if got := string(writeDocuments(t, docs)); got != printed {
			t.Fatalf("the document written again is %q, not %q", got, printed)
		}
		for _, place := range yamlPlaces(docs[0]) {
			text := writeDocuments(t, []*yaml.Node{changedAt(docs[0], place, false)})
			tree, problems := Parse(map[string][]byte{"x.yaml": text})
			want := []Problem{{Pos: Position{"x.yaml", 1}, Node: "-", Rule: "bad-yaml", Detail: nullDetail(place.pointer), Effect: LosesNode}}
			if !reflect.DeepEqual(problems, want) {
				t.Errorf("Parse(%q):\n got %+v\nwant %+v", text, problems, want)
			}
			if got := len(Nodes(tree)); got != 0 {
				t.Errorf("Parse(%q) gives %d nodes, want none", text, got)
			}
			checked++
		}
	}
	for _, text := range []string{"---\n", "---\nnull\n", "---\n~\n", "---\ntype: term\nid: work-unit\nname:\ndefinition:\n  - A work unit is work.\n"} {
		_, problems := Parse(map[string][]byte{"x.yaml": []byte(text)})
		if len(problems) != 1 || !strings.HasSuffix(problems[0].Detail, " is null") || problems[0].Effect != LosesNode {
			t.Errorf("Parse(%q) = %+v, want one problem of a null that loses the node", text, problems)
		}
	}
	t.Logf("%d places", checked)
}

func emptyAt(doc *yaml.Node, place yamlPlace) *yaml.Node {
	c := copyNode(doc)
	parent, last := holderAt(c, place)
	parent.Content[last] = map[yaml.Kind]*yaml.Node{
		yaml.ScalarNode:   {Kind: yaml.ScalarNode, Tag: "!!str", Value: ""},
		yaml.SequenceNode: {Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle},
		yaml.MappingNode:  {Kind: yaml.MappingNode, Tag: "!!map", Style: yaml.FlowStyle},
	}[parent.Content[last].Kind]
	return c
}

func TestTheReaderRefusesAnEmptyValueAtEachPlaceOfADocument(t *testing.T) {
	t.Parallel()
	checked := 0
	for _, n := range fullNodes {
		printed, err := n.Print()
		if err != nil {
			t.Fatal(err)
		}
		docs := specDocuments(t, []byte(printed))
		for _, place := range yamlPlaces(docs[0]) {
			text := string(writeDocuments(t, []*yaml.Node{emptyAt(docs[0], place)}))
			tree, problems := Parse(map[string][]byte{"x.yaml": []byte(text)})
			at := place.pointer + ":"
			if place.pointer == "" {
				at = "node:"
			}
			if !slices.ContainsFunc(problems, func(p Problem) bool { return strings.Contains(p.Detail, at) }) {
				t.Errorf("Parse(%q) gives %+v, want a problem at %s", text, problems, at)
			}
			if !slices.ContainsFunc(problems, func(p Problem) bool { return p.Effect == LosesNode }) {
				nodes := Nodes(tree)
				if len(nodes) != 1 {
					t.Errorf("Parse(%q) gives %d nodes and no problem that loses one", text, len(nodes))
				} else if again, err := nodes[0].Print(); err != nil || again != text {
					t.Errorf("Parse(%q) keeps each node, and the node prints %q (%v): the empty value at %s reads as another text", text, again, err, at)
				}
			}
			checked++
		}
	}
	t.Logf("%d places", checked)
}

func nameAt(doc *yaml.Node, place yamlPlace, name string) *yaml.Node {
	c := copyNode(doc)
	parent, last := holderAt(c, place)
	parent.Content[last] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
	return c
}

func TestTheFilesRefuseANameOfNoLetterAndNoDigitAtEachPlaceOfADocument(t *testing.T) {
	t.Parallel()
	checked := 0
	for _, n := range fullNodes {
		printed, err := n.Print()
		if err != nil {
			t.Fatal(err)
		}
		tree, problems := Parse(map[string][]byte{"x.yaml": []byte(printed)})
		if len(problems) != 0 {
			t.Fatalf("the control %q: %+v", printed, problems)
		}
		control := Validate(tree, Options{})
		docs := specDocuments(t, []byte(printed))
		for _, place := range yamlPlaces(docs[0]) {
			if parent, last := holderAt(docs[0], place); parent.Content[last].Kind != yaml.ScalarNode {
				continue
			}
			for _, name := range append(slices.Clone(namesOfNothing()), "\u200b") {
				text := writeDocuments(t, []*yaml.Node{nameAt(docs[0], place, name)})
				tree, problems := Parse(map[string][]byte{"x.yaml": text})
				for _, p := range Validate(tree, Options{}) {
					if !slices.Contains(control, p) {
						problems = append(problems, p)
					}
				}
				if len(problems) == 0 {
					t.Errorf("%s of %s as %q: the files take %q", place.pointer, n.NodeID(), name, text)
				}
				checked++
			}
		}
	}
	t.Logf("%d places and names", checked)
}

func TestAnApprovedDocumentNamesEachNodeByAnID(t *testing.T) {
	t.Parallel()
	defs, _ := schemaDefinitions(t)
	at := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	refused, read := 0, 0
	for _, n := range fullNodes {
		printed, err := n.Print()
		if err != nil {
			t.Fatal(err)
		}
		if _, problems := versionText(n.NodeID(), ApprovedVersion{Version: 1, At: at, Document: printed}); len(problems) != 0 {
			t.Fatalf("the control %q: %+v", printed, problems)
		}
		file, _ := n.file()
		def := ""
		for name, typ := range nodeFileTypes {
			if typ == reflect.TypeOf(file) {
				def = name
			}
		}
		properties, _ := defs[def]["properties"].(map[string]any)
		docs := specDocuments(t, []byte(printed))
		for _, place := range yamlPlaces(docs[0]) {
			if holder, last := holderAt(docs[0], place); holder.Content[last].Kind != yaml.ScalarNode {
				continue
			}
			member, _, _ := strings.Cut(strings.TrimPrefix(place.pointer, "/"), "/")
			property, _ := properties[member].(map[string]any)
			names := member == "id" || property["$ref"] == "#/$defs/id" || property["$ref"] == "#/$defs/ids"
			for _, value := range []string{" ", "\u200b", "Not-An-Id"} {
				text := string(writeDocuments(t, []*yaml.Node{nameAt(docs[0], place, value)}))
				id := n.NodeID()
				if member == "id" {
					id = value
				}
				_, problems := versionText(id, ApprovedVersion{Version: 1, At: at, Document: text})
				want := "bad-approved-document: " + member + " " + quoted(value) + " is no id"
				notPrinted := len(problems) == 1 && problems[0].Rule == "not-printed"
				switch noID := slices.ContainsFunc(problems, func(p Problem) bool { return p.Detail == want }); {
				case names && !(noID && len(problems) == 1 || notPrinted):
					t.Errorf("%s of %s as %q: versionText gives %+v, want the one problem %q", place.pointer, n.NodeID(), value, problems, want)
				case names:
					refused++
				case noID:
					t.Errorf("%s of %s names no node, and versionText refuses %q at it as no id", place.pointer, n.NodeID(), value)
				case len(problems) == 0:
					read++
				}
			}
		}
	}
	if read == 0 {
		t.Error("versionText refuses each value at each place that names no node, so the test cannot tell an id place from another")
	}
	t.Logf("%d values at an id place refused; %d at another place read as the node", refused, read)
}

func schemaDefinitions(t *testing.T) (map[string]map[string]any, []any) {
	t.Helper()
	var schema struct {
		Required []any                     `json:"required"`
		Defs     map[string]map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(schemaJSON, &schema); err != nil {
		t.Fatal(err)
	}
	return schema.Defs, schema.Required
}

func names(list any) map[string]bool {
	set := map[string]bool{}
	items, _ := list.([]any)
	for _, item := range items {
		if s, ok := item.(string); ok {
			set[s] = true
		}
	}
	return set
}

// If this test fails because it is brittle, delete it.
func TestEachMemberOfANodeHasAMarkThatTheSchemaHolds(t *testing.T) {
	t.Parallel()
	defs, rootRequired := schemaDefinitions(t)
	marked := 0
	for _, name := range slices.Sorted(maps.Keys(nodeFileTypes)) {
		typ, def := nodeFileTypes[name], defs[name]
		if def == nil {
			t.Errorf("the schema has no definition %q for %s", name, typ)
			continue
		}
		required := names(def["required"])
		if name != "test" {
			maps.Copy(required, names(rootRequired))
		}
		properties, _ := def["properties"].(map[string]any)
		members := map[string]bool{}
		for _, m := range inputMembers(typ) {
			members[m.name] = true
			mark, err := markOf(m.field)
			if err != nil {
				t.Errorf("%s: %v", typ, err)
				continue
			}
			marked++
			if _, ok := properties[m.name]; !ok {
				t.Errorf("%s: member %s is no key of the definition %q of the schema", typ, m.name, name)
			}
			switch {
			case mark.kind == "nonzero" && !required[m.name]:
				t.Errorf("%s: member %s is marked nonzero, and the schema does not require it of each node", typ, m.name)
			case mark.kind == "zero" && required[m.name]:
				t.Errorf("%s: member %s is marked zero, and the schema requires it of each node", typ, m.name)
			case mark.kind != "nonzero" && mark.kind != "zero":
				t.Errorf("%s: member %s is marked %s; a member of a node is nonzero or zero", typ, m.name, mark.kind)
			}
		}
		for key := range properties {
			if !members[key] {
				t.Errorf("the definition %q of the schema has the key %s, which %s does not hold", name, key, typ)
			}
		}
	}
	if marked < 30 {
		t.Errorf("%d members are marked, fewer than the node types hold", marked)
	}
}

func markAt(t *testing.T, typ reflect.Type, pointer string) memberMark {
	t.Helper()
	steps := strings.Split(strings.TrimPrefix(pointer, "/"), "/")
	for i, step := range steps {
		j := slices.IndexFunc(inputMembers(typ), func(m inputMember) bool { return m.name == step })
		if j < 0 {
			t.Fatalf("%s holds no member %s", typ, step)
		}
		m := inputMembers(typ)[j]
		if i == len(steps)-1 {
			mark, err := markOf(m.field)
			if err != nil {
				t.Fatal(err)
			}
			return mark
		}
		typ = m.field.Type
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
	}
	t.Fatalf("no member at %s", pointer)
	return memberMark{}
}

// If this test fails because it is brittle, delete it.
func TestAMemberLeftOutOfADocumentIsReadByItsMark(t *testing.T) {
	t.Parallel()
	defs, _ := schemaDefinitions(t)
	readAsZero := 0
	for _, n := range fullNodes {
		printed, err := n.Print()
		if err != nil {
			t.Fatal(err)
		}
		file, _ := n.file()
		typ := reflect.TypeOf(file)
		def := ""
		for name, ft := range nodeFileTypes {
			if ft == typ {
				def = name
			}
		}
		then, _ := defs[def]["then"].(map[string]any)
		conditional := names(then["required"])
		docs := specDocuments(t, []byte(printed))
		for _, place := range yamlPlaces(docs[0]) {
			if !place.member {
				continue
			}
			text := string(writeDocuments(t, []*yaml.Node{changedAt(docs[0], place, true)}))
			tree, problems := Parse(map[string][]byte{"x.yaml": []byte(text)})
			key := place.pointer[strings.LastIndexByte(place.pointer, '/')+1:]
			switch mark := markAt(t, typ, place.pointer); {
			case mark.kind == "nonzero":
				if len(problems) == 0 {
					t.Errorf("%s of %s, marked nonzero, left out reads with no problem: %q", place.pointer, n.NodeID(), text)
				}
			case len(problems) != 0:
				if !conditional[key] || len(problems) != 1 || problems[0].Detail != "schema: node: missing property '"+key+"'" {
					t.Errorf("%s of %s, marked zero, left out gives %+v, want no problem, or the schema's missing property of a condition", place.pointer, n.NodeID(), problems)
				}
			default:
				nodes := Nodes(tree)
				if len(nodes) != 1 {
					t.Fatalf("%q gives %d nodes", text, len(nodes))
				}
				again, err := nodes[0].Print()
				if err != nil || again != text {
					t.Errorf("%s of %s, marked zero, left out reads as a node that prints %q (%v), not %q", place.pointer, n.NodeID(), again, err, text)
				}
				readAsZero++
			}
		}
	}
	if readAsZero < 5 {
		t.Errorf("%d members left out read as their zero value, fewer than the nodes hold", readAsZero)
	}
}

type documentInput struct {
	what string
	text []byte
}

func documentInputs(t *testing.T, docs []*yaml.Node, leftOut bool) []documentInput {
	t.Helper()
	var inputs []documentInput
	for i, doc := range docs {
		for _, place := range yamlPlaces(doc) {
			with := func(changed *yaml.Node) []byte {
				all := slices.Clone(docs)
				all[i] = changed
				return writeDocuments(t, all)
			}
			where := fmt.Sprintf("document %d %s", i+1, place.pointer)
			inputs = append(inputs, documentInput{where + " as null", with(changedAt(doc, place, false))}, documentInput{where + " empty", with(emptyAt(doc, place))})
			if leftOut && place.member {
				inputs = append(inputs, documentInput{where + " left out", with(changedAt(doc, place, true))})
			}
			if holder, last := holderAt(doc, place); holder.Content[last].Kind == yaml.ScalarNode {
				for _, name := range namesOfNothing() {
					if name != "" {
						inputs = append(inputs, documentInput{fmt.Sprintf("%s as %q", where, name), with(nameAt(doc, place, name))})
					}
				}
			}
		}
	}
	return inputs
}

func approvedDocuments(t *testing.T, data []byte) map[[2]int]string {
	t.Helper()
	var file struct {
		Nodes []struct {
			Versions []struct {
				Document string `json:"document"`
			} `json:"versions"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	documents := map[[2]int]string{}
	for i, n := range file.Nodes {
		for j, v := range n.Versions {
			documents[[2]int{i, j}] = v.Document
		}
	}
	return documents
}

type yamlScenarioInput struct {
	what     string
	fsys     fstest.MapFS
	approved bool
}

func yamlInputStates(fsys fstest.MapFS) (map[string]string, error) {
	scenario, err := ReadScenario(fsys)
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	for i := range scenario.Subjects {
		state, err := Derive(scenario.Input(i))
		if err != nil {
			return nil, err
		}
		prefix := fmt.Sprintf("%d/", i)
		for _, check := range state.Checks {
			states[prefix+"check/"+check.ID] = check.State
		}
		for _, statement := range state.Statements {
			states[prefix+"statement/"+statement.ID] = statement.State
			states[prefix+"own/"+statement.ID] = statement.Own
		}
	}
	return states, nil
}

func yamlStatesTowardTrue(before, after map[string]string) []string {
	var moved []string
	for key, state := range after {
		if state == "true" && before[key] != "true" || state == "met" && before[key] != "met" {
			moved = append(moved, key+" became "+state)
		}
	}
	slices.Sort(moved)
	return moved
}

func TestNoInputThatSaysNothingInASpecFileMovesAStateTowardTrue(t *testing.T) {
	t.Parallel()
	var read atomic.Int64
	t.Cleanup(func() {
		if read.Load() == 0 {
			t.Error("each input of the YAML documents of each scenario is refused, so the sweep could not see a state move")
		}
	})
	bases := sweepBases(t)
	for _, scenario := range slices.Sorted(maps.Keys(bases)) {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			base := bases[scenario]
			whole, err := yamlInputStates(base)
			if err != nil {
				t.Fatalf("the scenario: %v", err)
			}
			var inputs []yamlScenarioInput
			with := func(what string, change func(fsys fstest.MapFS)) {
				fsys := maps.Clone(base)
				change(fsys)
				inputs = append(inputs, yamlScenarioInput{what: what, fsys: fsys})
			}
			readBack := func(what string, text []byte) []*yaml.Node {
				docs := specDocuments(t, text)
				if got := writeDocuments(t, docs); string(got) != string(text) {
					t.Fatalf("%s written again by the sweep is %q, not %q", what, got, text)
				}
				return docs
			}
			files := 0
			for _, name := range slices.Sorted(maps.Keys(base)) {
				if path.Ext(name) != FileSuffix {
					continue
				}
				files++
				put := func(data []byte) func(fstest.MapFS) {
					return func(fsys fstest.MapFS) { fsys[name] = &fstest.MapFile{Data: data} }
				}
				with(name+" as null", put([]byte("null\n")))
				for _, in := range documentInputs(t, readBack(name, base[name].Data), true) {
					with(name+" "+in.what, put(in.text))
				}
			}
			if files == 0 {
				t.Fatal("the scenario holds no spec file, so the sweep read none")
			}
			documents := approvedDocuments(t, base["approved.json"].Data)
			for _, at := range slices.SortedFunc(maps.Keys(documents), func(a, b [2]int) int { return cmp.Or(a[0]-b[0], a[1]-b[1]) }) {
				where := fmt.Sprintf("approved.json /nodes/%d/versions/%d/document", at[0], at[1])
				for _, in := range documentInputs(t, readBack(where, []byte(documents[at])), false) {
					what := where + " " + in.what
					fsys := editTree(t, base, "approved.json", func(tree any) any {
						versions := tree.(map[string]any)["nodes"].([]any)[at[0]].(map[string]any)["versions"].([]any)
						versions[at[1]].(map[string]any)["document"] = string(in.text)
						return tree
					})
					if sameFiles(t, base, fsys) {
						t.Errorf("%s: the input's files are the base's, so the sweep wrote nothing", what)
						continue
					}
					inputs = append(inputs, yamlScenarioInput{what: what, fsys: fsys, approved: true})
				}
			}
			names, approved := 0, 0
			for _, in := range inputs {
				if strings.HasSuffix(in.what, ` as " "`) {
					names++
				}
				if in.approved {
					approved++
				}
			}
			type count [2]struct{ refused, same, moved int }
			var n count
			for _, c := range sweepChunks(t, "inputs", inputs, func(in yamlScenarioInput) string { return in.what }, func(t *testing.T, chunk []yamlScenarioInput) count {
				var c count
				for _, in := range chunk {
					k := &c[0]
					if in.approved {
						k = &c[1]
					}
					got, err := yamlInputStates(in.fsys)
					switch {
					case err != nil:
						k.refused++
					case maps.Equal(got, whole):
						k.same++
					default:
						k.moved++
						if toward := yamlStatesTowardTrue(whole, got); len(toward) > 0 {
							t.Errorf("%s: %s", in.what, strings.Join(toward, "; "))
						}
					}
				}
				return c
			}) {
				for i := range n {
					n[i].refused += c[i].refused
					n[i].same += c[i].same
					n[i].moved += c[i].moved
				}
			}
			refused, same, moved := n[0].refused+n[1].refused, n[0].same+n[1].same, n[0].moved+n[1].moved
			read.Add(int64(same + moved))
			t.Logf(`%d inputs of %d spec files and %d approved documents: %d refused, %d read as the whole scenario, %d read another state; %d of them a text written as " "`,
				len(inputs), files, len(documents), refused, same, moved, names)
			t.Logf("%d of them inputs of the approved documents: %d refused, %d read, %d of them as the whole scenario and %d as another state",
				approved, n[1].refused, n[1].same+n[1].moved, n[1].same, n[1].moved)
		})
	}
}
