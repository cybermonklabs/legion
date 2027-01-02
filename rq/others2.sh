# others2.sh: each failed Full CI or CI run since a time, with the annotations of its failed ci job
R=cybermonklabs/legion; S=${1:-2027-01-02T03:20:00Z}
for w in ci-full.yaml; do for st in failure; do gh api "repos/$R/actions/workflows/$w/runs?per_page=60&status=$st&created=>=$S" --jq '.workflow_runs[]|[.id,.name,.event,.head_branch,.created_at]|@tsv' 2>/dev/null; done; done > f2.tsv
wc -l < f2.tsv
while IFS=$'\t' read -r id n ev b t; do
  gh api "repos/$R/actions/runs/$id/jobs?per_page=30" --jq '.jobs[]|select(.conclusion=="failure")|.id' | while read -r j; do
    echo "== $n $ev $b $t job $j"; gh api "repos/$R/check-runs/$j/annotations?per_page=50" --jq '.[]|select(.annotation_level=="failure")|.message' | grep -v 'noPluginInstall\|Process completed' | cut -c1-210
  done
done < f2.tsv > f2.out
grep -c '^==' f2.out; grep -n 'V2Issue\|issue_list_test\|ARestoreWhoseMarks' f2.out | head -20
