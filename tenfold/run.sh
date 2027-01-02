# Runs tenfold/rows5.sh once for each name in tenfold/parts, until a newer order comes.
all=$(mktemp); rm -f /tmp/newer; export ORDER=$(git rev-parse HEAD)
for part in $(cat tenfold/parts); do cp "tenfold/$part.env" tenfold/rows.env; echo "##### part $part $(date +%T)"; bash tenfold/rows5.sh 2>&1 | tee -a "$all"; echo "##### part $part ended ${PIPESTATUS[0]} $(date +%T)"; [ -e /tmp/newer ] && break; done
echo "##### RESULTS AGAIN"; grep -aE 'model name|shared_buffers|=== built|=== run|LOCK RESULT|LOCK TICK|FAIL|^panic' "$all" | cut -c1-330; echo "##### END"
