package legion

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
