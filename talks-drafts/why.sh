# why.sh <log> <target name>...: the failing lines of a red target
L=$1; shift; cp "$L" /legion/scratch/tmp/talks/why.log; cd /legion/scratch/tmp/talks
for k in "$@"; do echo "##### $k"; n=$(grep -anE "^FAIL: //.*:$k " why.log | head -1 | cut -d: -f1); [ -z "$n" ] && continue
 m=$(tail -n +$((n+4)) why.log | grep -anE '^FAIL: //|^INFO: From Testing|^(=){60,}$' | head -2 | tail -1 | cut -d: -f1)
 tail -n +$n why.log | head -n $((m+6)) > why.part; grep -aE '^ *--- FAIL|took [0-9.]+ s; cap|^panic: test|NOT COMPLETE' why.part | cut -c1-250 | head -12
 for t in $(grep -aoE '^ *--- FAIL: [A-Za-z0-9_]+' why.part | awk '{print $3}' | sort -u | head -5); do grep -an "NAME  $t\|RUN   $t" why.part | head -1 > /dev/null; done
 grep -aE '^    [a-z_0-9]+_test\.go:[0-9]+: ' why.part | grep -avE 'cloned from|KEY FILL|seeded in|row security:|relation locks' | cut -c1-700 | tail -12
done
