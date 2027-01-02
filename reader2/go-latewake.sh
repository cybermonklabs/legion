H=$1; R=/legion/scratch/tmp/t8535b/runs; cd /legion/scratch/tmp/t8535b/reader2; s=latewake${2:-}-${H:0:8}
b64=$(tar cz *.go plant_reader.py latewake.sh | base64 -w0)
"$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester late wake" --cpus 8 --mem 16Gi --shm 2Gi --work-disk 48Gi --deadline 4200 --out $R/$s.log --tail 3 --sh "mkdir -p /work/tmp/reader2 && echo $b64 | base64 -d | tar xz -C /work/tmp/reader2 && bash /work/tmp/reader2/latewake.sh" > $R/$s.submit 2>&1; echo "$s job exit $?"
grep -aE '^RUN|^NOT AS|DOES NOT FIT|FACT|^ *--- FAIL|undefined|build failed' $R/$s.log | cut -c1-420; grep -ahoE 'run 2027[0-9A-Za-z-]+' $R/$s.submit | sort -u
