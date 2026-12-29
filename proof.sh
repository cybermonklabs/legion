set -u; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; mkdir -p "${TMPDIR:=/tmp}"; cd packages/daemon
f() { grep -aE '^(ok|FAIL|panic|#)|^\s*--- (PASS|FAIL|SKIP)|own_deliveries_test.go:[0-9]+: |^\S+\.go:[0-9]' | grep -v 'testnats: waiting' | cut -c1-260; }
t() { go test -p 1 -vet=off -count=1 -timeout ${T:-280s} -v -run "$1" ./internal/intake 2>&1 | f; }
D=$(mktemp -d -p $TMPDIR); O=$PWD/internal/intake
x() { n=$1 file=$2 rows=$3; shift 3; echo "== $n"; cp $O/$file $D/$file; python3 - "$D/$file" "$@" <<'P'
import sys
p=sys.argv[1]; q=[v.encode().decode('unicode_escape') for v in sys.argv[2:]]; s=open(p).read()
for a,b in zip(q[::2],q[1::2]):
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
open(p,'w').write(s)
P
printf '{"Replace":{"%s":"%s"}}' $O/$file $D/$file > $D/o.json; T=170s GOFLAGS="-overlay=$D/o.json" t "$rows"; }
x no-abort consume.go 'TestAConsumerDeletedDuringItsOwn' ', jetstream.AbortOnMissingResource()' ''
x ends-when-nobody-serves consume.go 'TestARestartOfTheServerEnds' 'jetstream.AbortOnMissingResource()' 'jetstream.ConsumeErrHandler(func(c jetstream.ConsumeContext, err error) { if errors.Is(err, nats.ErrNoResponders) { c.Stop() } })'
x no-wait-for-the-handler consume.go 'TestAStoppedReaderWaits' '\t\t\t\tconsuming.Stop()\n\t\t\t\t<-consuming.Closed()\n' '\t\t\t\tconsuming.Stop()\n'
x dials-again durable_names.go 'TestAReaderOfAClosedGeneration' '\tif !open {\n\t\treturn nil, fmt.Errorf("read consumer %s on: %w", physical, nats.ErrConnectionClosed)\n\t}\n' '\tif !open {\n\t\tvar err error\n\t\tif js, err = d.on(ctx, physical); err != nil {\n\t\t\treturn nil, err\n\t\t}\n\t}\n'
x gap-watcher-ends-with-the-first-handle consume.go 'TestAForeignSequence' 'type ownReading struct {\n' 'type ownReading struct {\n\tfirst chan struct{}\n\tonce sync.Once\n' 'reading := &ownReading{end: end,' 'reading := &ownReading{first: make(chan struct{}), end: end,' '\t\t\tif !pinned.Load() {\n' '\t\t\treading.once.Do(func() { close(reading.first) })\n\t\t\tif !pinned.Load() {\n' 'go c.watchTaskStreamGaps(ctx, reading.closed, gaps)' 'go c.watchTaskStreamGaps(ctx, reading.first, gaps)'
x foreign-gap-reported consume.go 'TestAForeignSequence' '\t\t\tif metadata, delivered := own.OfJetStream(message); delivered {\n' '\t\t\tif foreign, err := message.Metadata(); err == nil && foreign.Stream != info.Stream && beforeCheck != nil {\n\t\t\t\tbeforeCheck(foreign.Sequence.Stream)\n\t\t\t}\n\t\t\tif metadata, delivered := own.OfJetStream(message); delivered {\n' 'type ownReading struct {\n' 'var beforeCheck func(uint64)\n\ntype ownReading struct {\n' '\treading, err := consumeOwn(consumer, c.names, c.spec, func(' '\tif gaps != nil {\n\t\tbeforeCheck = func(sequence uint64) { gaps.enqueue(delivered+1, sequence-1) }\n\t}\n\treading, err := consumeOwn(consumer, c.names, c.spec, func('
rm -r $D
