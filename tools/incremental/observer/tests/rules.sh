#!/usr/bin/env bash
# rules.sh: runs the tests of the recorder that need a packet rule, which `cargo test` leaves out (`#[ignore]`): each makes a
# rule with nft or iptables in a network of its own. Where none of the three programs is on PATH, it fetches the Debian
# packages of nftables into a directory of its own, as this user, and puts a wrapper on PATH. RULES_FETCH=no skips that.
#
# It says one line for each test: ok, red, or UNKNOWN where no rule could be made, since such a test then showed nothing. It
# exits 0 only where all passed, 1 where one is red, and 2 where one is UNKNOWN.
#
# From tools/incremental/observer: bash tests/rules.sh
set -uo pipefail
TESTS=(where_a_rule_passes_the_port_on_nobody_is_no_answer a_server_after_the_recorders_call_is_a_change_while_the_work_ran)
has_rules() {
	local tool
	for tool in nft iptables-nft iptables-legacy iptables; do
		command -v "$tool" >/dev/null && "$tool" --version >/dev/null 2>&1 && return 0
	done
	return 1
}
if ! has_rules && [ "${RULES_FETCH:-yes}" != no ]; then
	d=$(mktemp -d)
	mkdir -p "$d/lists/partial" "$d/cache/archives/partial" "$d/root" "$d/bin"
	apt=(apt-get -q -o "Dir::State::Lists=$d/lists" -o "Dir::Cache=$d/cache" -o Debug::NoLocking=1)
	{
		"${apt[@]}" update && (cd "$d" && "${apt[@]}" download nftables libnftables1 libnftnl11 libmnl0 libjansson4 libedit2 \
			libbsd0 libmd0 libxtables12)
	} >"$d/fetch.log" 2>&1
	for f in "$d"/*.deb; do [ -e "$f" ] && dpkg-deb -x "$f" "$d/root"; done
	L=$d/root/usr/lib/x86_64-linux-gnu
	printf '#!/bin/sh\nexec env LD_LIBRARY_PATH=%s:%s %s "$@"\n' "$L" "$d/root/lib/x86_64-linux-gnu" "$d/root/usr/sbin/nft" \
		>"$d/bin/nft"
	chmod +x "$d/bin/nft"
	export PATH=$d/bin:$PATH
	has_rules || echo "rules.sh: nft could not be fetched: $(tail -n 2 "$d/fetch.log" | tr '\n' ' ')"
fi
if ! has_rules; then
	for one in "${TESTS[@]}"; do echo "UNKNOWN $one: no nft or iptables here, so it made no rule and showed nothing"; done
	exit 2
fi
out=$(mktemp)
cargo test --test sockets -- --include-ignored --exact "${TESTS[@]}" >"$out" 2>&1
code=0
for one in "${TESTS[@]}"; do
	if grep -q "^test $one \.\.\. ok$" "$out"; then
		echo "ok $one"
	elif grep -q "UNKNOWN: no packet rule could be made" "$out"; then
		echo "UNKNOWN $one: no packet rule could be made here: $(grep -m 1 -o 'UNKNOWN: no packet rule[^"]*' "$out")"
		code=2
	elif grep -q "^test $one \.\.\. FAILED$" "$out"; then
		echo "red $one"
		[ "$code" = 2 ] || code=1
	else
		echo "UNKNOWN $one: it did not run; the output is in $out"
		code=2
	fi
done
[ "$code" = 0 ] || awk '/panicked at/{f=8} f-->0' "$out" | cut -c1-1500
exit $code
