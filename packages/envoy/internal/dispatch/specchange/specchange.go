// Package specchange reads the change request of an issue: the requirement, check and component
// blocks of the issue's spec and Verification document, each mapped to the node of The Spec of
// the same id (D2 of the work-units plan). A block of an issue writes The Spec's relations in
// attributes of its own, apart from what the issue's own blocks name (a check's `serves` points at
// a requirement block of the issue): a statement's parent is `under`, the statements it supports
// are `supports`, a check's statement is `statement`, and a component's parent is `under`. Each
// names the approved version its writer read in `base`, absent for a node the writer adds, and
// `removes` asks for the node's removal. FromBlocks reads each block's attributes and body into
// the node of The Spec, writes that node as its YAML document of The Spec's files (specgraph's
// Print) and reads the document back through specgraph's one reader (specgraph.Parse), so a block
// reads as The Spec's files read the same node and is held to the same schema. Classify compares
// each node with the approved spec.
package specchange

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

// The kinds of node a request holds, as specgraph names them.
const (
	KindStatement = "statement"
	KindCheck     = "check"
	KindComponent = "component"
	KindInterface = "interface"
)

// blockTypes is each block type of an issue that holds a node of The Spec.
var blockTypes = []string{"requirement", "check", "component"}

// checkFields is the three fields of a check block's body, in the order they must come, each
// starting a line as its marker followed by a space.
var checkFields = [...]string{"Claim:", "Procedure:", "Failing example:"}

// IsSpecBlock is whether a block of type typ holds a node of The Spec.
func IsSpecBlock(typ string) bool {
	return slices.Contains(blockTypes, typ)
}

// Block is one requirement, check or component block of an issue: its address and its text, the
// block as a document holding it alone renders it (BlockText), from its opening line to its
// closing one.
type Block struct {
	Address string
	Text    string
}

// Proposal is one node of The Spec a request holds: its id, its kind, the node as specgraph holds
// it (a specgraph.Statement, specgraph.Check or specgraph.Component), the approved version its
// writer read (0 for none), whether it asks for the node's removal, and the block it was read from.
type Proposal struct {
	ID      string
	Kind    string
	Node    specgraph.Node
	Base    int
	Removes bool
	Block   string
}

// Request is an issue's change request: each node it holds, in the order of its blocks, and each
// problem of a block that gives no node, or gives one specgraph's parser finds a fault in.
type Request struct {
	Issue     string
	Proposals []Proposal
	Problems  []specgraph.Problem
}

// FromBlocks reads the request of the issue from its blocks, in their order. A block whose opening
// line no parser reads, or whose base is no whole number from 1, gives a problem and no node; a
// block of another type is passed over.
func FromBlocks(issue string, blocks []Block) Request {
	request := Request{Issue: issue}
	for _, block := range blocks {
		proposal, problems, ok := fromBlock(block)
		request.Problems = append(request.Problems, problems...)
		if ok {
			request.Proposals = append(request.Proposals, proposal)
		}
	}
	return request
}

// fromBlock maps one block to its node: its opening line's attributes and its body, read as The
// Spec's file form reads the same fields (readNode), then written as the node's document and read
// back by specgraph.Parse as one file named for the block.
func fromBlock(block Block) (Proposal, []specgraph.Problem, bool) {
	lines := strings.Split(strings.ReplaceAll(block.Text, "\r\n", "\n"), "\n")
	pos := specgraph.Position{File: block.Address, Line: 1}
	refuse := func(id, detail string) (Proposal, []specgraph.Problem, bool) {
		rule, _, _ := strings.Cut(detail, ":")
		return Proposal{}, []specgraph.Problem{{Pos: pos, Node: idOrDash(id), Rule: rule, Detail: detail}}, false
	}
	name, attrs, ok := pmdoc.ParseTypedDirectiveOpen(lines[0])
	if !ok {
		return refuse("", "bad-block-line: the line opens no block")
	}
	if !IsSpecBlock(name) {
		return Proposal{}, nil, false
	}
	id := attrText(attrs, pmdoc.BlockIDAttr)
	proposal := Proposal{ID: id, Block: block.Address, Removes: attrText(attrs, "removes") == "true"}
	if base := attrText(attrs, "base"); base != "" {
		number, err := strconv.Atoi(base)
		if err != nil || number < 1 {
			return refuse(id, fmt.Sprintf("bad-base: base %q is no approved version, a whole number from 1", base))
		}
		proposal.Base = number
	}
	body := lines[1:]
	for len(body) > 0 && strings.TrimSpace(body[len(body)-1]) == "" {
		body = body[:len(body)-1]
	}
	if len(body) > 0 && strings.TrimRight(body[len(body)-1], " \t") == ":::" {
		body = body[:len(body)-1]
	}
	for i, line := range body {
		body[i] = strings.TrimRight(line, " \t")
	}
	node, detail := readNode(name, id, attrs, body)
	if detail != "" {
		return refuse(id, detail)
	}
	document, err := node.Print()
	if err != nil {
		return refuse(id, "unprintable: "+err.Error())
	}
	tree, problems := specgraph.Parse(map[string][]byte{block.Address: []byte(document)})
	nodes := specgraph.Nodes(tree)
	if len(nodes) != 1 {
		if len(problems) == 0 {
			problems = []specgraph.Problem{{Pos: pos, Node: idOrDash(id), Rule: "bad-block", Detail: "bad-block: the block reads as no node of The Spec"}}
		}
		return Proposal{}, problems, false
	}
	proposal.Node = nodes[0]
	proposal.Kind = nodes[0].KindName()
	return proposal, problems, true
}

