#!/usr/bin/env bash
set -uo pipefail

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "$scripts/../../.." && pwd -P)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-fetch-test.XXXXXXXX") || exit 1
trap 'rm -rf -- "$work"' EXIT
cd -- "$work" || exit 1

cat >server.mjs <<'JS'
import { appendFileSync, existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";

for (const directory of process.argv.slice(2)) {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const { pathname } = new URL(request.url);
      appendFileSync(`${directory}/hits`, `${pathname}\n`);
      const fail = `${directory}/fail`;
      if (existsSync(fail)) {
        const left = Number(readFileSync(fail, "utf8")) - 1;
        left > 0 ? writeFileSync(fail, String(left)) : rmSync(fail);
        return new Response("", { status: 503 });
      }
      const file = `${directory}/files${pathname}`;
      return existsSync(file) ? new Response(Bun.file(file)) : new Response("", { status: 404 });
    },
  });
  await Bun.write(`${directory}/url`, String(server.url));
}
JS
mkdir mirror origin
bun server.mjs mirror origin &
server=$!
trap 'kill "$server"; rm -rf -- "$work"' EXIT
until [ -s mirror/url ] && [ -s origin/url ]; do kill -0 "$server" || exit 1; sleep 0.1; done

echo 'the archive' >right
echo 'other bytes' >wrong
digest() { local line; line=$(sha256sum <"$1") && echo "${line%% *}"; }
sha=$(digest right)
other=$(digest wrong)
mirror=$(<mirror/url)archive.tar.zst
origin=$(<origin/url)archive.tar.zst
refused=http://127.0.0.1:1/archive.tar.zst
mkdir stub
cat >stub/sha256sum <<SH
#!/bin/bash
if [ -e '$work/stub/fail-once' ]; then rm -f -- '$work/stub/fail-once'; echo 'sha256sum: -: Permission denied' >&2; exit 1; fi
exec '$(env -i PATH=/usr/bin:/bin /bin/bash -c 'command -v sha256sum')' "\$@"
SH
cat >stub/curl <<SH
#!/bin/bash
printf '%s\n' "\$*" >>'$work/stub/curl-calls'
exec '$(env -i PATH=/usr/bin:/bin /bin/bash -c 'command -v curl')' "\$@"
SH
chmod +x stub/sha256sum stub/curl

serve() {
  rm -rf -- "$1/files" && mkdir "$1/files" && : >"$1/hits"
  [ -z "${2:-}" ] || cp "$2" "$1/files/archive.tar.zst"
}

fetch() {
  status=0
  env -i PATH="${stub:+$stub:}/usr/bin:/bin" /bin/bash "$scripts/release-fetch.sh" out.tar.zst "$sha" "$@" >log 2>&1 || status=$?
  log=$(<log)
}

asked() { echo "$(wc -l <mirror/hits) $(wc -l <origin/hits)"; }
holds() { [ -f out.tar.zst ] && is "$(digest out.tar.zst)" "$1" || echo false; }
says() { contains "$log" "$1"; }

check "the action's PATH holds curl and sha256sum" \
  "$(env -i PATH=/usr/bin:/bin /bin/bash -c 'command -v curl sha256sum' >/dev/null && echo true || echo false)"

serve mirror right
serve origin right
fetch "$mirror" "$origin"
check "a mirror that serves the archive is the only URL asked" "$(is "$status $(asked)" "0 1 0")"
check "the archive is the mirror's" "$(holds "$sha")"

serve mirror
serve origin right
fetch "$mirror" "$origin"
check "a mirror that answers 404 is asked three times, then the origin once" "$(is "$status $(asked)" "0 3 1")"
check "the log names the mirror and curl's exit" "$(says "dispatch_release_fetch: $mirror: curl exit 22")"
check "the archive is the origin's" "$(holds "$sha")"

serve origin right
fetch "$refused" "$origin"
check "a mirror that refuses the connection leaves the archive to the origin" "$(is "$status $(wc -l <origin/hits) $(holds "$sha")" "0 1 true")"
check "the log names the mirror and curl's exit" "$(says "dispatch_release_fetch: $refused: curl exit 7")"

serve mirror wrong
serve origin right
fetch "$mirror" "$origin"
check "other bytes from the mirror are refused once, and the origin's are taken" "$(is "$status $(asked) $(holds "$sha")" "0 1 1 true")"
check "the log names the mirror and the SHA-256 of what it served" "$(says "dispatch_release_fetch: $mirror: served bytes of SHA-256 $other, not $sha")"

serve mirror right
serve origin right
touch stub/fail-once
stub=$work/stub fetch "$mirror" "$origin"
check "a mirror whose bytes get no SHA-256 leaves the archive to the origin" "$(is "$status $(asked) $(holds "$sha")" "0 1 1 true")"
check "the log names the mirror and the failed SHA-256" "$(says "dispatch_release_fetch: $mirror: no SHA-256 of the bytes it served")"

serve origin right
touch stub/fail-once
stub=$work/stub fetch "$origin"
check "an origin whose bytes get no SHA-256 fails the fetch" "$(is "$status $(wc -l <origin/hits)" "1 1")"
check "that fetch leaves no archive" "$([ ! -e out.tar.zst ] && echo true || echo false)"

serve mirror wrong
serve origin wrong
echo 'an earlier file' >out.tar.zst
fetch "$mirror" "$origin"
check "other bytes from every URL fail the fetch" "$(is "$status $(asked)" "1 1 1")"
check "a failed fetch leaves no archive, not even an earlier one" "$([ ! -e out.tar.zst ] && echo true || echo false)"
check "the log names each URL and the fetch's end" "$(is "$(says "$mirror: served bytes of SHA-256 $other")$(says "$origin: served bytes of SHA-256 $other")$(says "no URL served the bytes of SHA-256 $sha")" truetruetrue)"

serve mirror right
serve origin right
fetch "$origin"
check "an origin alone is the only URL asked" "$(is "$status $(asked) $(holds "$sha")" "0 0 1 true")"

serve origin wrong
fetch "$origin"
check "other bytes from an origin alone fail the fetch" "$(is "$status $(wc -l <origin/hits)" "1 1")"
check "that fetch leaves no archive" "$([ ! -e out.tar.zst ] && echo true || echo false)"

serve mirror
serve origin right
echo 1 >origin/fail
: >stub/curl-calls
stub=$work/stub fetch "$mirror" "$origin"
check "the origin is asked again after a 503" "$(is "$status $(asked) $(holds "$sha")" "0 3 2 true")"
check "curl retries the mirror twice and the origin five times" \
  "$(is "$(sed -n 's/.* --retry \([0-9]*\) .*/\1/p' stub/curl-calls | paste -sd ' ')" "2 5")"

fetch
check "a fetch without a URL is refused" "$(is "$status $(says 'usage: release-fetch.sh')" "2 true")"

summary "release-fetch.sh"
