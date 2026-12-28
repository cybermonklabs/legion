#!/usr/bin/env bash
# The Go steps of the whole repository on this commit's parent (new) and on the parent's parent (old):
# whether a step other than nogo has another key, and how many nogo steps are of third-party packages.
main() {
  set -uo pipefail
  cd "$(git rev-parse --show-toplevel)" || exit 1
  local work out t new old; work=$(mktemp -d "${RUNNER_TEMP:-/work}/both.XXXXXX"); out=/work/keys-out; mkdir -p "$out"
  new=$(git rev-parse HEAD^) old=$(git rev-parse HEAD^^)
  cp proof/both.py "$work/"
  curl -sSfL --retry 5 -o "$work/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 && echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $work/bazel" | sha256sum -c --quiet && chmod +x "$work/bazel" || { echo "RESULT no bazelisk"; exit 1; }
  export PATH=$work:$PATH BAZELISK_HOME=$work/bazelisk
  for t in old new; do
    git checkout -q --detach "${!t}" && rm -rf proof
    echo "FACT $t commit=$(git rev-parse HEAD) clean=$([[ -z $(git status --porcelain) ]] && echo yes || echo no)"
    # Bazel records a step's key only where a cache is set, so an empty disk cache is.
    bazel --output_user_root="$work/root" build --config=ci --disk_cache="$work/disk-$t" --repository_cache="$work/downloads" --execution_log_compact_file="$out/$t.binpb.zst" \
      //tools/uncomment:all //tools/quality/internal/run:all //packages/envoy/internal/roleframe:all //packages/envoy/internal/session:all --build_tag_filters=-manual >"$work/$t.log" 2>&1
    echo "RESULT build $t exit=$? $(grep -E 'INFO: [0-9]+ process' "$work/$t.log")"; grep -E '^ERROR' "$work/$t.log" | head -5
    sha256sum "$(find -L "$work"/root/*/execroot/_main/bazel-out -path '*builder_reset/builder' -type f | head -1)" | cut -c1-64 | sed "s/^/FACT $t builder /"
    bazel --output_user_root="$work/root" clean >/dev/null 2>&1
    bazel --output_user_root="$work/root" shutdown
    bazel --host_jvm_args=-Xmx48g --output_user_root="$work/root" aquery --config=ci --repository_cache="$work/downloads" --keep_going --output=text --noinclude_commandline --noinclude_artifacts \
      'mnemonic("^(Go.*|RunNogo|ValidateNogo|.*Binaries|DispatchVariantBuilds)$", deps(//...))' >"$work/$t.txt" 2>"$work/$t.err"
    echo "RESULT aquery $t exit=$? lines $(wc -l <"$work/$t.txt")"; grep -E '^ERROR' "$work/$t.err" | head -5
    python3 "$work/both.py" count "$work/$t.txt"
  done
  python3 "$work/both.py" compare "$work/old.txt" "$work/new.txt"
}
main "$@"
exit