// readNode is the node of The Spec that a block of type name with the id id, the attributes attrs
// and the body lines body holds, each field as The Spec's file form names it: a statement's kind,
// its parent from under, the statements it serves from supports and what it is about from about,
// its text the body; a check's statement from statement, its subject, procedure, test part and time
// limit, and its claim, procedure and failing example from the three fields of its body; a
// component's name, its parent from under, what an interface joins, and its purpose the body. A list
// is the ids its attribute names, separated by white space, sorted and unique. A block that gives no
// node answers why, as a problem's detail that begins with its rule.
func readNode(name, id string, attrs pmdoc.Attrs, body []string) (specgraph.Node, string) {
	switch name {
	case "requirement":
		return specgraph.Statement{
			ID: id, Text: bodyText(body), Kind: specgraph.Kind(attrText(attrs, "kind")), Parent: attrText(attrs, "under"),
			Serves: idList(attrText(attrs, "supports")), About: idList(attrText(attrs, "about")),
		}, ""
	case "check":
		c := specgraph.Check{
			ID: id, Serves: attrText(attrs, "statement"), Subject: specgraph.Subject(attrText(attrs, "subject")),
			Procedure: specgraph.Procedure(attrText(attrs, "procedure")),
		}
		if runner, selector, job := attrText(attrs, "runner"), attrText(attrs, "selector"), attrText(attrs, "job"); runner != "" || selector != "" || job != "" {
			c.Test = &specgraph.Test{Runner: runner, Selector: selector, Job: job}
		}
		if limit := attrText(attrs, "time_limit"); limit != "" {
			d, err := time.ParseDuration(limit)
			if err != nil || d <= 0 {
				return nil, fmt.Sprintf("bad-time-limit: time limit %q is no positive Go duration", limit)
			}
			c.TimeLimit = d
		}
		fields, detail := checkBody(body)
		if detail != "" {
			return nil, detail
		}
		c.Claim, c.ProcedureText, c.FailingExample = fields[0], fields[1], fields[2]
		return c, ""
	default:
		c := specgraph.Component{ID: id, Name: attrText(attrs, "name"), Purpose: bodyText(body), Parent: attrText(attrs, "under"),
			Joins: idList(attrText(attrs, "joins"))}
		switch kind := attrText(attrs, "kind"); kind {
		case "":
		case "interface":
			c.Interface = true
		default:
			return nil, fmt.Sprintf("bad-component-kind: kind %q is no kind of component; a component names none, an interface names interface", kind)
		}
		return c, ""
	}
}

// checkBody is the claim, the procedure and the failing example of a check block's body, each the
// text after its marker (checkFields) to the next marker, or why the body holds them in no order the
// file form reads: a line before the first marker, or a marker that comes after a later one.
func checkBody(body []string) ([len(checkFields)]string, string) {
	const order = "bad-field-order: a check's body holds Claim:, Procedure: and Failing example:, in that order"
	var fields [len(checkFields)][]string
	current, next := -1, 0
	for _, line := range body {
		if k, rest, ok := fieldStart(line); ok {
			if k < next {
				return [len(checkFields)]string{}, order
			}
			current, next = k, k+1
			fields[k] = []string{rest}
			continue
		}
		if current < 0 {
			if line != "" {
				return [len(checkFields)]string{}, order
			}
			continue
		}
		fields[current] = append(fields[current], line)
	}
	var texts [len(checkFields)]string
	for k := range fields {
		texts[k] = bodyText(fields[k])
	}
	return texts, ""
}

// fieldStart reads line as the first line of a check's field: the field's index and the rest of the
// line after its marker and one space.
func fieldStart(line string) (int, string, bool) {
	for k, marker := range checkFields {
		if line == marker {
			return k, "", true
		}
		if rest, ok := strings.CutPrefix(line, marker+" "); ok {
			return k, rest, true
		}
	}
	return 0, "", false
}

