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
# target is inside --out; (h) --out reaching a link to the bundle after a missing name and its ..
# (missing/../link/out); (i) the same route to a link whose target holds the bundle where the run's
# NATS store goes. And (j), the control: a disjoint --out passes the check, which the stand-in
# loopbackhost's own line shows, and the run then fails at the claim, never naming an overlap; and
# (k) an --out reached through a link and its .. (link/../out), which is disjoint from a bundle in
# the out beside the link: the run passes, takes its lock where mkdir -p made the directory, and
# leaves the bundle alone; and (l) lib/nats-host.sh's claim_nats_host, given its loopbackhost by a
# bare relative name, runs that file and keeps its absolute path, and (m), given it through a link
# and its .. (link/../claimer), runs the file beside the link's target. Names with newlines are
# taken whole: (n) an --out whose name holds a newline and climbs into the bundle is refused, (o)
# an --out beside the bundle whose name ends in a newline is admitted, and (p) a loopbackhost whose
# name ends in a newline runs as itself. And (q): claim_nats_host given no loopbackhost, from a tree
# whose log guard cannot be sourced, fails and leaves no build directory in its BIN_DIR. Before any
# case, the snapshot that "as they were" compares is shown to see a changed byte, mode and link
# target under the same names.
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

# listing DIR prints every path under DIR with its kind, mode and link target, and each file's
# sha256, to compare before and after a run.
listing() {
  (cd "$1" && find . -printf '%y %m %p -> %l\n' | sort && find . -type f -exec sha256sum {} + | sort)
}

# The snapshot's own control: a changed byte, mode or link target under the same names shows.
mkdir -p "${work}/control"
printf 'one\n' >"${work}/control/file"
ln -s file "${work}/control/link"
snapshot="$(listing "${work}/control")"
printf 'two\n' >"${work}/control/file"
[[ "$(listing "${work}/control")" != "$snapshot" ]] || fail "snapshot control: a changed byte does not show"
printf 'one\n' >"${work}/control/file"
chmod +x "${work}/control/file"
[[ "$(listing "${work}/control")" != "$snapshot" ]] || fail "snapshot control: a changed mode does not show"
chmod -x "${work}/control/file"
ln -sfn other "${work}/control/link"
[[ "$(listing "${work}/control")" != "$snapshot" ]] || fail "snapshot control: a changed link target does not show"
ln -sfn file "${work}/control/link"
[[ "$(listing "${work}/control")" == "$snapshot" ]] || fail "snapshot control: the restored tree does not match"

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

# (h) a link to the bundle, reached after a missing name and its ..: mkdir -p makes the missing
# directory, climbs out of it and follows the link into the bundle.
bundle "${work}/h/bin"
ln -s bin "${work}/h/link"
refused "h-out-through-missing-then-link" "${work}/h/bin" "${work}/h/missing/../link/out" "${work}/h"

# (i) the same route to a link whose target holds the bundle where the run's NATS store goes,
# which the run would remove.
bundle "${work}/i/out/nats-store"
ln -s out "${work}/i/link"
refused "i-store-through-missing-then-link" "${work}/i/out/nats-store" "${work}/i/missing/../link" "${work}/i"

# admitted NAME BINARIES OUT LOCK: e2e-refill.sh --binaries BINARIES --out OUT passes the check and
# runs on to the address claim, where the stand-in loopbackhost ends it; it took its lock at LOCK
# and left the bundle as it was. curl, flock, jq and setsid are stand-ins on PATH.
mkdir -p "${work}/tools"
for tool in curl flock jq setsid; do
  printf '#!/usr/bin/env bash\nexit 0\n' >"${work}/tools/${tool}"
