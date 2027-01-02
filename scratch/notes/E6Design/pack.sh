#!/usr/bin/env bash
# pack.sh <dir of kit> <ref> <title> <log> <script>
B=$(tar -C "$1" -czf - . | base64 -w0)
cat > "$5" <<EOS
#!/usr/bin/env bash
exec /opt/legion-remote-test/legion-remote-test.sh --ref $2 --owner engineering --project infra --one-shot --class build-nosandbox --cpus 8 --mem 24Gi --postgres-cpus 2 --postgres-mem 6Gi --postgres-data-disk 64Gi --work-disk 60Gi --deadline 5400 --artifacts /work/proof --out $4 --tail 400 --title "$3" --sh "mkdir -p /work/tmp/kit; echo $B | base64 -d | tar -xzf - -C /work/tmp/kit; bash /work/tmp/kit/run.sh"
EOS
