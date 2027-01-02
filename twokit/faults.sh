# usage: faults.sh <full head> <faults file> <out prefix> [names...]
set -u
cd /legion/scratch/tmp; packed=$(gzip -9c "$2" | base64 -w0); H=$1; O=$3; shift 3
"$LEGION_REMOTE_TEST" --ref "$H" --sh "mkdir -p /tmp/f && echo $packed | base64 -d | gunzip > /tmp/f/faults.py && python3 -I /tmp/f/faults.py \$PWD $*" --cpus 8 --mem 16Gi --deadline 2700 --out "$O.log" > "$O.out" 2>&1; echo "code $?"
grep -a 'run 2027' "$O.log" | head -1 | cut -c1-160; grep -aE '^FAULT' "$O.log"
