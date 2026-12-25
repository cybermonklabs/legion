package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractstore"
)

func main() {
	root := os.Args[1]
	cases := []struct {
		change contractstore.Change
		want   string
	}{
		{contractstore.Change{Table: "contract_proof_unused_table_7373", Column: "contract_proof_unused_column_7373", Kind: "dropped"}, "pass"},
		{contractstore.Change{Table: "artifacts", Column: "issue_key", Kind: "dropped"}, "unreadable"},
		{contractstore.Change{Table: "definitions", Column: "id", Kind: "dropped"}, "blocked"},
	}
	failed := false
	for _, c := range cases {
		uses, err := contractstore.SourceUses(os.DirFS(root), []contractstore.Change{c.change})
		fmt.Printf("SOURCE_SMOKE target=%s want=%s uses=%d error=%v\n", c.change.Target(), c.want, len(uses), err)
		ok := false
		switch c.want {
		case "pass":
			ok = err == nil && len(uses) == 0
		case "unreadable":
			ok = err != nil && strings.Contains(err.Error(), "cannot verify "+c.change.Target())
		case "blocked":
			ok = err != nil || len(uses) > 0
		}
		failed = failed || !ok
	}
	if failed {
		os.Exit(1)
	}
}
