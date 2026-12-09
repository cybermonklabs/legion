// lint-inputs materializes committed Git facts before native lint actions run.
// Collection has no lint verdict. Check mode executes declared standard tools.
// Under bazel run, collection reads BUILD_WORKSPACE_DIRECTORY; direct invocation
// reads the current directory. Neither source's config selects committed facts.
package main

import (
	"fmt"
	"os"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 && os.Getenv("LINT_CHECK_RESULT") != "" {
		var result struct {
			Schema int  `json:"schema"`
			Status *int `json:"status"`
		}
		err := readJSON(runfile(os.Getenv("LINT_CHECK_RESULT")), &result)
		if err != nil || result.Schema != schema || result.Status == nil || *result.Status != 0 {
			fmt.Fprintln(os.Stderr, "lint-inputs: missing or invalid native check result:", err)
			os.Exit(2)
		}
		return
	}
	status := 2
	var err error
	if len(args) == 0 {
		err = fmt.Errorf("usage: lint-inputs collect|check|shellcheck [flags]")
	} else {
		switch args[0] {
		case "collect":
			err = collect(args[1:])
			if err == nil {
				status = 0
			}
		case "check":
			status, err = check(args[1:])
		case "shellcheck":
			status, err = shellcheck(args[1:])
		default:
			err = fmt.Errorf("unknown command %q", args[0])
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-inputs:", err)
		status = max(2, status)
	}
	os.Exit(status)
}
