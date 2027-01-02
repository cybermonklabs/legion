cd /legion/scratch/tmp/talks; N=$1
for i in 1 2 3 4 5; do timeout 400 git -C /legion/scratch/tmp/join push -q -f origin "$N:refs/heads/INFRA-10516/scratch-talks-landing" 2>&1 | tail -2; [ "$(git -C /legion/scratch/tmp/join ls-remote origin refs/heads/INFRA-10516/scratch-talks-landing | cut -f1)" = $N ] && { echo "pushed $N"; break; }; done
F=$(base64 -w0 m/agent_states.left.go); R=$(base64 -w0 m/agent_states.rowsfirst.go)
for i in 1 2 3; do bash remote.sh repair $N --sh "LEFT=$F; ROWS=$R; $(cat repair-pod.sh)" --cpus 16 --mem 32Gi --postgres-cpus 4 --deadline 5400 --tail 300 > repair.out 2>&1; grep -q 'exit 70' repair.out || break; done; head -1 repair.out; grep -aE '^HEAD|^vet|^RUN|--- |_test.go:|\.go:[0-9]+:[0-9]+|^ok|^FAIL' remote-repair.log | cut -c1-420 | head -70
