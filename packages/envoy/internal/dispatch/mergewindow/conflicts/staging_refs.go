package conflicts

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The worker reserves separate namespaces for a build tester and its shadow so an Actions
// push trigger for the GitHub tester cannot accidentally include either namespace.
const (
	BuildStagingRefs  = "automation/merge-bot-build/"
	ShadowStagingRefs = "automation/merge-bot-shadow/"
)

var (
	stagingPrefixPattern = regexp.MustCompile(`^([A-Za-z0-9_-][A-Za-z0-9._-]*/)+$`)
	stagingRefSuffix     = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)
)

func checkStagingRefPrefix(prefix string) error {
	if !stagingPrefixPattern.MatchString(prefix) || strings.HasPrefix(prefix, "refs/") ||
		strings.Contains(prefix, "..") || strings.Contains(prefix, ".lock/") {
		return errors.New("expected a branch prefix ending in /, such as integration/queue/")
	}
	return nil
}

func CheckGitHubStagingRefPrefix(prefix string) error {
	if err := checkStagingRefPrefix(prefix); err != nil {
		return err
	}
	for _, reserved := range []string{BuildStagingRefs, ShadowStagingRefs} {
		if strings.HasPrefix(reserved, prefix) || strings.HasPrefix(prefix, reserved) {
			return errors.New("the GitHub staging prefix overlaps a build or shadow prefix")
		}
	}
	return nil
}

// StagingRefPrefix verifies the wire format independently of which prefixes a worker authorizes.
func StagingRefPrefix(ref string) (string, error) {
	match := stagingRefSuffix.FindStringIndex(ref)
	if match == nil {
		return "", errors.New("expected a staging prefix, lowercase UUIDv7 and positive push number")
	}
	prefix := ref[:match[0]]
	return prefix, checkStagingRefPrefix(prefix)
}

func ParseGitHubStagingRefPrefixes(raw string) ([]string, error) {
	var prefixes []string
	if strings.TrimSpace(raw) == "" {
		return prefixes, nil
	}
	for _, entry := range strings.Split(raw, ",") {
		prefix := strings.TrimSpace(entry)
		if err := CheckGitHubStagingRefPrefix(prefix); err != nil {
			return nil, err
		}
		if slices.Contains(prefixes, prefix) {
			return nil, errors.New("duplicate GitHub staging prefix")
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

// StagingRef is the ref of the nth push of staging under prefix.
func StagingRef(prefix, staging string, n int) string {
	return prefix + staging + "/" + strconv.Itoa(n)
}
