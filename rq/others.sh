# others.sh: the settled ci and Larger jobs of the last hours, with their failed targets
R=cybermonklabs/legion
gh api "repos/$R/actions/runs?per_page=100&status=completed&created=>=2027-01-02T03:30:00Z" --jq '.workflow_runs[]|[.id,.name,.event,.head_branch,.conclusion,.created_at]|@tsv' > runs.tsv
gh api "repos/$R/actions/runs?per_page=100&page=2&status=completed&created=>=2027-01-02T03:30:00Z" --jq '.workflow_runs[]|[.id,.name,.event,.head_branch,.conclusion,.created_at]|@tsv' >> runs.tsv
wc -l runs.tsv; cut -f2,5 runs.tsv | sort | uniq -c | sort -rn | head -12
