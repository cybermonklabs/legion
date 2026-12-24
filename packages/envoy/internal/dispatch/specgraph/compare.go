package specgraph

import "slices"

type approvalKind int

const (
	unapprovedID approvalKind = iota
	unapprovedText
	removedID
	approvedNodeCount
	approvedOtherNode
	approvedNotAnID
	approvedNotPrinted
	approvedNoNode
	approvedOtherKind
	numApprovalKinds
)

var approvalKinds = [numApprovalKinds]string{
	unapprovedID:       "unapproved-id: the approved spec never held this id",
	unapprovedText:     "unapproved-text: the approved spec never held this text",
	removedID:          "removed-id: the approved spec removed this id and never held this text for it",
	approvedNodeCount:  "bad-approved-document: the document holds %d nodes, not one",
	approvedOtherNode:  "bad-approved-document: the document is of node %s, not %s",
	approvedNotAnID:    "bad-approved-document: %s %s is no id",
	approvedNotPrinted: "bad-approved-document: the document is not as Print writes it",
	approvedNoNode:     "bad-approved-document: %s %s names no node of the approved spec",
	approvedOtherKind:  "bad-approved-document: %s %s names %s, not %s",
}

type Holding struct {
	Present bool
	Version int
	Current bool
}

func (h Holding) holdsCurrent() bool {
	return h.Present && h.Current
}

type Comparison struct {
	Problems []Problem
	Holds    map[string]Holding
	Removed  []string
}

func Compare(files Tree, a Approved) Comparison {
	c := Comparison{Holds: map[string]Holding{}}
	texts := make(map[string]map[string]int, len(a.Nodes))
	for id, n := range a.Nodes {
		if !n.Removed {
			c.Holds[id] = Holding{}
		}
		texts[id] = map[string]int{}
		for _, v := range n.Versions {
			if text, problems := versionText(id, v); len(problems) == 0 {
				digest := Nodes(text)[0].Digest()
				texts[id][digest] = max(texts[id][digest], v.Version)
			}
		}
	}
	for _, f := range Nodes(files) {
		id := f.NodeID()
		approved, held := a.Nodes[id]
		version, approvedText := texts[id][f.Digest()]
		detail := ""
		switch {
		case !held:
			detail = approvalKinds[unapprovedID]
		case !approvedText && approved.Removed:
			detail = approvalKinds[removedID]
		case !approvedText:
			detail = approvalKinds[unapprovedText]
		case approved.Removed:
			if !slices.Contains(c.Removed, id) {
				c.Removed = append(c.Removed, id)
			}
		case !c.Holds[id].Present:
			c.Holds[id] = Holding{Present: true, Version: version, Current: version == approved.Versions[len(approved.Versions)-1].Version}
		}
		if detail != "" {
			c.Problems = append(c.Problems, idProblem(f.NodePos(), id, detail))
		}
	}
	SortProblems(c.Problems)
	slices.Sort(c.Removed)
	return c
}
