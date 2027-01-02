set -euo pipefail
# run-labels.sh <name> <commit> <base> <label>...: start test-target.yaml for exact labels
cd /tmp; n=$1 c=$2 b=$3; shift 3
gh workflow run test-target.yaml -R cybermonklabs/legion --ref main -f tested_sha=$c -f base_sha=$b -f labels="$*" -f request_id=infra-10563-$n
