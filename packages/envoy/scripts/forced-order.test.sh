#!/usr/bin/env bash
# The script needs go, jq and GNU patch.
set -euo pipefail
shopt -s inherit_errexit

parts=(hook-sets-and-flags cut-records member-cuts ended-window first-fixed-release later-fixed-releases fixed-bases reverted-releases missing-files)
group=${1-all}
if [ "$#" -gt 2 ]; then
  echo "usage: ${0##*/} [PART [PLANNER]]" >&2
  exit 2
fi
known=
for part in all "${parts[@]}"; do [ "$group" != "$part" ] || known=1; done
if [ -z "$known" ]; then
  printf 'Unknown forced-order.sh test part: %s\n' "$group" >&2
  exit 2
fi
if [[ ${FORCED_ORDER_SCRIPT_DECLARED_PARTS-${parts[*]}} != "${parts[*]}" ]]; then
  printf 'packages/envoy/scripts/BUILD.bazel declares the parts [%s], and this script has [%s]\n' "$FORCED_ORDER_SCRIPT_DECLARED_PARTS" "${parts[*]}" >&2
  exit 1
fi

in_part() {
  if [[ " ${parts[*]} " != *" $1 "* ]]; then
    printf 'No target runs the cases of the part %s: this script has the parts [%s]\n' "$1" "${parts[*]}" >&2
    exit 1
  fi
  [[ $group == all || $group == "$1" ]]
}

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixtures=$here/testdata/forced-order
# shellcheck source=bazel/sh/test-lib.sh
source "$here/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT

planner=${2:-}
if [ -z "$planner" ]; then
  planner=$work/plan
  (cd "$here/.." && go build -o "$planner" ./internal/lastseqfault/window/cmd/plan)
fi
planner=$(readlink -f "$planner")

unset GOWORK GOFLAGS
export GOMODCACHE=$work/modcache GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOENV=off CGO_ENABLED=0
export GOFLAGS=-modcacherw GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
go_version=$(go env GOVERSION)
go_version=${go_version#go}

nats=github.com/nats-io/nats-server/v2
fork=github.com/sjawhar/nats-server/v2

h1() {
  local hex
  hex=$(printf '%s' "$1" | sha256sum | cut -d' ' -f1)
  # shellcheck disable=SC2059 # the format is the sum's bytes, as \x escapes
  printf "h1:%s\n" "$(printf "$(sed 's/../\\x&/g' <<<"$hex")" | base64)"
}

module() {
  local path=$1 version=$2 release=$3 source=$4 dir download
  dir=$GOMODCACHE/$path@$version
  download=$GOMODCACHE/cache/download/$path/@v
  [ ! -d "$dir" ] || return 0
  mkdir -p "$dir/server" "$download"
  printf 'module %s\n\ngo %s\n' "$nats" "$go_version" >"$dir/go.mod"
  printf 'package server\n\nconst (\n\tVERSION = "%s"\n)\n' "$release" >"$dir/server/const.go"
  cp "$fixtures/server/filestore.go" "$dir/server/"
  case $source in
    unfixed) ;;
    fixed) patch --batch --fuzz=0 --quiet -p1 -d "$dir" <"$fixtures/fix.patch" ;;
    changed) patch --batch --fuzz=0 --quiet -p1 -d "$dir" <"$fixtures/changed.patch" ;;
  esac
  cp "$dir/go.mod" "$download/$version.mod"
  printf '{"Version":"%s","Time":"2026-12-24T00:00:00Z"}\n' "$version" >"$download/$version.info"
  h1 "$path@$version" >"$download/$version.ziphash"
  chmod -R a-w "$dir"
}

pseudo() { echo "v2.0.0-20261224000000-$1"; }

nofix=abc1234def56
member=bcd2345ef067
changed=cde3456f0078
fixedbase=def4567a0189
laterbase=ef05678b129a
longername=fa06789c23ab
reverted_commit=0123456789abcdef0123456789abcdef01234567

set_of() {
  mkdir -p "$2/$3"
  cp "$fixtures/sets/$1/server.patch" "$fixtures/sets/$1/zz_measure_write.go" "$2/$3/"
  sed -i "s|^const measureSet = .*|const measureSet = \"$1@$3\"|" "$2/$3/zz_measure_write.go"
}

