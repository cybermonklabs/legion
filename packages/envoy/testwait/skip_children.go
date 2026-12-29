package testwait

import (
	"flag"
	"regexp"
	"strings"
)

func SkipChildTests(names ...string) {
	if !flag.Parsed() {
		flag.Parse()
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
		return prior + "|" + pattern
	}
	return pattern
}
