cd packages/envoy; A=internal/dispatch; O=$(mktemp -d); bad=0
go vet -tags testhooks ./$A/api/tests/inbox ./$A/api/tests/conversations ./$A/api/tests/access > $O/vet 2>&1; echo "vet exit $?"; head -20 $O/vet
go vet -tags "twobuild testhooks" ./cmd/dispatch > $O/vet2 2>&1; echo "vet twobuild exit $?"; head -20 $O/vet2
run() { # name, expected exit, package, tests
  go test -tags testhooks -count=1 -v -timeout 240s -run "^($4)\$" ./$A/api/tests/$3 > $O/$1 2>&1; r=$?
  echo "RUN $1 exit $r, want $2"; [ $r = $2 ] || bad=1
  grep -E "^ *--- |^ok|^FAIL|^panic|(conversation_reads|direct_messages|access_log)_test.go:[0-9]+:" $O/$1 | grep -v "cloned from" | cut -c1-420 | head -${5:-24}
  git checkout -q -- . ; }
READS='TestAReadStopsBeforeTheFirstReplyThatWasNotShown|TestAMarkWaitsForAReplyThatIsBeingStored'
swap() { python3 -I - "$@" <<'P' || { echo "SWAP FAILED $1"; bad=1; }
import sys
f,a,b=sys.argv[1:4]
s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,'w').write(s.replace(a,b))
P
}
run inbox 0 inbox "$READS"
run conversations 0 conversations TestOverlappingRepliesReadByIDInOppositeOrdersBothLand
run access 0 access TestADismissThatWaitedForAnotherDismissOfItsRowNamesNoDismissal
swap $A/api/inbox/state.go '		return lockInboxAgentRoots(ctx, tx, conversations)' '		_ = conversations
		return nil'
run control-no-lock 1 inbox "$READS"
swap $A/inbox/inboxsql/conversations.go 'over (partition by root_id order by created_at) as missed' 'over (partition by root_id order by created_at rows unbounded preceding) as missed'
run control-same-time 1 inbox "$READS"
swap $A/inbox/inboxsql/conversations.go '	       greatest(held.read_through, ` + agentMarkOf("root.direct_session_id") + `) as read_through, held.dismissed_at' '	       held.read_through as read_through, held.dismissed_at'
run control-cleared 1 inbox "$READS"
swap $A/inbox/inboxsql/conversations.go '	where not missed and not unseen
' '	where not missed and not unseen and false
'
run control-nothing-read 1 conversations TestOverlappingRepliesReadByIDInOppositeOrdersBothLand 8
swap $A/marks/conversations.go 'root.created_at, least($2::text::timestamptz, now()), missed.replies' 'root.created_at, nullif(least($2::text::timestamptz, now()), least($2::text::timestamptz, now())), missed.replies'
run control-not-dismissed 1 access TestADismissThatWaitedForAnotherDismissOfItsRowNamesNoDismissal 8
exit $bad
