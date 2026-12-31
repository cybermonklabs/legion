#!/usr/bin/env bash
# wrapper.sh stands in as the stack's Dispatch: it runs the old build and, on a file in CTL, migrates, starts the new build on the same listening socket, or stops either.
CTL=/work/tmp/ctl B=/work/tmp/builds; mkdir -p $CTL; env -0 > $CTL/env; old= new= n=1
unset DISPATCH_DEV_SIGNIN DISPATCH_INSECURE_COOKIE; export DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_SIGNING_KEY=tester-shared-signing-key-of-both-builds
ready() { local i ok=0; for i in $(seq 1 1200); do kill -0 $2 2>/dev/null || return; [ "$(curl -s -o /dev/null --max-time 5 -w '%{http_code}' "http://127.0.0.1:$(cat $CTL/port)/readyz")" = 200 ] && ok=$((ok+1)) || ok=0; [ $ok -ge 40 ] && break; [ $ok = 0 ] && sleep 0.2; done; echo "$ok" > $CTL/$1; }
gone() { kill -TERM $1; wait $1; echo "exit $?" > $CTL/$2; }
trap 'kill -TERM $old $new 2>/dev/null; wait; exit 143' TERM INT
$B/dispatch-old & old=$!
did() { [ -e $CTL/$1 ] && [ ! -e $CTL/$1.did ] && : > $CTL/$1.did; }
while :; do
  if did migrate; then DISPATCH_MIGRATE_STEP=on $B/dispatch-new migrate > $CTL/migrate.log 2>&1; echo $? > $CTL/migrated; fi
  if did start-new; then env DISPATCH_MIGRATE_STEP=on $([ -s $CTL/form ] && echo DISPATCH_SESSION_COPY_FORM=$(cat $CTL/form)) $B/dispatch-new & new=$!; ready new-ready $new; fi
  if did stop-old; then gone $old old-gone; old=; fi
  if did start-old; then $B/dispatch-old & old=$!; ready old-ready-2 $old; fi
  if did stop-new; then gone $new new-gone; new=; fi
  for p in $old $new; do kill -0 $p 2>/dev/null || { echo "wrapper: a build ended by itself (pid $p)"; echo "$p" >> $CTL/died; kill -TERM $old $new 2>/dev/null; wait; exit 1; }; done
  sleep 0.2
done
