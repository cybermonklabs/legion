package testwait

import (
	"flag"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// SkipChildTests excludes subprocess helpers from the package's ordinary test run.
// With LEGION_TEST_WAIT_LIST_CHILDREN=1, Go's list mode prints one
// "legion-testwait-skip-child: <name>" line for each child it excludes.
// The child pattern goes first because Go can stop at a slash-separated alternative
// that matches only the test's parent.
func SkipChildTests(names ...string) {
	if !flag.Parsed() {
		flag.Parse()
	}
	if os.Getenv("LEGION_TEST_WAIT_LIST_CHILDREN") == "1" && flag.Lookup("test.list").Value.String() != "" {
		for _, name := range names {
			fmt.Printf("legion-testwait-skip-child: %s\n", name)
		}
	}
	const skipFlag = "test.skip"
	pattern := combineSkip(flag.Lookup(skipFlag).Value.String(), names)
	if err := flag.Set(skipFlag, pattern); err != nil {
		panic(err)
	}
}

func combineSkip(prior string, names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	pattern := "^(?:" + strings.Join(quoted, "|") + ")$"
	if prior != "" {
		return pattern + "|" + prior
	}
	return pattern
}
