package github

import (
	"strconv"
	"strings"
)

// The two artifacts of one invocation (dispatch://INFRA-7803 plan, "The invocation artifact and
// its reports"), paired by their complete name suffix <job>-<invocation>-<attempt>: the results
// artifact (manifest.json, bep.json, the compact log and the reports) and the cache artifact
// (invocation-id.txt and bazel-new/). bazel-input-fill-* is another family, which no pairing reads.
const (
	ResultsPrefix = "bazel-results-"
	CachePrefix   = "bazel-cache-"
)

// Member is one artifact of an invocation family.
type Member struct {
	Artifact
	// Suffix is the name after the family's prefix: <job>-<invocation>-<attempt>.
	Suffix  string
	Attempt int
}

// ParseMember reads an artifact's name as a member of family (ResultsPrefix or CachePrefix).
func ParseMember(a Artifact, family string) (Member, bool) {
	suffix, ok := strings.CutPrefix(a.Name, family)
	if !ok {
		return Member{}, false
	}
	i := strings.LastIndexByte(suffix, '-')
	if i <= 0 {
		return Member{}, false
	}
	attempt, err := strconv.Atoi(suffix[i+1:])
	if err != nil || attempt < 1 || strconv.Itoa(attempt) != suffix[i+1:] {
		return Member{}, false
	}
	return Member{Artifact: a, Suffix: suffix, Attempt: attempt}, true
}
