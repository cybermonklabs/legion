# times4.sh <head> <base>: marks-timing-v4.sh with m/agent_states.go as the repair
cd /legion/scratch/tmp/talks; F=$(base64 -w0 m/agent_states.go)
for i in 1 2 3; do bash remote.sh times5 $1 --second-ref $2 --sh "LARGE=1; FIX=$F; $(cat patch/marks-timing-v4.sh)" --artifacts /work/art --cpus 8 --mem 32Gi --class build-timing-n4d --request-limits --postgres-cpus 4 --deadline 5400 --tail 300 > times5.out 2>&1; grep -q 'exit 70' times5.out || break; done
head -1 times5.out; grep -aE '^ROW|^DRIVE|^NOT READY|^BUILT|^no |DATA|^the repair' remote-times5.log | cut -c1-330
