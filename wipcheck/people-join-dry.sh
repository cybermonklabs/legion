# people-join-dry.sh TREE FILE...: dry-runs each fault that patches FILE (a path under packages/envoy), prints its path.
tree="$1"; shift
cd "$tree" || exit 1
for file in "$@"; do
	grep -rlF "+++ b/packages/envoy/$file" --include='*.patch' packages/envoy | grep testdata/mutants
done | sort -u | while read -r fault; do
	if patch -p1 --dry-run --silent < "$fault" > /dev/null 2>&1; then echo "$fault"; else echo "DOES NOT APPLY $fault"; fi
done
