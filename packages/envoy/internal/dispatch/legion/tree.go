package legion

// tree.go holds the one step every tree walk takes (TreeAbove) and the one rule that places an
// issue in a tree (TreeChain and TreeRoot, dispatch://INFRA-1077). The Legion board places an
// issue in a tree to tell a root from a child and to count a root's unstarted children, and a
// second reader that placed issues by a rule of its own would put an issue in another tree than
// the board does.

// TreeNode is what the walk reads of one issue: the tree root the daemon named for it, the parent
// Dispatch records, and whether the walk may climb through it from a child below.
//
// Tree is the daemon's own `tree` for the issue, which names its top issue outright: ReadCurrent's
// Reported, empty where the newest good read named none, as no daemon before dispatch://INFRA-980
// names one. It is a fact of the project and not of any window, so a population answers it for
// every issue the daemon named one for, not for the issues one report happens to read.
//
// Legion is one rule, the same for every reader, and IsLegionIssue is its code: an issue is a
// Legion issue when the daemon reports it (ReadCurrent's Reported) or when it carries Legion phase
// work, a worker event or a handoff (dispatch://INFRA-1077's spec, "The top issue of a tree"). A
// population answers it for the issues it holds and false for the rest. An issue that left the
// daemon's state is still a Legion issue, so a child of it still climbs through it. TreeChain is
// the one walk that reads this field, and where the reading makes that walk stop is stated once,
// in TreeChain's own words.
//
// Both halves are facts of the project and not of any window: the daemon's half is ReadCurrent's,
// and the phase work is read over the whole log of every handoff and every Legion role session's
// event (PhaseWorkKeys), or only for some issues, as the board reads it for the issues its walk can
// climb onto that the daemon reports nothing of, each from all of those issues' own rows
// (PhaseWorkOf), which is the whole log's answer for each of them.
type TreeNode struct {
	Tree   string
	Parent string
	Legion bool
}

func IsLegionIssue(key string, reported map[string]string, phaseWork map[string]struct{}) bool {
	if _, held := reported[key]; held {
		return true
	}
	_, worked := phaseWork[key]
	return worked
}

func TreeRoot(key string, lookup func(key string) (TreeNode, bool)) string {
	chain := TreeChain(key, lookup)
	return chain[len(chain)-1]
}

// TreeAbove is the one step every tree walk takes: the issue above key, and "" where no issue
// stands above it. The daemon's own `tree` names the top issue of the tree outright, so the step
// reads it before any parent link, and an issue the daemon reports as its own tree has nothing
// above it. Where no read carried a `tree`, the step takes the parent Dispatch records.
//
// fromParent is whether the step took the parent link, and it is false where the step took a
// reported `tree` or found nothing above the issue. A walk that treats the two links
// differently — TreeChain stops below a parent that is not a Legion issue, and takes a
// reported `tree` whatever the issue it names — branches on this answer and never reads the
// fields a second time, so the order the step reads them in is stated here alone.
//
// The step carries no stopping rule beyond "no issue stands above this one". Where a walk stops
// is the walk's own rule: TreeChain places an issue in one tree, and it stops below a parent that
// is not a Legion issue; the rule and the reason for it are in TreeChain's doc below. A caller
// that needs another stopping rule writes a rule with a name and a reason of its own, and never a
// copy of that one.
func TreeAbove(key string, node TreeNode) (above string, fromParent bool) {
	if node.Tree != "" {
		if node.Tree == key {
			return "", false
		}
		return node.Tree, false
	}
	if node.Parent == "" {
		return "", false
	}
	return node.Parent, true
}

func TreeChain(key string, lookup func(key string) (TreeNode, bool)) []string {
	chain := []string{key}
	seen := map[string]bool{}
	for {
		current := chain[len(chain)-1]
		if seen[current] {
			return chain
		}
		seen[current] = true
		node, known := lookup(current)
		if !known {
			return chain
		}
		above, fromParent := TreeAbove(current, node)
		if above == "" {
			return chain
		}
		if fromParent {
			if up, known := lookup(above); !known || !up.Legion {
				return chain
			}
		}
		chain = append(chain, above)
	}
}
