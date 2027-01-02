cd /legion/scratch/tmp/talks; L=$(cat landing6.txt)
for i in 1 2 3; do bash remote.sh fill $L --sh "$(cat fill-pod.sh)" --cpus 16 --mem 32Gi --postgres-cpus 4 --deadline 5400 --tail 300 > fill.out 2>&1; grep -q 'exit 70' fill.out || break; done; head -1 fill.out; grep -aE '^RUN|--- |_test.go:|SWAP|^ok|^FAIL' remote-fill.log | cut -c1-520 | head -60
