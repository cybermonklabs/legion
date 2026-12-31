package testwait

import (
	"flag"
	"fmt"
	"os"
	"regexp"
	"strings"
)

func SkipChildTests(names ...string) {
	if !flag.Parsed() {
		flag.Parse()
	}
	if os.Getenv("LEGION_TESTWAIT_LIST_CHILDREN") == "1" && flag.Lookup("test.list").Value.String() != "" {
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
	// Go can stop at a slash-separated alternative that only matched the test's parent.
	if prior != "" {
		return pattern + "|" + prior
	}
	return pattern
}
