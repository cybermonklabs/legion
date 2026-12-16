#!/usr/bin/env bash
# Parses real native APT captures, including optional checksums and escaped epochs,
# then exercises the real generator and installer over captured command boundaries.
# Each raw fixture retains its original command; replay is not signed-index proof.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"
# shellcheck source=scripts/apt-lock-lib.sh
source "$script_dir/apt-lock-lib.sh"
# shellcheck source=scripts/testdata/apt-lock/replay-lib.sh
source "$script_dir/testdata/apt-lock/replay-lib.sh"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export LC_ALL=C
fixtures="$script_dir/testdata/apt-lock"

run_uri_rows() {
  status=0
  output=$(apt_uri_rows "$1" 2>&1) || status=$?
  if [ -n "$output" ]; then printf '%s\n' "$output"; fi
  # The identity fields, without the URI each row keeps as its fifth.
  identities=$(awk '{ print $1, $2, $3, $4 }' <<<"$output")
}

# has_row <row>: true when the parser's output holds that whole row, URI included.
has_row() { grep -qxF -- "$1" <<<"$output" && echo true || echo false; }

reject_uri_rows() {
  echo "case: $1"
  run_uri_rows "$work/invalid.txt"
  check 'exits 1' "$(is "$status" 1)"
  check 'reports the malformed input' "$(contains "$output" "$2")"
}

