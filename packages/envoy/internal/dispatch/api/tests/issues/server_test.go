//go:build testhooks

package issues_test

func listedForTest(enabled bool, projects ...string) []string {
	if !enabled {
		return nil
	}
	return projects
}
