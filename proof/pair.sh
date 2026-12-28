#!/usr/bin/env bash
# Whether two heads compile together: every small and medium test of four packages, listed and built at this commit's parent.
main() {
  set -uo pipefail
  cd "$(git rev-parse --show-toplevel)" || exit 1
  local what=$1; shift
  local work out; work=$(mktemp -d "${RUNNER_TEMP:-/work}/pair.XXXXXX"); out=/work/keys-out; mkdir -p "$out"
  git checkout -q --detach HEAD^ && rm -rf proof
  echo "FACT commit=$(git rev-parse HEAD) clean=$([[ -z $(git status --porcelain) ]] && echo yes || echo no)"
  curl -sSfL --retry 5 -o "$work/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 && echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $work/bazel" | sha256sum -c --quiet && chmod +x "$work/bazel" || { echo "RESULT no bazelisk"; exit 1; }
  export PATH=$work:$PATH BAZELISK_HOME=$work/bazelisk
  local e=packages/envoy p set=''; for p in "$@"; do set+="//$e/$p:all + "; done; set=${set% + }
  bazel --output_user_root="$work/root" query "let t = tests($set) in (attr(size, 'small|medium', \$t) except attr(tags, '\\bmanual\\b', \$t))" --output=xml > "$out/tests.xml" 2> "$work/query.log" || { tail -5 "$work/query.log"; echo "RESULT query failed"; exit 1; }
  python3 - "$out/tests.xml" > "$out/tests.tsv" <<'P'
import sys, xml.etree.ElementTree as X
for r in X.parse(sys.argv[1]).getroot().iter('rule'):
    size = r.find("string[@name='size']"); tags = r.find("list[@name='tags']")
    print(r.get('name'), r.get('class'), size.get('value') if size is not None else '', ','.join(sorted(t.get('value') for t in tags)) if tags is not None else '', sep='\t')
P
  echo "RESULT $(wc -l < "$out/tests.tsv") tests"; sed 's/^/TEST\t/' "$out/tests.tsv"
  [[ $what == test ]] || exit 0
  cut -f1 "$out/tests.tsv" > "$work/labels"
  bazel --output_user_root="$work/root" build --config=ci --keep_going --norun_validations --target_pattern_file="$work/labels" > "$work/build.log" 2>&1; local code=$?
  echo "RESULT build exit=$code $(grep -E 'INFO: ([0-9]+ process|Elapsed)' "$work/build.log" | tr '\n' ' ')"
  grep -E '^ERROR|\.go:[0-9]+:[0-9]+:' "$work/build.log" | sort -u | cut -c1-400 | head -60 | sed 's/^/RESULT /'
  exit "$code"
}
main "$@"; exit