# The hook fixtures of 2.15.6 and 2.15.7 keep the member's diff, and 2.15.6-rc.1 has a hook set, so
# only the rules of forced-order.sh and the planner skip the source read of the first two and refuse
# the third as build (2).
hooks() {
  local dir=$1
  mkdir -p "$dir/cuts"
  cp "$fixtures/zz_measure.go" "$dir/"
  set_of stock "$dir" v2.15.4
  set_of fixed "$dir" v2.15.4/loadlastseq-fix
  cp "$fixtures/fix.patch" "$dir/v2.15.4/loadlastseq-fix.patch"
  set_of stock "$dir" v2.15.5
  set_of stock "$dir" v2.15.6-rc.1
  for base in 2.15.6 2.15.7; do
    set_of fixed "$dir" "v$base"
    cp "$fixtures/fix.patch" "$dir/v$base/loadlastseq-fix.patch"
  done
  set_of stock "$dir" v2.16.0
  set_of fixed "$dir" v2.16.0/loadlastseq-fix
  cp "$fixtures/fix.patch" "$dir/v2.16.0/revert.patch"
  echo "$reverted_commit" >"$dir/v2.16.0/revert.commits"
}

hooked() { echo "$1/packages/envoy/internal/testnats/testdata/hooked"; }

drift() { sed -i '$s|$| // drifted|' "$1"; }

checkout() {
  local root=$work/$1 require=$2 commit=${3:-}
  local envoy=$root/packages/envoy
  mkdir -p "$envoy/scripts" "$envoy/probe" "$envoy/internal/testnats/testdata"
  printf 'go %s\n\nuse ./packages/envoy\n' "$go_version" >"$root/go.work"
  {
    printf 'module github.com/sjawhar/envoy\n\ngo %s\n\nrequire %s %s\n' "$go_version" "$nats" "$require"
    [ -z "$commit" ] || printf '\nreplace %s => %s %s\n' "$nats" "$fork" "$(pseudo "$commit")"
  } >"$envoy/go.mod"
  cp "$here"/{forced-order.sh,go-test-report.sh} "$envoy/scripts/"
  cp "$fixtures/probe/probe_test.go" "$envoy/probe/"
  cp -R "$work/hooked" "$envoy/internal/testnats/testdata/"
  [ -z "$commit" ] || printf 'member: %s\nbase: %s\n' "$4" "$5" >"$envoy/internal/testnats/testdata/hooked/cuts/${commit:0:7}"
  echo "$root"
}

shipped_fix() {
  local build=${3:-$2}
  printf '"https://github.com/nats-io/nats-server/releases/tag/v%s": {"Answer": "the check'"'"'s minimum", "Kinds": ["two_holders", "skipped", "lost"], "Build": {"Version": "%s"}, "Line": "%s", "FirstFixed": "%s"}' "$build" "$build" "$1" "$2"
}

records() {
  printf '{"Asks": {%s}, "Hub": {%s}}\n' "$2" "${3:-}" >"$work/$1.json"
  echo "$work/$1.json"
}

planner() {
  local wrapper
  wrapper=$(mktemp "$work/plan.XXXXXX")
  if [ -z "${2:-}" ]; then
    printf '#!/usr/bin/env bash\nexec %q -records %q "$@"\n' "$planner" "$1" >"$wrapper"
  else
    printf '#!/usr/bin/env bash\nset -euo pipefail\ncase " $* " in *" -without-fix "*) exec %q -records %q "$@" ;; esac\nplan=$(%q -records %q "$@")\nsed "s|^without-fix-module: .*|without-fix-module: %s|" <<<"$plan"\n' \
      "$planner" "$1" "$planner" "$1" "$2" >"$wrapper"
  fi
  chmod +x "$wrapper"
  echo "$wrapper"
}

forced() {
  local root=$1 plan=$2
  shift 2
  if out=$(FORCED_ORDER_PLAN=$plan bash "$root/packages/envoy/scripts/forced-order.sh" -C "$root/packages/envoy" \
    "$@" 2>&1); then status=0; else status=$?; fi
}

build() {
  local root=$1 plan=$2 dir=$3
  shift 3
  forced "$root" "$plan" -norace "$@" -build-only "$dir" ./probe/
}

probe() {
  if out=$(env -u XML_OUTPUT_FILE bash "$1/packages/envoy/scripts/forced-order.sh" -C "$1/packages/envoy" -binaries "$2" ./probe/ 2>&1); then
    status=0
  else
    status=$?
  fi
}

