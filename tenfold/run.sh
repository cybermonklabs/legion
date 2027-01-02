# Runs tenfold/rows3.sh once for each name in tenfold/parts.
for part in $(cat tenfold/parts); do cp "tenfold/$part.env" tenfold/rows.env; echo "##### part $part $(date +%T)"; bash tenfold/rows3.sh; echo "##### part $part ended $? $(date +%T)"; done
