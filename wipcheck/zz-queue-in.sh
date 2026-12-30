#!/usr/bin/env bash
# zz-queue-in.sh ENVOY FILE: lays the queue's watch into one tree of the broker
set -euo pipefail; cp "$2" "$1/internal/cipher/natscallout/zz_queue.go"
python3 - "$1" <<'P'
import sys; r=sys.argv[1]
def sub(p,a,b):
    s=open(r+p).read(); assert s.count(a)==1,(p,a,s.count(a)); open(r+p,'w').write(s.replace(a,b))
c='/internal/cipher/natscallout/callout.go'
sub(c,'	go s.beatWhileTurning()\n','	go s.beatWhileTurning()\n	go s.zzWatch()\n')
sub(c,'			s.answer.answer(msg, received, s.answer.decideWithin(ctx, deadline))\n','''			zzBegan := time.Now()
			zzWaitedNs.Add(int64(zzBegan.Sub(received)))
			s.answer.answer(msg, received, s.answer.decideWithin(ctx, deadline))
			zzNs.Add(int64(time.Since(zzBegan)))
			zzDone.Add(1)
''')
m='/cmd/cipherd/main.go'
sub(m,'	paths := newSessionPaths(pathPool,','	natscallout.ZZPools.Store("path", pathPool)\n	paths := newSessionPaths(pathPool,')
sub(m,'			defer holdPool.Close()\n','			defer holdPool.Close()\n			natscallout.ZZPools.Store("hold", holdPool)\n')
P
