#!/usr/bin/env bash
# The controls of literals.py: one program in a repository of its own, and worlds in which the
# judge let a literal-named subtest go that it must not.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
P=packages/envoy/fixture
key() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }

mkdir -p "$T/repo/$P"
cat >"$T/repo/$P/a_test.go" <<'GO'
package fixture

func TestOne(t *testing.T) {
	t.Run("a: b", func(t *testing.T) {})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { t.Run("inner", func(t *testing.T) {}) })
	}
}

func TestTwo(t *testing.T) { t.Run("elsewhere", func(t *testing.T) {}) }

func TestThree(t *testing.T) {
	t.Run("named", helper)
	{
		t.Run("below", func(t *testing.T) {})
	}
}
GO
git -C "$T/repo" init -q && git -C "$T/repo" add . &&
	git -C "$T/repo" -c user.name=t -c user.email=t@t commit -qm fixture || exit 70
C=$(git -C "$T/repo" rev-parse HEAD)
R=$C/packages_envoy_fixture.plain
count=0 wrong=0

world() { # the judge's verdict of the row, then the subtests of TestOne the run reports
	local verdict=$1 name
	shift
	rm -rf "$T/w" && mkdir -p "$T/w/meta" "$T/w/inventory/$C" "$T/w/results/$C"
	echo "$C" >"$T/commits.txt"
	printf './%s\tplain\n' "$P" >"$T/programs.tsv"
	printf 'fixture\t%s\t\ta_test.go|\t\n' "$P" >"$T/w/meta/$C.packages_envoy_fixture.plain.deps"
	printf '%-10s %s ./%s plain x\n' "$verdict" "$C" "$P" >"$T/judged"
	printf 'd\tTestOne\nd\tTestOne/a:_b\nd\t?TestOne\ta_test.go:6\ta loop decides how often it runs: c.name\tcomputed\nd\t?TestOne\ta_test.go:6\tthe subtest around it is refused: "inner"\tcomputed\n' >"$T/w/inventory/$R.subtests"
	for name in "" "$@"; do printf '{"Action": "pass", "Test": "TestOne%s"}\n' "${name:+/$name}"; done >"$T/w/inventory/$R.run.jsonl"
	keyed "" "a:_b"
}
keyed() { # the names both arms key
	local name arm
	for arm in kept fresh; do
		for name in "$@"; do printf 'TestOne%s\t%s\n' "${name:+/$name}" "$(key "$name")"; done >"$T/w/results/$R.$arm.keys"
	done
}
expect() { # name, exit status, words
	local out status
	out=$(python3 "$here/literals.py" "$T/w" "$T/commits.txt" "$T/programs.tsv" "$T/judged" "$T/repo" 2>&1)
	status=$?
	count=$((count + 1))
	if [ "$status" = "$2" ] && [[ $out == *"$3"* ]]; then
		echo "OK   $1"
	else
		wrong=$((wrong + 1))
		printf 'BAD  %s: exit %s, wanted %s with "%s"\n%s\n' "$1" "$status" "$2" "$3" "$out"
	fi
}

world PASS "a:_b" x x/inner
expect "a keyed literal, and one inside a computed subtest" 0 "1 name(s) in    1 row(s),    1 of them passing,    1 site(s): inside"
world PASS "a:_b"
keyed ""
expect "a literal without a key, in a row that passes" 1 "WRONG expected"
world INCOMPLETE "a:_b"
keyed ""
expect "the same in a row that does not pass" 0 "0 of them passing,    1 site(s): expected"
world PASS elsewhere
expect "a computed name whose text is a literal of another test" 0 "computed, and the literal of that text is in another test"
world PASS inner
expect "a computed name whose text is a literal of another subtest" 0 "computed, and the literal of that text is in another subtest"
world PASS "a:_b"
sed -i.was '/TestOne\/a:_b/d' "$T/w/inventory/$R.subtests"
keyed ""
expect "a computed name whose text is a literal right below its test" 1 "WRONG unproven"
world PASS "a:_b"
printf 'd\t?TestThree\ta_test.go:9\ta loop decides how often it runs: c.name\tcomputed\n' >>"$T/w/inventory/$R.subtests"
printf '{"Action": "pass", "Test": "TestThree/below"}\n' >>"$T/w/inventory/$R.run.jsonl"
expect "a literal after a call that names its function" 1 "WRONG unproven: ${C:0:12} ./$P plain TestThree/below"
world PASS "a:_b"
printf 'd\tTestOne\n' >"$T/w/inventory/$R.subtests"
keyed ""
expect "a literal that the scanner never saw" 1 "WRONG unsettled"
world PASS "a:_b"
: >"$T/commits.txt"
expect "no commit to read" 1 "literals.py: FAIL"

echo "literals.py self-test: $((count - wrong)) of $count cases as wanted"
exit $((wrong > 0))
