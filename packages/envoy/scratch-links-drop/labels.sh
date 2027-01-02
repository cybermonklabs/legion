# labels.sh <commit> <dir under internal/dispatch>... : prints --bazel arguments for the go_test rules of each package
T=$1; shift
for d in "$@"; do
  git -C /legion/scratch/tmp/links-drop/repo ls-tree -r --name-only $T packages/envoy/$d | grep BUILD.bazel$ | while read -r b; do
    p=${b%/BUILD.bazel}
    git -C /legion/scratch/tmp/links-drop/repo show $T:$b | grep -A1 -E '^go_test\(' | grep -oE 'name = "[^"]+"' | cut -d'"' -f2 | while read -r n; do printf -- '--bazel //%s:%s\n' $p $n; done
  done
done