done
chmod +x "${work}/tools"/*
admitted() {
  local name=$1 binaries=$2 out=$3 lock=$4 before after status=0
  before="$(listing "$binaries")"
  PATH="${work}/tools:${PATH}" bash "$script" --binaries "$binaries" --out "$out" \
    >"${work}/${name}.out" 2>"${work}/${name}.err" || status=$?
  after="$(listing "$binaries" 2>/dev/null || true)"
  if [[ "$status" == 0 || "$status" == 2 ]]; then
    fail "${name}: exit ${status}, want the claim's failure; stderr: $(cat "${work}/${name}.err")"
  elif grep -q 'overlap' "${work}/${name}.err"; then
    fail "${name}: refused as an overlap: $(cat "${work}/${name}.err")"
  elif ! grep -q 'stand-in loopbackhost ran' "${work}/${name}.err"; then
    fail "${name}: the run never reached the address claim: $(cat "${work}/${name}.err")"
  elif [[ ! -f "$lock" ]]; then
    fail "${name}: the run wrote no lock at ${lock}"
  elif [[ "$before" != "$after" ]]; then
    fail "${name}: the run changed the bundle ${binaries}"
  else
    printf 'PASS: %s (exit %s at the claim)\n' "$name" "$status"
  fi
}

# (j) the control: disjoint directories pass the check.
bundle "${work}/j/bin"
admitted "j-disjoint" "${work}/j/bin" "${work}/j/out" "${work}/j/out/run.lock"

# (k) --out through a link and its ..: link/../out is the out beside the link's target, which
# mkdir -p makes, not the out beside the link, which holds the bundle as a NATS store. The run
# passes the check, works in the directory mkdir -p made, and leaves the bundle alone.
bundle "${work}/k/out/nats-store"
mkdir -p "${work}/k/else/deep"
ln -s else/deep "${work}/k/link"
admitted "k-out-through-link-and-dotdot" "${work}/k/out/nats-store" "${work}/k/link/../out" "${work}/k/else/out/run.lock"

# (l) lib/nats-host.sh's claim_nats_host, given its loopbackhost by a bare name relative to the
# working directory, runs that file, not a program of PATH, and keeps its absolute path for the
# release.
mkdir -p "${work}/l"
printf '#!/usr/bin/env bash\necho 127.0.0.1\n' >"${work}/l/claimer"
chmod +x "${work}/l/claimer"
claimed="$(cd "${work}/l" && PATH=/usr/bin:/bin bash -c '. "$1" && claim_nats_host unused claimer && printf "%s %s\n" "$nats_host" "$nats_host_bin"' _ "$(dirname "$script")/lib/nats-host.sh" 2>&1)" || true
if [[ "$claimed" == "127.0.0.1 $(cd -P "${work}/l" && pwd -P)/claimer" ]]; then
  printf 'PASS: l-bare-loopbackhost-name\n'
else
  fail "l-bare-loopbackhost-name: got '${claimed}'"
fi

# (m) given its loopbackhost through a link and its .. (link/../claimer), claim_nats_host runs the
# file the -x check found, beside the link's target, not a file beside the link.
mkdir -p "${work}/m/else/deep"
printf '#!/usr/bin/env bash\necho 127.0.0.2\n' >"${work}/m/else/claimer"
printf '#!/usr/bin/env bash\necho 127.0.0.9\n' >"${work}/m/claimer"
chmod +x "${work}/m/else/claimer" "${work}/m/claimer"
ln -s else/deep "${work}/m/link"
claimed="$(PATH=/usr/bin:/bin bash -c '. "$1" && claim_nats_host unused "$2" && printf "%s %s\n" "$nats_host" "$nats_host_bin"' _ "$(dirname "$script")/lib/nats-host.sh" "${work}/m/link/../claimer" 2>&1)" || true
if [[ "$claimed" == "127.0.0.2 $(cd -P "${work}/m/else" && pwd -P)/claimer" ]]; then
  printf 'PASS: m-loopbackhost-through-link-and-dotdot\n'
else
  fail "m-loopbackhost-through-link-and-dotdot: got '${claimed}'"
fi

# (n) an --out whose name holds a newline (x<newline>/../bin) is checked whole: it is the bundle,
# not the x beside it that the line before the newline names.
bundle "${work}/n/bin"
refused "n-newline-in-out" "${work}/n/bin" "${work}/n/x"$'\n'"/../bin" "${work}/n"

# (o) an --out whose name ends in a newline (bin<newline>, a directory beside the bundle) is that
# directory: the run passes, takes its lock there, and leaves the bundle alone.
bundle "${work}/o/bin"
admitted "o-trailing-newline-out" "${work}/o/bin" "${work}/o/bin"$'\n' "${work}/o/bin"$'\n'"/run.lock"

# (p) a loopbackhost whose name ends in a newline runs as itself, not as the file named without it.
mkdir -p "${work}/p"
printf '#!/usr/bin/env bash\necho 127.0.0.3\n' >"${work}/p/claimer"$'\n'
printf '#!/usr/bin/env bash\necho 127.0.0.9\n' >"${work}/p/claimer"
chmod +x "${work}/p/claimer"$'\n' "${work}/p/claimer"
claimed="$(PATH=/usr/bin:/bin bash -c '. "$1" && claim_nats_host unused "$2" && printf "%s %s|" "$nats_host" "$nats_host_bin"' _ "$(dirname "$script")/lib/nats-host.sh" "${work}/p/claimer"$'\n' 2>&1)" || true
if [[ "$claimed" == "127.0.0.3 $(cd -P "${work}/p" && pwd -P)/claimer"$'\n'"|" ]]; then
  printf 'PASS: p-trailing-newline-loopbackhost\n'
else
  fail "p-trailing-newline-loopbackhost: got '${claimed}'"
fi

# (q) given no loopbackhost, claim_nats_host builds one, under the log guard of its checkout. From a
# copy of nats-host.sh in a tree with no .github/scripts/ci-log-guard.sh, the source fails: the
# claim fails, and BIN_DIR is left empty.
mkdir -p "${work}/q/packages/envoy/scripts/lib" "${work}/q/bin"
cp "$(dirname "$script")/lib/nats-host.sh" "${work}/q/packages/envoy/scripts/lib/"
claim_status=0
claimed="$(PATH=/usr/bin:/bin bash -c '. "$1" && claim_nats_host "$2"' _ "${work}/q/packages/envoy/scripts/lib/nats-host.sh" "${work}/q/bin" 2>&1)" || claim_status=$?
left="$(ls -A "${work}/q/bin")"
if [[ "$claim_status" -ne 0 && -z "$left" ]]; then
  printf 'PASS: q-no-log-guard-leaves-no-build-directory\n'
else
  fail "q-no-log-guard-leaves-no-build-directory: exit ${claim_status}, BIN_DIR holds '${left}', said '${claimed}'"
fi

if ((failures)); then
  printf '%d check(s) failed\n' "$failures"
  exit 1
fi
printf 'all 17 cases passed, and the snapshot control\n'
