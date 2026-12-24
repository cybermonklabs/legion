#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${TAR_PIN_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-tar-pin-evidence.XXXXXXXX")}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/tar-pin-verdict.sh
. "$root/scripts/e2e/lib/tar-pin-verdict.sh"

alpine_loader=//bazel/images:ci_alpine_3_24_4
ubuntu_loader=//bazel/images:ci_ubuntu_26_04
debian_loader=//bazel/images:base_debian_trixie_slim

dockerfile=$root/packages/daemon/docker/worker.Dockerfile
tar_check=/repo/packages/daemon/docker/tar/tar-check.sh
wrapper=/work/openat2-enosys
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-tar-pin.$$.XXXXXXXX")
chmod 0755 "$work"
ubuntu=legion-tar-pin-ubuntu-$$
debian=legion-tar-pin-debian-$$
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() {
  tar_pin_error "$check: $*" >&2
  exit 1
}
indent() { sed 's/^/   | /' "$1"; }

loaded=
load_image() {
  local label=$1 out=$work/load.out tags
  if ! (cd "$root" && bazel run --noshow_progress "$label") > "$out" 2>> "$evidence/images.log"; then
    cat "$out" >> "$evidence/images.log"
    indent "$evidence/images.log"
    fail "bazel run $label did not load its image; the log is above"
  fi
  cat "$out" >> "$evidence/images.log"
  mapfile -t tags < <(sed -n 's/^Loaded image: //p' "$out")
  [ "${#tags[@]}" -eq 1 ] ||
    fail "bazel run $label printed ${#tags[@]} 'Loaded image:' lines, where the oci_load of a bazel/images loader prints one; read images.log"
  loaded=${tags[0]}
  note "$label: $loaded"
}

