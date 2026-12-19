#!/usr/bin/env bash
# Plants plants.tsv's lines (`<after slice line>\t<trace line>`) into a copy of slice.txt, which is
# emb.txt's lines 899376-1019058 (e2e_embedder's test spawn), runs ckey-trace.py over the copy, and
# prints the reader's verdict on each planted open.
#
#   controls/run-controls.sh
set -u
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ttrace=/legion/scratch/tmp/i8856/ttrace

awk -F'\t' 'NR == FNR { plant[$1] = plant[$1] $2 "\n"; next }
  { print } FNR in plant { printf "%s", plant[FNR] }' "$here/plants.tsv" "$here/slice.txt" > "$here/planted.txt"

python3 "$here/../ckey-trace.py" --trace "$here/planted.txt" --opens-tsv "$here/planted-opens.tsv" \
  --checkout /legion/workspaces/cybermonklabs/legion/infra-8856 "$ttrace/t-trace-host" e2e_embedder > "$here/planted-report.txt"
echo "ckey-trace.py exited $? over planted.txt (full report: $here/planted-report.txt)"

# Each planted open or exec by its timestamp: its line in planted.txt, then the reader's row for it.
for stamp in 1797656502.414999 1797656502.470001 1797656502.470002 1797656520.730501 1797656520.730506 \
  1797656520.730507 1797656520.730503 1797656520.730504 1797656533.231702 1797656533.231703; do
  line=$(grep -n -F " $stamp " "$here/planted.txt" | cut -d: -f1)
  awk -F'\t' -v line="$line" '$2 == line { print $2 "\t" $3 "\t" $4 "\t" $5 "\t" $8 "\t" $10 }' "$here/planted-opens.tsv"
done
rm -- "$here/planted.txt"
