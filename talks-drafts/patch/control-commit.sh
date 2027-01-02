# prints a commit on top of $1 in which a dismissal by the older build does not reach user_threads
set -eu
cd /legion/workspaces/cybermonklabs/legion/infra-10516.talks
F=packages/envoy/internal/dispatch/store/migrations/20270102062005_conversations_agree.up.sql
T=$(mktemp -d); export GIT_INDEX_FILE=$T/index
git read-tree "$1"
git show "$1:$F" | python3 -I -c '
import sys
s=sys.stdin.read()
a="""create trigger user_threads_of_conversation_dismissal
  after insert or update of dismissed_at or delete on public.user_agent_comment_thread_dismissed
  for each row execute function public.user_threads_of_conversation_dismissal();
"""
assert s.count(a)==1
sys.stdout.write(s.replace(a,""))' > $T/sql
B=$(git hash-object -w $T/sql)
git update-index --cacheinfo 100644,$B,$F
git commit-tree "$(git write-tree)" -p "$1" -m "control, never to merge: a dismissal by the older build does not reach user_threads

INFRA-10516"
rm -r $T
