# times2.sh <commit> <base>: the reads at the commit against the tree before this issue's three parts
cd /legion/scratch/tmp/talks; L=$1; B=$2
for i in $(seq 60); do [ "$(git -C /legion/scratch/tmp/join ls-remote origin refs/heads/INFRA-10516/scratch-talks-landing | cut -f1)" = $L ] && break; sleep 10; done
for i in 1 2 3; do bash remote.sh times2 $L --second-ref $B --sh "LARGE=1; $(cat patch/marks-timing-v3.sh)" --artifacts /work/art --cpus 8 --mem 32Gi --class build-timing-n4d --request-limits --postgres-cpus 4 --deadline 5400 --tail 300 > times2.out 2>&1; grep -q 'exit 70' times2.out || break; done
python3 -I - remote-times2.log <<'P'
import re,sys
runs={};cur=None
for l in open(sys.argv[1],errors='replace'):
    m=re.match(r'RUN (\S+) (\d+) exit',l)
    if m: cur=m.group(1)+m.group(2)
    if 'DATA {' in l: print(cur,l.strip()[:260])
    m=re.search(r'TIME (\S+) (\S+) \| items (\d+) bytes (\d+) \| min ([\d.]+) median ([\d.]+)',l)
    if m and cur: runs.setdefault((m.group(1),m.group(2)),{})[cur]=(m.group(3),m.group(6))
for k,v in runs.items(): print(k[0].ljust(26),k[1].ljust(62),' '.join(f'{c}:{x[1]}({x[0]})' for c,x in v.items()))
P
