package store

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

var deployerAdvisoryKey = regexp.MustCompile(`pg_try_advisory_lock\(\s*(-?[0-9]+)\s*\)`)

var deployerKeyScripts = []string{
	filepath.Join("..", "..", "..", "deploy", "scripts", "autodeploy.sh"),
	filepath.Join("..", "..", "..", "deploy", "scripts", "autodeploy_test.sh"),
}

// The deployer reads schema_migrations under the migration advisory key, and the key it takes is
// a literal in its shell script, far from the Go constant every runner takes. Nothing but this
// test holds the two together: with the constant changed alone, the runner takes one key and the
// deployer polls another, so the deployer's read is granted at once while a migration is in
// flight and it reads a half-applied set.
//
// A script whose shape changed so far that no key can be read fails here too. A test that found
// nothing and passed would report that the keys agree when it had not looked at one.
func TestTheDeployerTakesTheMigrationKeyThisPackageDefines(t *testing.T) {
	t.Parallel()
	for _, script := range deployerKeyScripts {
		text, err := os.ReadFile(script)
		if err != nil {
			t.Errorf("read the deployer script that takes the migration key: %v", err)
			continue
		}
		calls := deployerAdvisoryKey.FindAllStringSubmatch(string(text), -1)
		if len(calls) == 0 {
			t.Errorf("%s takes no pg_try_advisory_lock(<key>) this test can read, so nothing holds its key to migrationLockKey (%d); the script's shape changed and this test must be taught the new one",
				script, migrationLockKey)
			continue
		}
		for _, call := range calls {
			key, err := strconv.ParseInt(call[1], 10, 64)
			if err != nil {
				t.Errorf("%s takes advisory key %q, which is no int64: %v", script, call[1], err)
				continue
			}
			if key != migrationLockKey {
				t.Errorf("%s takes advisory key %d; migrationLockKey is %d. The deployer reads schema_migrations under its key and every runner holds migrations under this one, so the two must be the same number",
					script, key, migrationLockKey)
			}
		}
	}
}
