#!/usr/bin/env bash
# packages/envoy/scripts/e2e-refill.test.sh
#
# Proves that e2e-refill.sh refuses an output directory (--out) that shares a tree with the
# binaries it was given (--binaries), before it creates, writes or removes anything, and that it
# lets disjoint ones through. A run replaces what its output directory holds (its scenario
# directories and NATS store) and writes its lock there, so an overlap would write into the given
# binaries or delete them. No case starts NATS or the listener: each refused case ends at the
# check, and the control's stand-in loopbackhost ends the run at the address claim.
#
# It asserts that each of these exits 2 naming the overlap, and leaves the bundle and the
# directories around it as they were: (a) --out the bundle itself; (b) --out a new directory
# inside the bundle; (c) the bundle inside --out, where the run's NATS store would be; (d) --out a
# link to the bundle; (e) --out a new directory under a link to the bundle; (f) --out a path whose
# missing part climbs back into the bundle with ..; (g) the bundle given through a link whose
# target is inside --out. And (h), the control: a disjoint --out passes the check, which the stand-in
# loopbackhost's own line shows, and the run then fails at the claim, never naming an overlap.
set -euo pipefail

script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/e2e-refill.sh"
readonly script
work="$(mktemp -d "${TMPDIR:-/tmp}/e2e-refill-test.XXXXXX")"
readonly work
trap 'rm -rf "$work"' EXIT

failures=0
fail() {
  printf 'FAIL: %s\n' "$*"
  failures=$((failures + 1))
}

# bundle DIR writes a stand-in of each program e2e-refill.sh takes from --binaries into DIR. Only
# loopbackhost is ever run (by the control): it says so and fails, which ends the run there.
bundle() {
  local dir=$1 name
  mkdir -p "$dir"
  for name in refillrig fixturebuckets listener natsd; do
    printf '#!/usr/bin/env bash\nexit 99\n' >"${dir}/${name}"
  done
  printf '#!/usr/bin/env bash\necho "stand-in loopbackhost ran" >&2\nexit 1\n' >"${dir}/loopbackhost"
  chmod +x "$dir"/*
}

# listing DIR prints every path under DIR with its kind, to compare before and after a run.
listing() {
  (cd "$1" && find . -print0 | sort -z | xargs -0 stat -c '%F %n')
}

# refused NAME BINARIES OUT ROOT: e2e-refill.sh --binaries BINARIES --out OUT exits 2, names the
# overlap, and leaves everything under ROOT as it was.
refused() {
  local name=$1 binaries=$2 out=$3 root=$4 before after status=0
  before="$(listing "$root")"
  bash "$script" --binaries "$binaries" --out "$out" >"${work}/${name}.out" 2>"${work}/${name}.err" || status=$?
  after="$(listing "$root")"
  if [[ "$status" != 2 ]]; then
    fail "${name}: exit ${status}, want 2; stderr: $(cat "${work}/${name}.err")"
  elif ! grep -q 'overlap' "${work}/${name}.err"; then
    fail "${name}: the refusal names no overlap: $(cat "${work}/${name}.err")"
  elif [[ "$before" != "$after" ]]; then
    fail "${name}: the run changed ${root}: $(diff <(printf '%s\n' "$before") <(printf '%s\n' "$after") | tr '\n' ' ')"
  else
    printf 'PASS: %s\n' "$name"
  fi
}

# (a) the same directory.
bundle "${work}/a/bin"
refused "a-same-directory" "${work}/a/bin" "${work}/a/bin" "${work}/a"

# (b) a new output directory inside the bundle.
bundle "${work}/b/bin"
refused "b-out-inside-binaries" "${work}/b/bin" "${work}/b/bin/out" "${work}/b"

# (c) the bundle inside the output directory, where the run's NATS store goes.
bundle "${work}/c/out/nats-store"
refused "c-binaries-inside-out" "${work}/c/out/nats-store" "${work}/c/out" "${work}/c"

# (d) the output directory is a link to the bundle.
bundle "${work}/d/bin"
ln -s bin "${work}/d/link"
refused "d-out-links-to-binaries" "${work}/d/bin" "${work}/d/link" "${work}/d"

# (e) a new output directory under a link to the bundle.
bundle "${work}/e/bin"
ln -s bin "${work}/e/link"
refused "e-out-under-a-link" "${work}/e/bin" "${work}/e/link/new/out" "${work}/e"

# (f) a missing part that climbs back into the bundle.
bundle "${work}/f/bin"
refused "f-out-climbs-back" "${work}/f/bin" "${work}/f/bin/missing/../out" "${work}/f"

# (g) the bundle given through a link whose target is inside the output directory.
bundle "${work}/g/out/bin"
ln -s out/bin "${work}/g/link"
refused "g-binaries-link-into-out" "${work}/g/link" "${work}/g/out" "${work}/g"

# (h) the control: disjoint directories pass the check. The run then needs curl, flock, jq and
# setsid on PATH, which stand-ins answer, takes its lock in --out and claims an address with the
# stand-in loopbackhost, which ends the run.
bundle "${work}/h/bin"
mkdir -p "${work}/h/tools"
for tool in curl flock jq setsid; do
  printf '#!/usr/bin/env bash\nexit 0\n' >"${work}/h/tools/${tool}"
done
chmod +x "${work}/h/tools"/*
status=0
PATH="${work}/h/tools:${PATH}" bash "$script" --binaries "${work}/h/bin" --out "${work}/h/out" \
  >"${work}/h.out" 2>"${work}/h.err" || status=$?
if [[ "$status" == 0 || "$status" == 2 ]]; then
  fail "h-disjoint: exit ${status}, want the claim's failure; stderr: $(cat "${work}/h.err")"
elif grep -q 'overlap' "${work}/h.err"; then
  fail "h-disjoint: refused as an overlap: $(cat "${work}/h.err")"
elif ! grep -q 'stand-in loopbackhost ran' "${work}/h.err"; then
  fail "h-disjoint: the run never reached the address claim: $(cat "${work}/h.err")"
elif [[ ! -f "${work}/h/out/run.lock" ]]; then
  fail "h-disjoint: the run wrote no lock in --out"
else
  printf 'PASS: h-disjoint (exit %s at the claim)\n' "$status"
fi

if ((failures)); then
  printf '%d case(s) failed\n' "$failures"
  exit 1
fi
printf 'all 8 cases passed\n'
