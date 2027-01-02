# labelrun.sh <name> <file of labels>: one bazel call with guaranteed CPUs at the commit in rq/head, which the branch BR must hold
cd /legion/scratch/tmp/rq; export REF=$(cat head) LEGION_REMOTE_TEST_SRC_BUNDLE=off
[ "$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/${BR:-scratch/INFRA-10507-ref-queues-merge} | cut -f1)" = "$REF" ] || { echo "origin does not hold $REF"; exit 6; }
a=(); while read -r l; do [ -n "$l" ] && a+=(--bazel "$l"); done < "$2"
echo "$1: ${#a[@]} words at $REF"
bash rt.sh "$1" --tail 400 --request-limits --cpus ${CPUS:-16} --mem 48Gi --work-disk 96Gi "${a[@]}"
grep -aE 'Executed [0-9]+ out of' $1.log | tail -1; grep -aoE '(FAIL|TIMEOUT): //\S+' $1.log | sort -u | cut -c1-170