for architecture in amd64 arm64; do
  echo "case: real $architecture listener URIs retain identities with and without checksums"
  run_uri_rows "$fixtures/listener-runtime.$architecture.print-uris.txt"
  check 'exits 0' "$(is "$status" 0)"
  expected=$(cat <<ROWS
libssl3 3.0.22-1~deb12u2 $architecture libssl3_3.0.22-1~deb12u2_${architecture}.deb
openssl 3.0.22-1~deb12u2 $architecture openssl_3.0.22-1~deb12u2_${architecture}.deb
ca-certificates 20250419~deb12u2 all ca-certificates_20250419~deb12u2_all.deb
libbrotli1 1.0.9-2+deb12u1 $architecture libbrotli1_1.0.9-2+deb12u1_${architecture}.deb
libkrb5support0 1.20.1-2+deb12u5 $architecture libkrb5support0_1.20.1-2+deb12u5_${architecture}.deb
libk5crypto3 1.20.1-2+deb12u5 $architecture libk5crypto3_1.20.1-2+deb12u5_${architecture}.deb
libkeyutils1 1.6.3-2 $architecture libkeyutils1_1.6.3-2_${architecture}.deb
libkrb5-3 1.20.1-2+deb12u5 $architecture libkrb5-3_1.20.1-2+deb12u5_${architecture}.deb
libgssapi-krb5-2 1.20.1-2+deb12u5 $architecture libgssapi-krb5-2_1.20.1-2+deb12u5_${architecture}.deb
libsasl2-modules-db 2.1.28+dfsg-10+deb12u1 $architecture libsasl2-modules-db_2.1.28+dfsg-10+deb12u1_${architecture}.deb
libsasl2-2 2.1.28+dfsg-10+deb12u1 $architecture libsasl2-2_2.1.28+dfsg-10+deb12u1_${architecture}.deb
libldap-2.5-0 2.5.13+dfsg-5 $architecture libldap-2.5-0_2.5.13+dfsg-5_${architecture}.deb
libnghttp2-14 1.52.0-1+deb12u3 $architecture libnghttp2-14_1.52.0-1+deb12u3_${architecture}.deb
libpsl5 0.21.2-1 $architecture libpsl5_0.21.2-1_${architecture}.deb
librtmp1 2.4+20151223.gitfa8646d.1-2+b2 $architecture librtmp1_2.4+20151223.gitfa8646d.1-2+b2_${architecture}.deb
libssh2-1 1.10.0-3+deb12u1 $architecture libssh2-1_1.10.0-3+deb12u1_${architecture}.deb
libcurl4 7.88.1-10+deb12u15 $architecture libcurl4_7.88.1-10+deb12u15_${architecture}.deb
curl 7.88.1-10+deb12u15 $architecture curl_7.88.1-10+deb12u15_${architecture}.deb
ROWS
  )
  check 'matches every package, version, architecture and cache filename' "$(is "$identities" "$expected")"
  check 'keeps each row'"'"'s URI as apt printed it, percent escapes and all' "$(has_row "libssl3 3.0.22-1~deb12u2 $architecture libssl3_3.0.22-1~deb12u2_${architecture}.deb http://snapshot.debian.org/archive/debian-security/20261210T000000Z/pool/updates/main/o/openssl/libssl3_3.0.22-1%7edeb12u2_${architecture}.deb")"
  check 'keeps a URI on every row' "$(is "$(awk 'NF == 5 && $5 ~ /^http:\/\/snapshot\.debian\.org\/archive\// { n++ } END { print n + 0 }' <<<"$output")" 18)"

  echo "case: real $architecture merge-window URIs decode epochs without changing cache filenames"
  run_uri_rows "$fixtures/merge-window-runtime.$architecture.print-uris.txt"
  check 'exits 0' "$(is "$status" 0)"
  expected=$(cat <<ROWS
libexpat1 2.9.0-1~deb13u1 $architecture libexpat1_2.9.0-1~deb13u1_${architecture}.deb
openssl-provider-legacy 3.5.10-1~deb13u1 $architecture openssl-provider-legacy_3.5.10-1~deb13u1_${architecture}.deb
libssl3t64 3.5.10-1~deb13u1 $architecture libssl3t64_3.5.10-1~deb13u1_${architecture}.deb
openssl 3.5.10-1~deb13u1 $architecture openssl_3.5.10-1~deb13u1_${architecture}.deb
ca-certificates 20250419+deb13u1 all ca-certificates_20250419+deb13u1_all.deb
perl-modules-5.40 5.40.1-6+deb13u1 all perl-modules-5.40_5.40.1-6+deb13u1_all.deb
libgdbm6t64 1.24-2 $architecture libgdbm6t64_1.24-2_${architecture}.deb
libgdbm-compat4t64 1.24-2 $architecture libgdbm-compat4t64_1.24-2_${architecture}.deb
libperl5.40 5.40.1-6+deb13u1 $architecture libperl5.40_5.40.1-6+deb13u1_${architecture}.deb
perl 5.40.1-6+deb13u1 $architecture perl_5.40.1-6+deb13u1_${architecture}.deb
libbrotli1 1.1.0-2+deb13u1 $architecture libbrotli1_1.1.0-2+deb13u1_${architecture}.deb
libunistring5 1.3-2 $architecture libunistring5_1.3-2_${architecture}.deb
libidn2-0 2.3.8-2 $architecture libidn2-0_2.3.8-2_${architecture}.deb
libffi8 3.4.8-2 $architecture libffi8_3.4.8-2_${architecture}.deb
libp11-kit0 0.25.5-3 $architecture libp11-kit0_0.25.5-3_${architecture}.deb
libtasn1-6 4.20.0-2+deb13u1 $architecture libtasn1-6_4.20.0-2+deb13u1_${architecture}.deb
libgnutls30t64 3.8.9-3+deb13u4 $architecture libgnutls30t64_3.8.9-3+deb13u4_${architecture}.deb
libkrb5support0 1.21.3-5+deb13u2 $architecture libkrb5support0_1.21.3-5+deb13u2_${architecture}.deb
libcom-err2 1.47.2-3+b12 $architecture libcom-err2_1.47.2-3+b12_${architecture}.deb
libk5crypto3 1.21.3-5+deb13u2 $architecture libk5crypto3_1.21.3-5+deb13u2_${architecture}.deb
libkeyutils1 1.6.3-6 $architecture libkeyutils1_1.6.3-6_${architecture}.deb
libkrb5-3 1.21.3-5+deb13u2 $architecture libkrb5-3_1.21.3-5+deb13u2_${architecture}.deb
libgssapi-krb5-2 1.21.3-5+deb13u2 $architecture libgssapi-krb5-2_1.21.3-5+deb13u2_${architecture}.deb
libsasl2-modules-db 2.1.28+dfsg1-9 $architecture libsasl2-modules-db_2.1.28+dfsg1-9_${architecture}.deb
libsasl2-2 2.1.28+dfsg1-9 $architecture libsasl2-2_2.1.28+dfsg1-9_${architecture}.deb
libldap2 2.6.10+dfsg-1 $architecture libldap2_2.6.10+dfsg-1_${architecture}.deb
libnghttp2-14 1.64.0-1.1+deb13u2 $architecture libnghttp2-14_1.64.0-1.1+deb13u2_${architecture}.deb
libnghttp3-9 1.8.0-1 $architecture libnghttp3-9_1.8.0-1_${architecture}.deb
libngtcp2-16 1.11.0-1+deb13u1 $architecture libngtcp2-16_1.11.0-1+deb13u1_${architecture}.deb
libngtcp2-crypto-gnutls8 1.11.0-1+deb13u1 $architecture libngtcp2-crypto-gnutls8_1.11.0-1+deb13u1_${architecture}.deb
libpsl5t64 0.21.2-1.1+b1 $architecture libpsl5t64_0.21.2-1.1+b1_${architecture}.deb
librtmp1 2.4+20151223.gitfa8646d.1-2+b5 $architecture librtmp1_2.4+20151223.gitfa8646d.1-2+b5_${architecture}.deb
libssh2-1t64 1.11.1-1+deb13u2 $architecture libssh2-1t64_1.11.1-1+deb13u2_${architecture}.deb
libcurl3t64-gnutls 8.14.1-2+deb13u7 $architecture libcurl3t64-gnutls_8.14.1-2+deb13u7_${architecture}.deb
liberror-perl 0.17030-1 all liberror-perl_0.17030-1_all.deb
git-man 1:2.47.3-0+deb13u1 all git-man_1%3a2.47.3-0+deb13u1_all.deb
git 1:2.47.3-0+deb13u1 $architecture git_1%3a2.47.3-0+deb13u1_${architecture}.deb
ROWS
  )
  check 'matches every package, decoded version, architecture and original cache filename' "$(is "$identities" "$expected")"
  check 'keeps the pool URI, which has no epoch, beside the escaped-epoch cache filename' "$(has_row "git 1:2.47.3-0+deb13u1 $architecture git_1%3a2.47.3-0+deb13u1_${architecture}.deb http://snapshot.debian.org/archive/debian/20261210T000000Z/pool/main/g/git/git_2.47.3-0%2bdeb13u1_${architecture}.deb")"
  check 'keeps a URI on every row' "$(is "$(awk 'NF == 5 && $5 ~ /^http:\/\/snapshot\.debian\.org\/archive\// { n++ } END { print n + 0 }' <<<"$output")" 37)"
