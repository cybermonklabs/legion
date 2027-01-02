# each running or ended cluster log of mine: progress, and the red tests with their texts
for L in $(ls -t /legion/scratch/tmp/legion-remote-test-2027*-{42f4a9c83555,674fed4f2839,3ee11ef35cc7,d2c4a2551730,7af5f8c30461,c979ccff10a2,649392f0880b}-*.log 2>/dev/null); do
  echo "== $(basename $L) $(date -u -r $L +%H:%M)"; grep -aoE '\[[0-9,]+ / [0-9,]+\] [0-9]+ / [0-9]+ tests[^;]*' $L | tail -1
  grep -aE '^--- FAIL|^ok |^FAIL: |^FAIL\b|s; cap |^panic: test|zz_press|exit [0-9]+$|^--- PASS: Test(Conversation|Both|AMuted|AReadReply|OnlyThe|ADismissalThat)' $L | sed -E 's/\(see .*//' | sort -u | cut -c1-200 | tail -40
done
