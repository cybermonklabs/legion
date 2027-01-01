//go:build testhooks

package issuestate_test

func listedForTest(enabled bool, projects ...string) []string {
	if !enabled {
		return nil
	}
	return projects
}