cleanup() {
  local status=$?
  docker rm -f -v "$ubuntu" "$debian" >/dev/null 2>&1 || true
  rm -rf "$work"
  run_verdict "$status" \
    "tar pin e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "tar pin e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

# shellcheck disable=SC2016 # expanded by the container's shell
dpkg_answer='pin=$1; shift; newest=$1; shift; for version in "$@"; do if dpkg --compare-versions "$version" gt "$newest"; then newest=$version; fi; done; echo "newest $newest"; if dpkg --compare-versions "$newest" gt "$pin"; then echo "against-pin newer"; elif dpkg --compare-versions "$newest" eq "$pin"; then echo "against-pin equal"; else echo "against-pin older"; fi'

in_ubuntu() { docker exec -e DEBIAN_FRONTEND=noninteractive "$ubuntu" "$@"; }
in_debian() { docker exec -e DEBIAN_FRONTEND=noninteractive "$debian" "$@"; }

stanzas() {
  local pocket=$1 file=$2 answer=$3 index versions
  if ! index=$(tar_pin_index_file "$evidence/indextargets.txt" "$pocket" main); then
    note "apt-get indextargets names no $pocket main Sources file, or more than one"
    return 0
  fi
  note "$pocket main: $index"
  in_ubuntu /usr/lib/apt/apt-helper cat-file "$index" | awk 'BEGIN{RS="";ORS="\n\n"} /^Package: tar\n/' > "$file" ||
    fail "/usr/lib/apt/apt-helper cat-file $index failed"
  indent "$file"
  mapfile -t versions < <(tar_pin_versions "$file")
  if [ "${#versions[@]}" -eq 0 ]; then
    note "$pocket main holds no Package: tar stanza"
    return 0
  fi
  in_ubuntu sh -c "$dpkg_answer" sh "$pin_version" "${versions[@]}" > "$answer" ||
    fail "dpkg --compare-versions failed on $pocket's tar versions ${versions[*]}"
  note "dpkg --compare-versions of ${versions[*]} against the pin $pin_version:"
  indent "$answer"
}

control() {
  local run=$1 container=$2 status=0
  shift 2
  docker exec -e OPENAT2_ENOSYS="$wrapper" "$container" "$@" > "$evidence/$run.txt" 2>&1 || status=$?
  indent "$evidence/$run.txt"
  echo "$run $status" >> "$evidence/statuses.txt"
  note "$run: exit $status"
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the report runs on amd64 (x86_64) only, since openat2-enosys filters the x86_64 system call table; this host is $(uname -m)"
command -v docker >/dev/null || fail "docker is not on PATH"
command -v bazel >/dev/null || fail "bazel is not on PATH, and the report loads its three images with bazel run of their bazel/images loaders"
mapfile -t inputs < <(tar_pin_inputs)
for input in "${inputs[@]}"; do
  [ ! -e "$evidence/$input" ] ||
    fail "$evidence/$input is there from an earlier run, and the verdict would read it: name an evidence directory that holds none of ${inputs[*]}"
done
pin=$(tar_pin_parse "$dockerfile") || fail "the pin cannot be read: $pin"
read -r pin_version pin_orig pin_debian <<<"$pin"
note "the pin of packages/daemon/docker/worker.Dockerfile: tar $pin_version, orig SHA-256 $pin_orig, debian SHA-256 $pin_debian"
pass

begin images
: > "$evidence/images.log"
load_image "$alpine_loader"
alpine_image=$loaded
load_image "$ubuntu_loader"
ubuntu_image=$loaded
load_image "$debian_loader"
debian_image=$loaded
pass

begin wrapper
docker run --rm --cpus 1 --memory 1g -v "$root:/repo:ro" -v "$work:/work" "$alpine_image" \
  sh -c 'apk add --no-cache build-base linux-headers && gcc --version | sed -n 1p && gcc -static -O2 -Wall -Wextra -Werror -o /work/openat2-enosys /repo/packages/daemon/docker/tar/openat2-enosys.c && chown "$1:$2" /work/openat2-enosys' \
  sh "$(id -u)" "$(id -g)" > "$evidence/wrapper.log" 2>&1 || {
  indent "$evidence/wrapper.log"
  fail "the tar stage's Alpine did not install build-base and linux-headers, or did not compile packages/daemon/docker/tar/openat2-enosys.c; its log is above"
}
indent "$evidence/wrapper.log"
pass

begin ubuntu-apt
docker run -d --rm --cpus 2 --memory 2g --name "$ubuntu" -v "$root:/repo:ro" -v "$work:/work:ro" "$ubuntu_image" sleep infinity >/dev/null ||
  fail "docker run of ubuntu 26.04 failed"
# shellcheck disable=SC2016 # expanded by the container's shell
note "$(in_ubuntu sh -c '. /etc/os-release && echo "$PRETTY_NAME"')"
in_ubuntu sed -i 's/^Types: deb$/Types: deb deb-src/' /etc/apt/sources.list.d/ubuntu.sources ||
  fail "the sed that turns deb-src on failed in ubuntu 26.04"
in_ubuntu cat /etc/apt/sources.list.d/ubuntu.sources > "$evidence/ubuntu.sources" ||
  fail "ubuntu 26.04 holds no /etc/apt/sources.list.d/ubuntu.sources"
indent "$evidence/ubuntu.sources"
in_ubuntu apt-get update --error-on=any -o Acquire::Retries=3 > "$evidence/ubuntu-apt.log" 2>&1 || {
  indent "$evidence/ubuntu-apt.log"
  fail "apt-get update failed in ubuntu 26.04; its log is above"
}
# shellcheck disable=SC2016 # apt's own format fields, not the shell's
in_ubuntu apt-get indextargets --format '$(SUITE) $(COMPONENT) $(FILENAME)' 'Identifier: Sources' > "$evidence/indextargets.txt" ||
  fail "apt-get indextargets failed in ubuntu 26.04"
indent "$evidence/indextargets.txt"
pass

begin index
stanzas resolute-security "$evidence/sources-tar.txt" "$evidence/newest.txt"
stanzas resolute-updates "$evidence/sources-tar-updates.txt" "$evidence/newest-updates.txt"
pass

begin ubuntu-tar
in_ubuntu apt-get install -y --no-install-recommends binutils >> "$evidence/ubuntu-apt.log" 2>&1 ||
  fail "apt-get install binutils failed in ubuntu 26.04; read ubuntu-apt.log"
in_ubuntu apt-get install -y --only-upgrade tar >> "$evidence/ubuntu-apt.log" 2>&1 ||
  fail "apt-get install --only-upgrade tar failed in ubuntu 26.04; read ubuntu-apt.log"
# shellcheck disable=SC2016 # dpkg-query's own format field, not the shell's
note "installed for tar-check.sh --imports: binutils $(in_ubuntu dpkg-query -W -f '${Version}' binutils)"
note "dpkg-query -W tar: $(in_ubuntu dpkg-query -W tar)"
in_ubuntu apt-cache policy tar > "$evidence/ubuntu-policy.txt" || fail "apt-cache policy tar failed in ubuntu 26.04"
indent "$evidence/ubuntu-policy.txt"
control ubuntu-imports "$ubuntu" sh "$tar_check" --imports /usr/bin/tar
control ubuntu-kernel "$ubuntu" setpriv --reuid=1000 --regid=1000 --clear-groups sh "$tar_check" /usr/bin/tar kernel ubuntu-kernel
control ubuntu-enosys "$ubuntu" setpriv --reuid=1000 --regid=1000 --clear-groups "$wrapper" run sh "$tar_check" /usr/bin/tar enosys ubuntu-enosys
pass

begin debian-tar
docker run -d --rm --cpus 2 --memory 2g --name "$debian" -v "$root:/repo:ro" -v "$work:/work:ro" "$debian_image" sleep infinity >/dev/null ||
  fail "docker run of debian trixie-slim failed"
# shellcheck disable=SC2016 # expanded by the container's shell
note "$(in_debian sh -c '. /etc/os-release && echo "$PRETTY_NAME"')"
{ in_debian apt-get update --error-on=any -o Acquire::Retries=3 && in_debian apt-get install -y --only-upgrade tar; } > "$evidence/debian-apt.log" 2>&1 || {
  indent "$evidence/debian-apt.log"
  fail "apt-get update or the upgrade of tar failed in debian trixie-slim; its log is above"
}
note "installed: nothing beyond the upgrade of tar, since tar-check.sh's runs need no program trixie-slim lacks"
note "dpkg-query -W tar: $(in_debian dpkg-query -W tar)"
in_debian apt-cache policy tar > "$evidence/debian-policy.txt" || fail "apt-cache policy tar failed in debian trixie-slim"
indent "$evidence/debian-policy.txt"
control debian-kernel "$debian" setpriv --reuid=1000 --regid=1000 --clear-groups sh "$tar_check" /usr/bin/tar kernel debian-kernel
control debian-enosys "$debian" setpriv --reuid=1000 --regid=1000 --clear-groups "$wrapper" run sh "$tar_check" /usr/bin/tar enosys debian-enosys
pass

begin verdict
tar_pin_verdict "$dockerfile" "$evidence" || exit 1
pass
run_end
