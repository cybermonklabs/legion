#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
runner=${1:-$here/go-required.sh}
fixture=$(mktemp -d)
trap 'rm -r -- "$fixture"' EXIT

cat >"$fixture/cases_test.go" <<'EOF'
package fixture

import "testing"

func TestCases(t *testing.T) {
	t.Run("good", func(t *testing.T) {})
	t.Run("also_good", func(t *testing.T) {})
	t.Run("skipped", func(t *testing.T) { t.Skip("skip control") })
	t.Run("bad", func(t *testing.T) { t.Fatal("failure control") })
}

func TestParentOnly(t *testing.T) {}
EOF

expect_refused() {
    local reason=$1 want=$2 output
    shift 2
    if output=$(bash "$runner" "$fixture/cases_test.go" "$@" 2>&1); then
        printf 'Accepted %s\n%s\n' "$reason" "$output" >&2
        return 1
    fi
    if [[ $output != *"$want"* ]]; then
        printf 'Refused %s for the wrong reason; expected %s\n%s\n' "$reason" "$want" "$output" >&2
        return 1
    fi
    printf 'Refused %s\n' "$reason"
}

failed=0
expect_refused 'no matching parent' 'Missing Go subtest pass: TestAbsent/good' TestAbsent good || failed=1
expect_refused 'a skipped subtest beside a passing one' 'Missing Go subtest pass: TestCases/skipped' TestCases good skipped || failed=1
expect_refused 'a passing parent without the requested subtest' 'Missing Go subtest pass: TestParentOnly/good' TestParentOnly good || failed=1
expect_refused 'a failed subtest' 'failure control' TestCases bad || failed=1
bash "$runner" "$fixture/cases_test.go" TestCases good also_good
printf 'Both requested subtests passed\n'
exit "$failed"
