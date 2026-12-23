package specgraph

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

type ApprovedVersion struct {
	Version  int       `json:"version" input:"nonzero"`
	At       time.Time `json:"at" input:"nonzero"`
	Document string    `json:"document" input:"nonzero"`
}

// ApprovedNode is one statement, check, component, interface or term of the approved spec, with
// each text that it held, oldest first. The newest version is its current text, unless the
// approved spec removed the node: a removed node has no current text, and its id is never used
// for another text (R1). PartlyChecked marks a statement whose checks decide only part of it, as
// the reviewer of its level judged (R10). A caller that builds an Approved and leaves Removed and
// PartlyChecked false gives a node that the approved spec keeps, and a statement whose checks
// decide all of it; approved.json sets both of each node, and ReadApproved refuses a node that
// leaves one out (approvedFileNode).
type ApprovedNode struct {
	ID            string            `json:"id" input:"nonzero"`
	Removed       bool              `json:"removed" input:"zero: a node that the approved spec keeps"`
	PartlyChecked bool              `json:"partly_checked" input:"zero: a statement whose checks decide all of it"`
	Versions      []ApprovedVersion `json:"versions" input:"nonzero"`
}

type Approved struct {
	Nodes map[string]ApprovedNode `input:"zero: no node"`
}

type approvedFile struct {
	Nodes []approvedFileNode `json:"nodes" input:"nonzero"`
}

type approvedFileNode struct {
	ID            string            `json:"id" input:"nonzero"`
	Removed       *bool             `json:"removed" input:"present: false is a node that the approved spec keeps"`
	PartlyChecked *bool             `json:"partly_checked" input:"present: false is a statement whose checks decide all of it"`
	Versions      []ApprovedVersion `json:"versions" input:"nonzero"`
}

func (n approvedFileNode) node() ApprovedNode {
	return ApprovedNode{ID: n.ID, Removed: n.Removed != nil && *n.Removed, PartlyChecked: n.PartlyChecked != nil && *n.PartlyChecked, Versions: n.Versions}
}

func (n approvedFileNode) unsetFault() error {
	switch {
	case n.Removed == nil:
		return fmt.Errorf("specgraph: approved node %s: it sets no removed; a node that the approved spec keeps sets false", quoted(n.ID))
	case n.PartlyChecked == nil:
		return fmt.Errorf("specgraph: approved node %s: it sets no partly_checked; a statement whose checks decide all of it sets false", quoted(n.ID))
	}
	return nil
}

const timeForm = `<RFC 3339 time with an upper-case T, and Z or an offset such as +01:00>`

const approvedForm = `{"nodes":[{"id":"<id>","removed":<true or false>,"partly_checked":<true or false>,"versions":[{"version":<whole number from 1>,"at":"` + timeForm + `","document":"<document>"}, …]}, …]}`

func ReadApproved(r io.Reader) (Approved, error) {
	var file approvedFile
	if err := decodeJSONFrom(r, &file, approvedForm); err != nil {
		return Approved{}, fmt.Errorf("specgraph: approved spec: %w", err)
	}
	return file.approved()
}

