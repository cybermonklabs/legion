package docs

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestTargetSelectorsKeepTheCIOwnedRules(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, attributes string
		refused          bool
	}{
		{"target", `ci_target="//example:checks_test" negative_control="Make the target fail."`, false},
		{"main canonical spelling", `ci_target="@@//example:checks_test" negative_control="Make the target fail."`, false},
		{"external repository", `ci_target="@@rules_go+//tests:check" negative_control="Make the target fail."`, false},
		{"exact nested case", `ci_target="//example:checks_test" ci_test="TestA/sub" negative_control="Make the case fail."`, false},
		{"exact configuration", `ci_target="//example:checks_test" ci_config="race" negative_control="Make it fail."`, false},
		{"configuration set", `ci_target="//example:checks_test" ci_config="race natslive" negative_control="Make it fail."`, false},
		{"configuration without target", `ci_config="race" negative_control="Make it fail."`, true},
		{"job selector with configuration", `ci_check="tests" ci_config="race" negative_control="Make it fail."`, true},
		{"only the common wrapper is not a configuration selector", `ci_target="//example:checks_test" ci_config="ci" negative_control="Make it fail."`, true},
		{"configured manual run", `ci_target="//example:checks_test" ci_config="race" run="bazel test" negative_control="Make it fail."`, true},
		{"configured after merge", `ci_target="//example:checks_test" ci_config="race" when="after_merge" negative_control="Make it fail."`, true},
		{"configured without negative control", `ci_target="//example:checks_test" ci_config="race"`, true},
		{"case without target", `ci_test="TestA/sub"`, true},
		{"two selectors", `ci_target="//example:checks_test" ci_check="tests" negative_control="Make it fail."`, true},
		{"target pattern", `ci_target="//example/..." negative_control="Make it fail."`, true},
		{"relative label", `ci_target=":checks_test" negative_control="Make it fail."`, true},
		{"manual run", `ci_target="//example:checks_test" run="bazel test //example:checks_test" negative_control="Make it fail."`, true},
		{"after merge", `ci_target="//example:checks_test" when="after_merge" negative_control="Make it fail."`, true},
		{"no negative control", `ci_target="//example:checks_test"`, true},
		{"repository of target", `ci_target="//example:checks_test" ci_repo="example/repository" negative_control="Make it fail."`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := pmdoc.Parse(ciCheckOf("target", row.attributes))
			if err != nil {
				t.Fatalf("read stored target selector: %v", err)
			}
			err = refuseCICheckText(introducedCIChecks(tree, nil))
			var invalid *ErrInvalidCICheck
			if row.refused && !errors.As(err, &invalid) {
				t.Fatalf("write=%v, want invalid CI check", err)
			}
			if !row.refused && err != nil {
				t.Fatalf("valid target check refused: %v", err)
			}
		})
	}
}
