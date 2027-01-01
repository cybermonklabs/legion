package cireport

import (
	"encoding/json"
	"maps"
	"slices"
)

// FoldDeclarations answers the declaration list of the checks of the evidence's issue over
// candidates, the evidence of the commits of one pull request or branch that the caller read
// (ReadEvidence), newest first. It folds their lists from the oldest candidate's oldest report to
// the newest: a check keeps each test that the newer list declares in the candidate's branch
// scope, and each test that an earlier list declared unless the newer list shows that its
// declaring file changed since the list that last held it. A list shows that only where both
// lists name their tree, the trees differ, and the newer list holds that file at another blob or
// not at all; so a list that leaves a declaration out at a tree that kept its file, or that does
// not say which files it read, does not remove it. An accepted empty inventory removes on those
// terms; a candidate with no report changes nothing, and with no report at all the answer is nil.
// Keys are check block IDs, and values are sorted test IDs, regardless of outcome or freshness.
func FoldDeclarations(candidates []Evidence) map[string][]string {
	var declared held
	var folded bool
	for i := len(candidates) - 1; i >= 0; i-- {
		var read bool
		declared, read = candidates[i].follow(declared, "")
		folded = folded || read
	}
	if !folded {
		return nil
	}
	return declared.lists()
}

// Declarations answers FoldDeclarations of the evidence alone.
func (e Evidence) Declarations() map[string][]string {
	declared, folded := e.follow(nil, "")
	if !folded {
		return nil
	}
	return declared.lists()
}

type held map[string]map[string]declaringFiles

func (e Evidence) follow(declared held, checkID string) (held, bool) {
	var folded bool
	for i := len(e.reports) - 1; i >= 0; i-- {
		r := e.reports[i]
		if r.compatible && e.basis.matches(r.Observation) {
			declared, folded = declared.follow(r, e.basis.branchApplies, checkID), true
		}
	}
	return declared, folded
}

func (h held) follow(r reportAt, applies func(string) bool, checkID string) held {
	next := held{}
	for block, bound := range r.bound {
		if checkID != "" && block != checkID {
			continue
		}
		for _, b := range bound {
			if applies == nil || applies(b.branch) {
				next.add(block, b.testID, r.files)
			}
		}
	}
	for block, tests := range h {
		for testID, files := range tests {
			if _, declared := next[block][testID]; !declared && !fileChanged(files, r.files, testID) {
				next.add(block, testID, files)
			}
		}
	}
	return next
}

func (h held) add(block, testID string, files declaringFiles) {
	if h[block] == nil {
		h[block] = map[string]declaringFiles{}
	}
	h[block][testID] = files
}

func (h held) lists() map[string][]string {
	lists := make(map[string][]string, len(h))
	for block, tests := range h {
		lists[block] = slices.Sorted(maps.Keys(tests))
	}
	return lists
}

type declaringFiles struct {
	tree  string
	blobs map[string]string
	files map[string]string
}

func readDeclaringFiles(raw []byte) (declaringFiles, error) {
	var inventory struct {
		Tree  string `json:"tree"`
		Files []struct {
			Path string `json:"path"`
			Blob string `json:"blob"`
		} `json:"files"`
		Declarations []struct {
			TestID string `json:"test_id"`
			File   string `json:"file"`
		} `json:"declarations"`
	}
	if len(raw) == 0 || string(raw) == "null" {
		return declaringFiles{}, nil
	}
	if err := json.Unmarshal(raw, &inventory); err != nil {
		return declaringFiles{}, err
	}
	out := declaringFiles{tree: inventory.Tree, blobs: map[string]string{}, files: map[string]string{}}
	for _, file := range inventory.Files {
		out.blobs[file.Path] = file.Blob
	}
	for _, declaration := range inventory.Declarations {
		out.files[declaration.TestID] = declaration.File
	}
	return out, nil
}

func fileChanged(holder, other declaringFiles, testID string) bool {
	path := holder.files[testID]
	blob := holder.blobs[path]
	return blob != "" && holder.tree != "" && other.tree != "" && other.tree != holder.tree && other.blobs[path] != blob
}