value() {
  if [ -f "$1/$2" ]; then cat "$1/$2"; else echo absent; fi
}

said() { sed -n "/probe $1=/{s/.*probe $1=\([^ \"]*\).*/\1/p;q}" <<<"$out"; }

refused() { [ "$status" -ne 0 ] && echo true || echo false; }

unidentified() {
  local root=$1 dir=$2 file
  shift 2
  for file in "$@"; do
    mv "$dir/$file" "$work/kept"
    probe "$root" "$dir"
    check "${dir##*/} runs no test without its $file" "$( [ "$status" -ne 0 ] && [ -z "$(said set)" ] && echo true || echo false)"
    mv "$work/kept" "$dir/$file"
  done
}

unreversed() {
  local root=$1 plan=$2 path state dir=$work/${1##*/}.2
  path=$(hooked "$root")/$3
  for state in missing empty; do
    rm -f -- "$path"
    [ "$state" = missing ] || : >"$path"
    build "$root" "$plan" "$dir" -build without-fix
    check "build (2) is refused where $3 is $state" "$(refused)"
    check "build (2) is not built where $3 is $state" "$(is "$(value "$dir" manifest)" absent)"
  done
}

hooks "$work/hooked"
none=$(records none "")
first=$(records first "$(shipped_fix 2.15 2.15.6)")
later=$(records later "$(shipped_fix 2.15 2.15.6 2.15.7)")
reverted=$(records reverted "$(shipped_fix 2.16 2.16.0)")

if in_part hook-sets-and-flags; then

module "$nats" v2.15.4 2.15.4 unfixed
module "$fork" "$(pseudo $nofix)" 2.15.4 unfixed
module "$fork" "$(pseudo $member)" 2.15.4 fixed
module "$fork" "$(pseudo $changed)" 2.15.4 changed

echo "case: the hook set is chosen by base version and lastSeqLocked copy, and a misfit is refused"
root=$(checkout changed v2.15.4 "$changed" no no)
build "$root" "$(planner "$none")" "$work/changed.out"
check "a cut whose lastSeqLocked differs from every set's copy is refused" "$(refused)"
check "the refusal names the differing copy" "$(contains "$out" "lastSeqLocked copy differs")"
check "the refused cut builds nothing" "$(is "$(value "$work/changed.out" manifest)" absent)"

root=$(checkout twosets v2.15.4 "$nofix" no no)
set_of stock "$(hooked "$root")" v2.15.4/again
build "$root" "$(planner "$none")" "$work/twosets.out"
check "a module that two sets fit is refused" "$(refused)"
check "the refusal says more than one set fits" "$(contains "$out" "more than one hook set")"

root=$(checkout nocopy v2.15.4 "$nofix" no no)
sed -i '/^\/\*lastSeqLocked$/,/^lastSeqLocked\*\/$/d' "$(hooked "$root")/v2.15.4/zz_measure_write.go"
build "$root" "$(planner "$none")" "$work/nocopy.out"
check "a set that hooks lastSeqLocked with no copy of it is refused" "$(refused)"
check "the refusal names the missing copy" "$(contains "$out" "holds no copy of it")"

root=$(checkout driftedset v2.15.4 "$nofix" no no)
set_of stock "$(hooked "$root")" v2.15.4/drifted
drift "$(hooked "$root")/v2.15.4/drifted/server.patch"
mkdir "$work/driftedset.out"
forced "$root" "$(planner "$none")" -prepare "$work/driftedset.out"
check "a set that applies only with fuzz does not fit beside the set that applies exactly" "$(is "$status" 0)"

echo "case: VERSION is read from its own declaration, not from a longer name that ends in it"
module "$fork" "$(pseudo $longername)" 2.15.4 unfixed
declared=$GOMODCACHE/$fork@$(pseudo $longername)/server/const.go
chmod u+w "$declared"
printf 'package server\n\nconst (\nconstVERSION = "2.15.3"\n\tVERSION = "2.15.4"\n)\n' >"$declared"
root=$(checkout longername v2.15.4 "$longername" no no)
mkdir "$work/longername.out"
forced "$root" "$(planner "$none")" -prepare "$work/longername.out"
check "a cut that declares constVERSION before VERSION is prepared" "$(is "$status" 0)"
check "it is taken for the release its VERSION names" "$(contains "$out" "nats-server v2.15.4 ")"

echo "case: -build takes linked or without-fix, and no -server, -compile or -prepare"
root=$(checkout usage v2.15.4)
plan=$(planner "$none")
build "$root" "$plan" "$work/usage.1" -build fixed
check "-build fixed is refused" "$(refused)"
check "the refusal names the two builds" "$(contains "$out" "linked or without-fix")"
build "$root" "$plan" "$work/usage.2" -build linked -server 2.15.4
check "-build with -server is refused" "$(refused)"
check "-build with -server builds nothing" "$(is "$(value "$work/usage.2" manifest)" absent)"
forced "$root" "$plan" -norace -build linked -compile "$work/usage.3" ./probe/
check "-build with -compile is refused" "$(refused)"
check "-build with -compile writes nothing" "$( [ ! -e "$work/usage.3" ] && echo true || echo false)"
forced "$root" "$plan" -norace -compile "$work/usage.3" ./probe/
check "-compile alone writes the test binary" "$( [ "$status" -eq 0 ] && [ -x "$work/usage.3/probe.test" ] && echo true || echo false)"
mkdir "$work/usage.4"
forced "$root" "$plan" -build linked -prepare "$work/usage.4"
check "-build with -prepare is refused" "$(refused)"
check "-build with -prepare writes nothing" "$(is "$(find "$work/usage.4" -mindepth 1 -print -quit)" "")"
forced "$root" "$plan" -prepare "$work/usage.4"
check "-prepare alone writes the workspace" "$( [ "$status" -eq 0 ] && [ -f "$work/usage.4/go.work" ] && echo true || echo false)"

echo "case: with no -build, a cut that carries the member builds once, with no build value"
root=$(checkout once v2.15.4 "$member" yes no)
build "$root" "$(planner "$none")" "$work/once.0"
check "with no -build, the cut builds once" "$(is "$status" 0)"
check "with no -build, no build value is recorded" "$(is "$(value "$work/once.0" build)" absent)"

fi

if in_part cut-records; then

module "$fork" "$(pseudo $nofix)" 2.15.4 unfixed
module "$fork" "$(pseudo $member)" 2.15.4 fixed

echo "case: a cut whose record says no runs one build, with no build value"
root=$(checkout nofix v2.15.4 "$nofix" no no)
plan=$planner
build "$root" "$plan" "$work/nofix.1" -build linked
check "the cut is built" "$(is "$status" 0)"
check "it records no build value" "$(is "$(value "$work/nofix.1" build)" absent)"
check "its plan says the window is closed" "$(contains "$(value "$work/nofix.1" plan)" '^window: closed$')"
probe "$root" "$work/nofix.1"
check "its run is handed no build value" "$(contains "$out" "probe ENVOY_FORCED_ORDER_BUILD unset")"
check "it takes the stock set" "$(is "$(said set)" stock@v2.15.4)"
build "$root" "$plan" "$work/nofix.2" -build without-fix
check "build (2) outside the window succeeds" "$(is "$status" 0)"
check "build (2) outside the window builds nothing" "$(is "$(value "$work/nofix.2" manifest)" absent)"
check "build (2) outside the window records no source digest" "$(is "$(value "$work/nofix.2" source-digest)" absent)"
check "build (2) outside the window keeps the closed plan" "$(contains "$(value "$work/nofix.2" plan)" '^window: closed$')"
probe "$root" "$work/nofix.2"
check "running build (2) outside the window is refused" "$(refused)"
check "the refusal says why the directory holds no build" "$(contains "$out" "holds no build: the head is outside the two-build window")"

echo "case: the record is read against the linked module's source"
root=$(checkout saysno v2.15.4 "$member" no no)
build "$root" "$(planner "$none")" "$work/saysno.1" -build linked
check "a record that says no for a module carrying the member is refused" "$(refused)"
check "the refusal names the member the module carries" "$(contains "$out" "does not carry the fix's member")"
root=$(checkout saysyes v2.15.4 "$nofix" yes no)
build "$root" "$(planner "$none")" "$work/saysyes.1" -build linked
check "a record that says yes for a module without the member is refused" "$(refused)"
check "the refusal names the member the module lacks" "$(contains "$out" "says that it carries the fix's member")"
root=$(checkout unread v2.15.4 "$member" no no)
rm "$(hooked "$root")/v2.15.4/loadlastseq-fix.patch"
build "$root" "$(planner "$none")" "$work/unread.1" -build linked
check "a record that says no is refused where no member's patch is there to read the source with" "$(refused)"
check "the cut whose source was not read is not built" "$(is "$(value "$work/unread.1" manifest)" absent)"
echo "no diff" >"$(hooked "$root")/v2.15.4/loadlastseq-fix.patch"
build "$root" "$(planner "$none")" "$work/unread.1" -build linked
check "a record that says no is refused where the member's patch is no diff" "$(refused)"
root=$(checkout driftedmember v2.15.4 "$member" yes no)
drift "$(hooked "$root")/v2.15.4/loadlastseq-fix.patch"
build "$root" "$(planner "$none")" "$work/driftedmember.1" -build linked
check "a member's patch that reverses only with fuzz does not show the member in the source" "$(refused)"
build "$root" "$(planner "$none")" "$work/driftedmember.2" -build without-fix
check "a member's patch that reverses only with fuzz makes no build (2)" "$(refused)"
check "the refused reversal builds nothing" "$(is "$(value "$work/driftedmember.2" manifest)" absent)"
root=$(checkout driftedno v2.15.4 "$member" no no)
drift "$(hooked "$root")/v2.15.4/loadlastseq-fix.patch"
build "$root" "$(planner "$none")" "$work/driftedno.1" -build linked
check "a record that says no is refused where the member's patch fits the source neither way" "$(refused)"
check "the refusal says that neither the patch nor its reverse applies" "$(contains "$out" "nor its reverse applies")"
check "the cut that the patch does not fit is not built" "$(is "$(value "$work/driftedno.1" manifest)" absent)"

fi

if in_part member-cuts; then

module "$fork" "$(pseudo $member)" 2.15.4 fixed
fix_sha256=$(sha256sum <"$fixtures/fix.patch" | cut -d' ' -f1)

echo "case: a cut whose record says that it carries the member runs two builds"
root=$(checkout member v2.15.4 "$member" yes no)
plan=$(planner "$none")
build "$root" "$plan" "$work/member.1" -build linked
check "build (1) of the cut is built" "$(is "$status" 0)"
check "build (1) records the build value linked" "$(is "$(value "$work/member.1" build)" linked)"
check "build (1) carries the linked version" "$(is "$(value "$work/member.1" nats-version)" "$(pseudo $member)")"
check "build (1) records no patch hash" "$(is "$(value "$work/member.1" patch-sha256)" absent)"
check "build (1) keeps the plan, with the window open" "$(contains "$(value "$work/member.1" plan)" '^window: open$')"
probe "$root" "$work/member.1"
check "build (1) runs" "$(is "$status" 0)"
check "build (1), the fixed cut, takes the ported set of its base" "$(is "$(said set)" fixed@v2.15.4/loadlastseq-fix)"
check "the run of build (1) is handed linked" "$(is "$(said ENVOY_FORCED_ORDER_BUILD)" linked)"
check "the run of build (1) is handed the linked version" "$(is "$(said ENVOY_FORCED_ORDER_NATS_VERSION)" "$(pseudo $member)")"
check "the run of build (1) is handed no patch hash" "$(contains "$out" "probe ENVOY_FORCED_ORDER_PATCH_SHA256 unset")"
digest1=$(said digest)
probe "$root" "$work/member.1"
check "a second start of build (1) keeps its source digest" "$(is "$(said digest)" "$digest1")"
check "the source digest is a sha256" "$( [[ $digest1 =~ ^[0-9a-f]{64}$ ]] && echo true || echo false)"
check "build (1)'s directory records the digest its server was built with" "$(is "$(value "$work/member.1" source-digest)" "$digest1")"

build "$root" "$plan" "$work/member.2" -build without-fix
check "build (2) of the cut is built" "$(is "$status" 0)"
check "build (2) records the build value without-fix" "$(is "$(value "$work/member.2" build)" without-fix)"
check "build (2) of a cut carries the linked version" "$(is "$(value "$work/member.2" nats-version)" "$(pseudo $member)")"
check "build (2) records the sha256 of the reversed member's patch" "$(is "$(value "$work/member.2" patch-sha256)" "$fix_sha256")"
check "build (2) of a cut records no module sum" "$(is "$(value "$work/member.2" module-sum)" absent)"
probe "$root" "$work/member.2"
check "build (2) runs" "$(is "$status" 0)"
check "build (2), the member reversed, takes the stock set of its base" "$(is "$(said set)" stock@v2.15.4)"
check "the run of build (2) is handed without-fix" "$(is "$(said ENVOY_FORCED_ORDER_BUILD)" without-fix)"
check "the run of build (2) is handed the patch hash" "$(is "$(said ENVOY_FORCED_ORDER_PATCH_SHA256)" "$fix_sha256")"
check "build (1) and build (2) differ by their source digest" "$( [ -n "$(said digest)" ] && [ "$(said digest)" != "$digest1" ] && echo true || echo false)"
check "build (2)'s directory records the digest its server was built with" "$(is "$(value "$work/member.2" source-digest)" "$(said digest)")"
unidentified "$root" "$work/member.1" plan build
unidentified "$root" "$work/member.2" plan build patch-sha256

fi

if in_part ended-window; then

module "$fork" "$(pseudo $member)" 2.15.4 fixed

echo "case: General or the minimum ends the window"
for rule in "\"General\": true, \"Patched\": [{\"Version\": \"2.15.4\", \"GitCommit\": \"${member:0:7}\"}]" '"Minimum": "2.15.6"'; do
  ended=$(records ended "" "$rule")
  root=$(checkout "ended${rule:1:7}" v2.15.4 "$member" yes no)
  build "$root" "$(planner "$ended")" "$work/ended.2" -build without-fix
  check "with ${rule%%,*}, build (2) of a cut that carries the member builds nothing" "$( [ "$status" -eq 0 ] && [ "$(value "$work/ended.2" manifest)" = absent ] && echo true || echo false)"
  build "$root" "$(planner "$ended")" "$work/ended.1" -build linked
  check "with ${rule%%,*}, the cut runs one build with no build value" "$( [ "$status" -eq 0 ] && [ "$(value "$work/ended.1" build)" = absent ] && echo true || echo false)"
  rm -rf "$work/ended.1" "$work/ended.2"
done

fi

if in_part first-fixed-release; then

module "$nats" v2.15.5 2.15.5 unfixed
module "$nats" v2.15.6 2.15.6 fixed

echo "case: go.mod names NATS's first fixed release"
root=$(checkout first v2.15.6)
build "$root" "$(planner "$first")" "$work/first.2" -build without-fix
check "build (2) is built" "$(is "$status" 0)"
check "build (2) runs the release before the first fixed one" "$(is "$(value "$work/first.2" nats-version)" v2.15.5)"
check "build (2) records that release's module sum" "$(is "$(value "$work/first.2" module-sum)" "$(h1 "$nats@v2.15.5")")"
check "build (2) of a release records no patch hash" "$(is "$(value "$work/first.2" patch-sha256)" absent)"
probe "$root" "$work/first.2"
check "the run of build (2) is handed that release's version" "$(is "$(said ENVOY_FORCED_ORDER_NATS_VERSION)" v2.15.5)"
check "the run of build (2) is handed its module sum" "$(is "$(said ENVOY_FORCED_ORDER_MODULE_SUM)" "$(h1 "$nats@v2.15.5")")"
check "build (2) takes the set of the release it copies" "$(is "$(said set)" stock@v2.15.5)"
unidentified "$root" "$work/first.2" module-sum
build "$root" "$(planner "$first")" "$work/first.1" -build linked
check "build (1) of the fixed release carries its own version" "$(is "$(value "$work/first.1" nats-version)" v2.15.6)"
check "build (1) of the fixed release is linked" "$(is "$(value "$work/first.1" build)" linked)"

fi

if in_part later-fixed-releases; then

module "$nats" v2.15.5 2.15.5 unfixed
module "$nats" v2.15.6-rc.1 2.15.6-rc.1 unfixed
module "$nats" v2.15.6 2.15.6 fixed
module "$nats" v2.15.7 2.15.7 fixed
module "$fork" "$(pseudo $laterbase)" 2.15.7 fixed

echo "case: go.mod names a later fixed release than the record's first"
root=$(checkout later v2.15.7)
build "$root" "$(planner "$later")" "$work/later.2" -build without-fix
check "build (2) is built" "$(is "$status" 0)"
check "build (2) runs the release before the record's first fixed release" "$(is "$(value "$work/later.2" nats-version)" v2.15.5)"

echo "case: a cut on the base of a later fixed release than the record's first"
root=$(checkout laterbase v2.15.4 "$laterbase" no yes)
build "$root" "$(planner "$first")" "$work/laterbase.2" -build without-fix
check "a cut on a later fixed release than the record's is not refused" "$(is "$status" 0)"
check "it runs build (2) on the last release without the fix" "$(is "$(value "$work/laterbase.2" nats-version)" v2.15.5)"

echo "case: a forged build (2) candidate is refused"
root=$(checkout forged v2.15.6)
build "$root" "$(planner "$first" "$nats@v2.15.6")" "$work/forged.2" -build without-fix
check "a candidate at the first fixed release is refused" "$(refused)"
check "the refused candidate builds nothing" "$(is "$(value "$work/forged.2" manifest)" absent)"
build "$root" "$(planner "$first" "$nats@v2.15.6-rc.1")" "$work/forged.rc" -build without-fix
check "an -RC build is never taken as build (2)" "$(refused)"
check "the refused -RC builds nothing" "$(is "$(value "$work/forged.rc" manifest)" absent)"

fi

if in_part fixed-bases; then

module "$nats" v2.15.5 2.15.5 unfixed
module "$fork" "$(pseudo $fixedbase)" 2.15.6 fixed

echo "case: a cut on a fixed release's base"
root=$(checkout fixedbase v2.15.4 "$fixedbase" no yes)
build "$root" "$(planner "$first")" "$work/fixedbase.2" -build without-fix
check "a cut on a fixed base, recording no member, is not refused" "$(is "$status" 0)"
check "it runs build (2) on the last release without the fix" "$(is "$(value "$work/fixedbase.2" nats-version)" v2.15.5)"
check "its build (2) is without-fix" "$(is "$(value "$work/fixedbase.2" build)" without-fix)"
build "$root" "$(planner "$first")" "$work/fixedbase.1" -build linked
check "its build (1) is not refused by a source read" "$(is "$status" 0)"
check "its build (1) is linked" "$(is "$(value "$work/fixedbase.1" build)" linked)"
probe "$root" "$work/fixedbase.1"
check "its build (1) takes the set of the base its VERSION names, not the require's" "$(is "$(said set)" fixed@v2.15.6)"

fi

if in_part reverted-releases; then

module "$nats" v2.16.0 2.16.0 fixed

echo "case: a line whose first fixed release has no earlier release"
root=$(checkout reverted v2.16.0)
build "$root" "$(planner "$reverted")" "$work/reverted.2" -build without-fix
check "build (2) is built" "$(is "$status" 0)"
check "build (2) runs that first fixed release" "$(is "$(value "$work/reverted.2" nats-version)" v2.16.0)"
check "build (2) records its module sum" "$(is "$(value "$work/reverted.2" module-sum)" "$(h1 "$nats@v2.16.0")")"
check "build (2) records the reverted commits" "$(is "$(value "$work/reverted.2" reverted)" "$reverted_commit")"
check "build (2) is without-fix" "$(is "$(value "$work/reverted.2" build)" without-fix)"
probe "$root" "$work/reverted.2"
check "the reverted build takes the stock set" "$(is "$(said set)" stock@v2.16.0)"
check "its run is handed the reverted commits" "$(is "$(said ENVOY_FORCED_ORDER_REVERTED)" "$reverted_commit")"
unidentified "$root" "$work/reverted.2" module-sum reverted
build "$root" "$(planner "$reverted")" "$work/reverted.1" -build linked
check "build (1) of that release is built" "$(is "$status" 0)"
probe "$root" "$work/reverted.1"
check "build (1) of that release takes the ported set" "$(is "$(said set)" fixed@v2.16.0/loadlastseq-fix)"

fi

if in_part missing-files; then

module "$fork" "$(pseudo $member)" 2.15.4 fixed
module "$nats" v2.16.0 2.16.0 fixed

echo "case: build (2) is refused without a file its reversal reads"
unreversed "$(checkout nomember v2.15.4 "$member" yes no)" "$(planner "$none")" v2.15.4/loadlastseq-fix.patch
unreversed "$(checkout norevert v2.16.0)" "$(planner "$reverted")" v2.16.0/revert.patch
unreversed "$(checkout nocommits v2.16.0)" "$(planner "$reverted")" v2.16.0/revert.commits

fi

if (( PASS + FAIL == 0 )); then
  printf 'No forced-order.sh test cases ran for %s\n' "$group" >&2
  exit 1
fi
summary "forced-order.sh picks one hook set by base version and lastSeqLocked, and runs build (2) only inside the window"
