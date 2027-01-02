cd packages/envoy; S=internal/dispatch/store; M=$S/migrations/20270102112005_conversations_agree.up.sql; O=$(mktemp -d); bad=0
run() { # name, expected exit
  go test -tags testhooks -count=1 -v -timeout 300s -run '^TestTheFillOfTheReleaseBeforeEndsPastConversations$' ./$S > $O/$1 2>&1; r=$?
  echo "RUN $1 exit $r, want $2"; [ $r = $2 ] || bad=1
  grep -E "^ *--- |^ok|^FAIL|^panic|key_fill_past_conversations_test.go:[0-9]+:" $O/$1 | grep -v "cloned from" | cut -c1-500 | head -16
  git checkout -q -- . ; }
swap() { python3 -I - "$@" <<'P' || { echo "SWAP FAILED $1"; bad=1; }
import sys
f,a,b=sys.argv[1:4]
s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,'w').write(s.replace(a,b))
P
}
run head 0
swap $M '  after insert or update of dismissed_at, uncovered on public.user_threads' '  after insert or update on public.user_threads'
swap $M '  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at, uncovered = excluded.uncovered
    where (held.dismissed_at, held.uncovered) is distinct from (excluded.dismissed_at, excluded.uncovered);' '  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at, uncovered = excluded.uncovered;'
run control-from-threads 1
swap $M '  after insert or update of dismissed_at, uncovered or delete on public.user_agent_comment_thread_dismissed' '  after insert or update or delete on public.user_agent_comment_thread_dismissed'
swap $M '  if found then
    return null;
  end if;
  insert into public.user_threads as held' '  insert into public.user_threads as held'
swap $M '    where held.agent_session_id is not null
      and (held.dismissed_at, held.uncovered) is distinct from (excluded.dismissed_at, excluded.uncovered);' '    where held.agent_session_id is not null;'
run control-from-dismissed 1
exit $bad
