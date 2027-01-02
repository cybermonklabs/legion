# Runs inside the Job: what each step of a pass answers beside a person who types on, at the base and at the head.
set -u
grep -m1 'model name' /proc/cpuinfo
cat > /tmp/log.py <<'PY'
p='internal/dispatch/docs/block_index_pass.go'; s=open(p).read()
a='func (s *Service) writeBlockBatch(ctx context.Context, tx pgx.Tx, pass *preparedPass, size, most int, settle *refs.Owed) (batchResult, error) {\n'
assert s.count(a)==1
s=s.replace(a,'''func (s *Service) writeBlockBatch(ctx context.Context, tx pgx.Tx, pass *preparedPass, size, most int, settle *refs.Owed) (batchResult, error) {
	began := time.Now()
	result, err := s.writeBlockBatchLogged(ctx, tx, pass, size, most, settle)
	names := []string{"written", "last", "overtaken", "live-ahead", "stays-owed", "gone", "settled"}
	fmt.Printf("\\nSTEP %s v%d text=%d pending=%t locked=%t -> %s overtaken=%t writes=%d in %dms err=%v\\n", began.UTC().Format("05.000"), pass.version, pass.text, pass.pending, most < size,
		names[result.outcome], result.overtaken, result.writes, time.Since(began).Milliseconds(), err)
	return result, err
}

'''+a.replace('writeBlockBatch(','writeBlockBatchLogged('))
a='func (s *Service) runBlockPass(ctx context.Context, document owedDocument, settle *refs.Owed, limit time.Duration) (indexed, liveAhead bool, err error) {\n'
assert s.count(a)==1
s=s.replace(a,a+'	fmt.Printf("\\nRUN begins %s\\n", time.Now().UTC().Format("05.000"))\n')
open(p,'w').write(s)
p='internal/dispatch/docs/block_index_batches_test.go'; s=open(p).read()
a='	settleNow(d.writer, d.id)\n	if err := d.writer.roomFailure(d.id)'; assert s.count(a)==1
s=s.replace(a,'	fmt.Printf("\\nSETTLE begins %s\\n", time.Now().UTC().Format("05.000"))\n	settleNow(d.writer, d.id)\n	fmt.Printf("\\nSETTLE ends %s\\n", time.Now().UTC().Format("05.000"))\n	if err := d.writer.roomFailure(d.id)')
a='	waitForLandedAppends(t, d.writer, d.id)\n}\n'; assert s.count(a)==1
s=s.replace(a,'	waitForLandedAppends(t, d.writer, d.id)\n	fmt.Printf("\\nTYPED %s\\n", time.Now().UTC().Format("05.000"))\n}\n')
open(p,'w').write(s)
PY
cat > /tmp/read.py <<'PY'
import re,sys,glob,collections
turn=sys.argv[1]; shown=0
for f in sorted(glob.glob(f'/tmp/w-{turn}-*.out')):
    part=[]
    for l in open(f,errors='replace'):
        if re.match(r'(STEP|RUN|SETTLE|TYPED) ',l): part.append(l.strip())
        m=re.match(r'--- (PASS|FAIL): TestAPass\w+ \(([\d.]+)s\)',l)
        if m:
            c=collections.Counter(re.sub(r'^STEP \S+ v\d+ | writes=\d+ in \d+ms',' ',x).replace(' err=<nil>','').strip() for x in part if x.startswith('STEP'))
            n=collections.Counter(x.split()[0]+(' '+x.split()[1] if x.startswith('SETTLE') else '') for x in part)
            print(f'{m[1]} {m[2]} s: {dict(n)}')
            if m[1]=='FAIL' and shown<2 or m[1]=='PASS' and shown==0 and float(m[2])<5 and not hasattr(sys,'seen'):
                if m[1]=='PASS': sys.seen=True
                else: shown+=1
                for k,v in c.most_common(12): print(f'      {v:5} {k}')
                k=len(part)//2
                print('      ... from the middle of it'); print('\n'.join('      '+x[:190] for x in part[k:k+45]))
            part=[]
PY
build() {
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git checkout -qf "$2" || exit 1
	(cd packages/envoy && python3 /tmp/log.py && gofmt -l internal/dispatch/docs && go test -c -tags testhooks -o "/tmp/$1.test" ./internal/dispatch/docs) || { echo "BUILD FAILED $1"; exit 1; }
	echo "=== built $1 at $2 $(date +%T)"
}
build base "$NB"; build mine "$HB"
turn=0
for k in base mine mine base; do
	turn=$((turn+1)); echo "=== run $turn $k $(date +%T)"; tests=()
	for i in 1 2 3 4; do
		(cd packages/envoy/internal/dispatch/docs && timeout 14m "/tmp/$k.test" -test.count=5 -test.v -test.timeout 13m -test.run '^TestAPassEndsBesideAPersonWhoTypesOnAfterEachPause$' > "/tmp/w-$turn-$i.out" 2>&1) & tests+=($!)
	done
	wait "${tests[@]}"; python3 /tmp/read.py $turn | sed "s/^/$turn $k| /"
	echo "=== run $turn $k ended $(date +%T)"
done
