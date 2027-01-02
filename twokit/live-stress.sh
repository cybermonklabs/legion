# usage: live-stress.sh <full head> <out prefix>
set -u
cd /legion/scratch/tmp; S=$(dirname "$(readlink -f "$0")")/live-stress-in.sh
"$LEGION_REMOTE_TEST" --ref "$1" --shm 16Gi --cpus 16 --mem 48Gi --deadline 2400 --sh "echo $(base64 -w0 < $S) | base64 -d > /tmp/in.sh && bash /tmp/in.sh" --out "$2.log" > "$2.out" 2>&1; echo "code $?"; tail -2 "$2.out" | cut -c1-250
grep -a 'run 2027' "$2.log" | head -1 | cut -c1-160; grep -a '^RESULT' "$2.log" | cut -c1-900