// bodyText is the text of lines: without leading and trailing blank lines, joined with "\n".
func bodyText(lines []string) string {
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// idList is the ids value names, separated by white space, sorted and unique; nil when it names
// none.
func idList(value string) []string {
	ids := strings.Fields(value)
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// attrText is the value of one attribute of an opening line as text: a string as written, a
// boolean as true or false, "" when the line does not write it.
func attrText(attrs pmdoc.Attrs, name string) string {
	switch value := attrs[name].(type) {
	case string:
		return value
	case bool:
		return strconv.FormatBool(value)
	case nil:
		return ""
	default:
		return fmt.Sprint(value)
	}
}

// idOrDash is id, or "-" for a block that names none, as specgraph names a node of no id.
func idOrDash(id string) string {
	if id == "" {
		return "-"
	}
	return id
}

// The ways a proposal stands to the approved spec (Classify).
const (
	// Context is a node equal to the approved version its base names: no change.
	Context = "context"
	// Added is a node the approved spec does not hold, written with no base.
	Added = "added"
	// Changed is a node whose fields differ from the current approved version its base names.
	Changed = "changed"
	// Removed is a node whose block asks for its removal at the current approved version.
	Removed = "removed"
)

// Change is one proposal and how it stands to the approved spec.
type Change struct {
	Proposal
	What string
}

// Stale is one proposal written against a version that is not the current approved one: Base is
// the version the writer read (0 for none) and Current the approved spec's current version (0 where
// it holds none, or removed the node, which RemovedNode says).
type Stale struct {
	ID          string
	Base        int
	Current     int
	RemovedNode bool
}

// Classify compares each proposal of request with the approved spec: a node whose base is the
// approved spec's current version is context when it equals that version's text and changed or
// removed otherwise; a node with no base that the approved spec never held is added; any other is
// stale - a base that is not current, a base on a node the approved spec never held, no base on a
// node it holds, or any base on a node it removed. A removed node written again with no base is
// added here, and refused where the approved spec is judged (specgraph.Validate's retired-id). A
// removal of a node the approved spec never held is a problem of the request: it removes nothing.
func Classify(request Request, approved specgraph.Approved) (changes []Change, stale []Stale, problems []specgraph.Problem, err error) {
	for _, proposal := range request.Proposals {
		node, held := approved.Nodes[proposal.ID]
		removed := held && node.Removed
		current := 0
		if held && !removed {
			current = node.Versions[len(node.Versions)-1].Version
		}
		switch {
		case !held && proposal.Base == 0:
			if proposal.Removes {
				problems = append(problems, specgraph.Problem{Pos: specgraph.Position{File: proposal.Block, Line: 1}, Node: proposal.ID,
					Rule: "removes-nothing", Detail: "removes-nothing: the approved spec holds no node " + proposal.ID + " to remove"})
				continue
			}
			changes = append(changes, Change{Proposal: proposal, What: Added})
		case removed && proposal.Base == 0:
			changes = append(changes, Change{Proposal: proposal, What: Added})
		case !held || removed || proposal.Base != current:
			stale = append(stale, Stale{ID: proposal.ID, Base: proposal.Base, Current: current, RemovedNode: removed})
		default:
			text, err := VersionNode(proposal.ID, node.Versions[len(node.Versions)-1])
			if err != nil {
				return nil, nil, nil, err
			}
			switch {
			case proposal.Removes:
				changes = append(changes, Change{Proposal: proposal, What: Removed})
			case text.Digest() == proposal.Node.Digest():
				changes = append(changes, Change{Proposal: proposal, What: Context})
			default:
				changes = append(changes, Change{Proposal: proposal, What: Changed})
			}
		}
	}
	return changes, stale, problems, nil
}

// VersionNode is the node one approved version of id holds, read from its printed document. A
// problem of the schema passes, as specgraph's reader of the approved spec passes it: an approved
// text that breaks a rule of the files, such as a check with no failing example, reads as its node,
// so a change can name it at its base and change or remove it. Where such a problem can lose the
// node, the reader did not compare the document with the one Print writes for its node, so this
// compares them, as specgraph's reader does. Every other problem of the reader fails.
func VersionNode(id string, version specgraph.ApprovedVersion) (specgraph.Node, error) {
	tree, problems := specgraph.Parse(map[string][]byte{"approved": []byte(version.Document)})
	printedFormUnchecked := slices.ContainsFunc(problems, func(p specgraph.Problem) bool { return p.Effect == specgraph.LosesNode })
	problems = slices.DeleteFunc(problems, func(p specgraph.Problem) bool { return p.Rule == "schema" })
	nodes := specgraph.Nodes(tree)
	if len(nodes) != 1 || len(problems) > 0 {
		return nil, fmt.Errorf("specchange: version %d of the approved node %s holds no one node: %v", version.Version, id, problems)
	}
	if printedFormUnchecked {
		if printed, err := nodes[0].Print(); err != nil || printed != version.Document {
			return nil, fmt.Errorf("specchange: version %d of the approved node %s is not the document Print writes for its node", version.Version, id)
		}
	}
	return nodes[0], nil
}

// Digest is the digest of a node's content apart from its position (specgraph's Digest), "" for a
// value that is no node.
func Digest(node any) string {
	if n, ok := node.(specgraph.Node); ok {
		return n.Digest()
	}
	return ""
}

// IsCheck is whether change writes a check.
func (c Change) IsCheck() bool { return c.Kind == KindCheck }

// Writes is whether the change writes the approved spec: an added, changed or removed node.
func (c Change) Writes() bool { return c.What != Context }

// SortStale orders stale proposals by id, as a refusal names them.
func SortStale(stale []Stale) {
	slices.SortFunc(stale, func(a, b Stale) int { return strings.Compare(a.ID, b.ID) })
}