done

# Negative controls mutate real captured rows, never an APT executable or a
# claimed successful capture. Omitting the checksum must not relax other fields.
row=$(awk 'substr($0,1,1) == "\047" { print; exit }' "$fixtures/listener-runtime.amd64.print-uris.txt")
awk '{ print $1, $2 }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a truncated package row is refused' 'malformed print-uris row'

awk '/ MD5Sum:/ { print $0, "extra"; exit }' "$fixtures/listener-runtime.amd64.print-uris.txt" > "$work/invalid.txt"
reject_uri_rows 'a package row with extra fields is refused' 'malformed print-uris row'

awk '{ $3="not-a-size"; print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a package row without a numeric byte count is refused' 'malformed print-uris row'

awk '{ sub(/.$/,"",$1); print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a package URI without its closing quote is refused' 'malformed print-uris row'

awk '{ sub(/http:/,"file:",$1); print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a package URI with an unexpected scheme is refused' 'unexpected package URI'

awk '{ $2="../" $2; print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a cache filename with a path component is refused' 'invalid cache filename'

awk '{ $2="extra_" $2; print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a cache filename without three identity components is refused' 'package filename needs name_version_arch.deb'

printf '%s\n%s\n' "$row" "$row" > "$work/invalid.txt"
reject_uri_rows 'duplicate download filenames are refused' 'duplicate download filename'

# A version 2 lock's rows, from the native amd64 lock: each needs its sixth field,
# an https URL of a .deb, which the image's repository rule downloads.
reject_lock_rows() {
  echo "case: $1"
  status=0
  output=$(apt_lock_rows "$work/invalid.lock" amd64 2>&1) || status=$?
  check 'exits 1' "$(is "$status" 1)"
  check 'reports the refused row' "$(contains "$output" "$2")"
}

echo 'case: the native amd64 lock is a valid version 2 lock'
status=0
output=$( { apt_metadata lock "$fixtures/listener-runtime.amd64.lock" && apt_lock_rows "$fixtures/listener-runtime.amd64.lock" amd64; } 2>&1) || status=$?
check 'exits 0' "$(is "$status" 0)"
check 'keeps every row with an https snapshot URL' "$(is "$(awk '$6 ~ /^https:\/\/snapshot\.debian\.org\/archive\// { n++ } END { print n + 0 }' <<<"$output")" 18)"

awk '$1 == "curl" { sub(/^https:/, "http:", $6) } { print }' "$fixtures/listener-runtime.amd64.lock" > "$work/invalid.lock"
reject_lock_rows 'a lock row whose URL is http is refused' 'package URL is not an https URL of a .deb'

awk '$1 == "curl" { NF = 5 } { print }' "$fixtures/listener-runtime.amd64.lock" > "$work/invalid.lock"
reject_lock_rows 'a version 1 row, with no URL, is refused' 'expected six single-space-separated package fields'

awk 'NR == 1 { $0 = "# apt-lock-v1" } { print }' "$fixtures/listener-runtime.amd64.lock" > "$work/invalid.lock"
echo 'case: a version 1 lock header is refused'
status=0
output=$(apt_metadata lock "$work/invalid.lock" 2>&1) || status=$?
check 'exits 1' "$(is "$status" 1)"
check 'names the version it expects' "$(contains "$output" 'expected # apt-lock-v2')"

for architecture in amd64 arm64; do
  echo "case: real generator replays captured $architecture package records in isolation"
  status=0
  apt_replay_run "$script_dir" "$work" generator "$architecture" || status=$?
  check 'generator baseline and all refusal controls pass' "$(is "$status" 0)"
done

summary 'apt-lock native URI parsing, captured generation and failure publication controls'
