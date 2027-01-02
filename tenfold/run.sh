# Runs tenfold/rows3.sh once for each name in tenfold/parts, and prints the result lines again at the end, since a long log of a pod keeps only its newest part.
all=$(mktemp)
for part in $(cat tenfold/parts); do cp "tenfold/$part.env" tenfold/rows.env; echo "##### part $part $(date +%T)"; bash tenfold/rows3.sh 2>&1 | tee -a "$all"; echo "##### part $part ended ${PIPESTATUS[0]} $(date +%T)"; done
echo "##### RESULTS AGAIN"; grep -aE 'model name|shared_buffers|=== built|=== run|LOCK RESULT|LOCK TICK|FAIL|^panic' "$all" | cut -c1-330; echo "##### END"
