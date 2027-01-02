# failed tests of the running logs that are not in known.txt, with the lines above each
cd /legion/scratch/tmp/talks; touch known.txt
for L in "$@"; do cp $L nr.log; grep -aoE '\[[0-9,]+ / [0-9,]+\] [0-9]+ / [0-9]+ tests[^;]*' nr.log | tail -1
 grep -a -- '--- FAIL' nr.log | sed -E 's/^ *--- FAIL: //; s/ \(.*//' | sort -u | grep -vxFf known.txt > new.txt; 
 while read -r t; do echo "## $t"; grep -a -B14 -F -- "--- FAIL: $t (" nr.log | grep -av 'level=\|INFO dispatch\|^=== \|^--- PASS\|^ *goroutine\|^    	\|cloned from' | cut -c1-420 | tail -7; done < new.txt
done