// WriteApproved writes a to w as approved.json (approvedFile), the nodes in the order of their ids,
// and a line break after it, so ReadApproved reads back a and two writes of a give the same bytes.
// It writes removed and partly_checked of each node, false too. For an approved spec that
// ReadApproved would refuse, such as a node under another id than its own, it writes nothing and
// answers the fault.
func WriteApproved(w io.Writer, a Approved) error {
	nodes := make([]ApprovedNode, 0, len(a.Nodes))
	file := approvedFile{Nodes: make([]approvedFileNode, 0, len(a.Nodes))}
	for _, id := range slices.Sorted(maps.Keys(a.Nodes)) {
		n := a.Nodes[id]
		if err := n.keyFault(id); err != nil {
			return err
		}
		nodes = append(nodes, n)
		file.Nodes = append(file.Nodes, approvedFileNode{ID: n.ID, Removed: &n.Removed, PartlyChecked: &n.PartlyChecked, Versions: n.Versions})
	}
	if err := approvedFault(nodes, nil); err != nil {
		return err
	}
	data, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("specgraph: approved spec: %w", err)
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

func (f approvedFile) approved() (Approved, error) {
	if f.Nodes == nil {
		return Approved{}, errors.New(`specgraph: approved spec: it holds no "nodes" list`)
	}
	nodes := make([]ApprovedNode, len(f.Nodes))
	for i, n := range f.Nodes {
		nodes[i] = n.node()
	}
	if err := approvedFault(nodes, f.Nodes); err != nil {
		return Approved{}, err
	}
	a := Approved{Nodes: make(map[string]ApprovedNode, len(nodes))}
	for _, n := range nodes {
		a.Nodes[n.ID] = n
	}
	return a, nil
}

func approvedFault(nodes []ApprovedNode, read []approvedFileNode) error {
	texts := make([][]Node, len(nodes))
	kinds := make(map[string]string, len(nodes))
	for i, n := range nodes {
		if _, twice := kinds[n.ID]; twice {
			return fmt.Errorf("specgraph: approved spec: node %s is in the approved spec two times", quoted(n.ID))
		}
		var err error
		if texts[i], err = n.texts(); err != nil {
			return err
		}
		kinds[n.ID] = texts[i][len(texts[i])-1].KindName()
	}
	for _, n := range read {
		if err := n.unsetFault(); err != nil {
			return err
		}
	}
	var current []Statement
	for i, n := range nodes {
		for j, text := range texts[i] {
			if detail := relationFault(text, kinds, j == len(texts[i])-1 && !n.Removed); detail != "" {
				return fmt.Errorf("specgraph: approved node %s version %d: %s (line %d of its document)", quoted(n.ID), n.Versions[j].Version, detail, text.NodePos().Line)
			}
		}
		if s, isStatement := texts[i][len(texts[i])-1].(Statement); isStatement && !n.Removed {
			current = append(current, s)
		}
	}
	if loops := findLoops(statementEdges(current)); len(loops) > 0 {
		return fmt.Errorf("specgraph: approved spec: loop: %s", loopDetail(loops[0]))
	}
	return nil
}

func (n ApprovedNode) texts() ([]Node, error) {
	switch {
	case n.ID == "":
		return nil, errors.New("specgraph: approved spec: a node has no id")
	case len(n.Versions) == 0:
		return nil, fmt.Errorf("specgraph: approved node %s: it has no version", quoted(n.ID))
	}
	texts := make([]Node, len(n.Versions))
	for i, v := range n.Versions {
		fault := ""
		switch {
		case v.Version < 1 || i > 0 && v.Version <= n.Versions[i-1].Version:
			fault = "the versions are 1 and more, oldest first"
		case v.At.IsZero():
			fault = "it has no time"
		case i > 0 && v.At.Before(n.Versions[i-1].At):
			fault = fmt.Sprintf("it is older than version %d", n.Versions[i-1].Version)
		default:
			if text, problems := versionText(n.ID, v); len(problems) != 0 {
				fault = fmt.Sprintf("%s (line %d of its document)", problems[0].Detail, problems[0].Pos.Line)
			} else {
				texts[i] = Nodes(text)[0]
			}
		}
		if fault != "" {
			return nil, fmt.Errorf("specgraph: approved node %s version %d: %s", quoted(n.ID), v.Version, fault)
		}
	}
	return texts, nil
}

func (n ApprovedNode) keyFault(id string) error {
	if n.ID != id {
		return fmt.Errorf("specgraph: approved spec: node %s is under the id %s", quoted(n.ID), quoted(id))
	}
	return nil
}

// Current is the tree of the current text of each node that the approved spec did not remove.
// Each node is at the position "approved <id> version <n>", line 1. A caller that builds an
// Approved itself, as the pilot does from the store, can give a document that ReadApproved would
// refuse: Current leaves that node out and gives each problem of its document (versionText), or the
// problem of its relation that names no node of the approved spec of the kind that it needs
// (relationFault). It leaves out a node with no version too, which approvedFault refuses.
func (a Approved) Current() (Tree, []Problem) {
	var tree Tree
	var problems []Problem
	kinds := make(map[string]string, len(a.Nodes))
	var kept []Node
	for id, n := range a.Nodes {
		if len(n.Versions) == 0 {
			continue
		}
		text, refused := versionText(id, n.Versions[len(n.Versions)-1])
		if len(refused) == 0 {
			kinds[id] = Nodes(text)[0].KindName()
		}
		switch {
		case n.Removed:
		case len(refused) != 0:
			problems = append(problems, refused...)
		default:
			kept = append(kept, Nodes(text)[0])
		}
	}
	for _, k := range kept {
		if detail := relationFault(k, kinds, true); detail != "" {
			problems = append(problems, idProblem(k.NodePos(), k.NodeID(), detail))
			continue
		}
		k.addTo(&tree)
	}
	slices.SortFunc(tree.Statements, func(x, y Statement) int { return cmp.Compare(x.ID, y.ID) })
	slices.SortFunc(tree.Checks, func(x, y Check) int { return cmp.Compare(x.ID, y.ID) })
	slices.SortFunc(tree.Components, func(x, y Component) int { return cmp.Compare(x.ID, y.ID) })
	slices.SortFunc(tree.Terms, func(x, y Term) int { return cmp.Compare(x.ID, y.ID) })
	SortProblems(problems)
	return tree, problems
}

func (a Approved) Since(id string) time.Time {
	n, held := a.Nodes[id]
	if !held || n.Removed || len(n.Versions) == 0 {
		return time.Time{}
	}
	return n.Versions[len(n.Versions)-1].At
}

func versionText(id string, v ApprovedVersion) (Tree, []Problem) {
	name := fmt.Sprintf("approved %s version %d", id, v.Version)
	tree, problems := Parse(map[string][]byte{name: []byte(v.Document)})
	printedFormUnchecked := slices.ContainsFunc(problems, func(p Problem) bool { return p.Effect == LosesNode })
	problems = slices.DeleteFunc(problems, func(p Problem) bool { return p.Rule == "schema" })
	if len(problems) != 0 {
		return Tree{}, problems
	}
	refuse := func(kind approvalKind, args ...any) (Tree, []Problem) {
		return Tree{}, []Problem{idProblem(Position{File: name, Line: 1}, id, fmt.Sprintf(approvalKinds[kind], args...))}
	}
	nodes := Nodes(tree)
	switch {
	case len(nodes) != 1:
		return refuse(approvedNodeCount, len(nodes))
	case nodes[0].NodeID() != id:
		return refuse(approvedOtherNode, quoted(nodes[0].NodeID()), quoted(id))
	}
	if member, value, found := notAnID(nodes[0]); found {
		return refuse(approvedNotAnID, member, quoted(value))
	}
	if printedFormUnchecked {
		if printed, err := nodes[0].Print(); err != nil || printed != v.Document {
			return refuse(approvedNotPrinted)
		}
	}
	return tree, nil
}

func notAnID(node Node) (member, value string, found bool) {
	type place struct {
		member, value string
		entry         bool
	}
	entries := func(member string, ids []string) []place {
		places := make([]place, len(ids))
		for i, id := range ids {
			places[i] = place{member, id, true}
		}
		return places
	}
	var places []place
	switch n := node.(type) {
	case Statement:
		places = slices.Concat([]place{{"id", n.ID, false}, {"parent", n.Parent, false}}, entries("serves", n.Serves), entries("about", n.About))
	case Check:
		places = []place{{"id", n.ID, false}, {"serves", n.Serves, false}}
	case Component:
		places = slices.Concat([]place{{"id", n.ID, false}, {"parent", n.Parent, false}}, entries("joins", n.Joins))
	case Term:
		places = []place{{"id", n.ID, false}}
	}
	for _, p := range places {
		if (p.entry || p.value != "") && !isIDShape(p.value) {
			return p.member, p.value, true
		}
	}
	return "", "", false
}

func relationFault(node Node, kinds map[string]string, current bool) string {
	for _, r := range relationsOf(node) {
		kind, held := kinds[r.id]
		switch {
		case !held:
			return fmt.Sprintf(approvalKinds[approvedNoNode], r.member, quoted(r.id))
		case current && !slices.Contains(r.kinds, kind):
			wanted := make([]string, len(r.kinds))
			for i, k := range r.kinds {
				wanted[i] = withArticle(k)
			}
			return fmt.Sprintf(approvalKinds[approvedOtherKind], r.member, quoted(r.id), withArticle(kind), strings.Join(wanted, " or "))
		}
	}
	return ""
}

type relation struct {
	member, id string
	kinds      []string
}

func relationsOf(node Node) []relation {
	var relations []relation
	add := func(rule relationRule, ids ...string) {
		for _, id := range ids {
			relations = append(relations, relation{rule.member, id, rule.kinds})
		}
	}
	switch n := node.(type) {
	case Statement:
		if n.Parent != "" {
			add(statementParent, n.Parent)
		}
		add(statementServes, n.Serves...)
		add(statementAbout, n.About...)
	case Check:
		add(checkServes, n.Serves)
	case Component:
		if n.Parent != "" {
			add(componentParent, n.Parent)
		}
		add(componentJoins, n.Joins...)
	}
	return relations
}

func withArticle(kind string) string {
	if strings.ContainsRune("aeiou", rune(kind[0])) {
		return "an " + kind
	}
	return "a " + kind
}

func idProblem(pos Position, id, detail string) Problem {
	if id == "" {
		id = "-"
	}
	rule, _, _ := strings.Cut(detail, ":")
	return Problem{Pos: pos, Node: id, Rule: rule, Detail: detail}
}

// SortProblems sorts problems by file, line, node, rule and detail: the order of every list of
// problems that this package gives, so a caller that joins two lists sorts them the same way.
func SortProblems(problems []Problem) {
	slices.SortFunc(problems, func(a, b Problem) int {
		return cmp.Or(cmp.Compare(a.Pos.File, b.Pos.File), cmp.Compare(a.Pos.Line, b.Pos.Line), cmp.Compare(a.Node, b.Node),
			cmp.Compare(a.Rule, b.Rule), cmp.Compare(a.Detail, b.Detail))
	})
}
