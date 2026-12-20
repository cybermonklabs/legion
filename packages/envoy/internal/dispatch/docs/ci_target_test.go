package docs

import (
	"encoding/json"
	"errors"
	"fmt"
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
		{"mixed wrapper is not a selector", `ci_target="//example:checks_test" ci_config="race ci" negative_control="Make it fail."`, true},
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
			err = refuseCICheckText(introducedCIChecks(checkBlockNodes(tree), nil))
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

func TestCIConfigurationReaderProjectionPreservesStoredText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ value, projected string }{{"", ""}, {"   ", ""}, {" race ", " race "}, {"race natslive", "race natslive"}} {
		t.Run(row.value, func(t *testing.T) {
			tree, err := pmdoc.Parse(ciCheckOf("target", fmt.Sprintf(`ci_target="//example:checks_test" ci_config=%q negative_control="Make it fail."`, row.value)))
			if err != nil {
				t.Fatal(err)
			}
			nodes := checkBlockNodes(tree)
			if len(nodes) != 1 {
				t.Fatalf("read %d check nodes, want one", len(nodes))
			}
			if got := CheckBlockOf(nodes[0]).CIConfig; got != row.projected {
				t.Errorf("projected configuration=%q, want %q", got, row.projected)
			}
			encoded, err := json.Marshal(CheckBlockOf(nodes[0]))
			if err != nil {
				t.Fatal(err)
			}
			var projected map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &projected); err != nil {
				t.Fatal(err)
			}
			_, present := projected["ci_config"]
			if present != (row.projected != "") {
				t.Errorf("ci_config presence=%v, want %v: %s", present, row.projected != "", encoded)
			}
			rendered, err := pmdoc.Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			written, err := pmdoc.ParseForWrite(rendered+"\nAn adjacent edit.\n", tree)
			if err != nil {
				t.Fatal(err)
			}
			stored, _ := pmdoc.CheckOf(checkBlockNodes(written)[0]).CIConfig()
			if stored != row.value {
				t.Errorf("reader/write path changed stored configuration=%q, want %q", stored, row.value)
			}
		})
	}
}

func TestCIConfigurationRefusalNamesItsOffendingAttribute(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"ci", "race ci", "ci natslive race"} {
		t.Run(value, func(t *testing.T) {
			tree, err := pmdoc.Parse(ciCheckOf("target", `ci_target="//example:checks_test" ci_config="`+value+`" negative_control="Make it fail."`))
			if err != nil {
				t.Fatal(err)
			}
			var invalid *ErrInvalidCICheck
			if err := refuseCICheckText(introducedCIChecks(checkBlockNodes(tree), nil)); !errors.As(err, &invalid) {
				t.Fatalf("configuration %q: %v, want a selector refusal", value, err)
			}
			if invalid.Attribute != "ci_config" || invalid.Value != value {
				t.Errorf("offending selector=%s/%q, want ci_config/%q", invalid.Attribute, invalid.Value, value)
			}
		})
	}
}
