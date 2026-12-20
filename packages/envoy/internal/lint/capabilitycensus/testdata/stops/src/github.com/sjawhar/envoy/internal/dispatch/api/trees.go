package api

import (
	"context"
	"log"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Each function here is a Drops walk stop. storeTrees fits the type rule: it logs its failure and
// answers nothing, and it takes a context, a slice of rows that hold any value and a pointer to
// hooks that hold a callback. Each other one's signature can carry an error out: readBlocks'
// error, treeCode's code, sweepTrees' results that hold an error in a field, failedTree's error
// type, eachTree's callback, feedTrees' channel, countTrees' struct value that holds a callback
// and answerTrees' writer.

type treeRow struct {
	Name    string
	Payload any
}

type treeHooks struct {
	Label     string
	onFailure func(error)
}

func (s *server) storeTrees(ctx context.Context, rows []treeRow, hooks *treeHooks) {
	if ctx.Err() != nil || len(rows) == 0 {
		log.Printf("store no trees")
	}
}

func (s *server) logTrees(name string) {
	s.storeTrees(context.Background(), []treeRow{{Name: name}}, nil)
}

func readBlocks(ctx context.Context, text string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return len(text), nil
}

func treeCode(names []string) (code apicode.Code) {
	return code
}

type treeResult struct {
	Name string
	Err  error
}

func sweepTrees(names []string) []treeResult {
	results := make([]treeResult, 0, len(names))
	for _, name := range names {
		results = append(results, treeResult{Name: name})
	}
	return results
}

type treeFailure struct{ name string }

func (f *treeFailure) Error() string { return f.name }

func failedTree(name string) treeFailure {
	return treeFailure{name: name}
}

func eachTree(names []string, store func(string) error) {
	for _, name := range names {
		if err := store(name); err != nil {
			log.Printf("store the tree of %s: %v", name, err)
		}
	}
}

func feedTrees(names []string, failures chan<- error) {
	for range names {
		failures <- nil
	}
}

func countTrees(hooks treeHooks) int {
	return len(hooks.Label)
}

func answerTrees(w http.ResponseWriter, name string) {
	w.Header().Set("Tree", name)
}
