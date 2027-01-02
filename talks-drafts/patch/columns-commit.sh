# prints a commit on top of $1 whose triggers of dismissals also run for a key column
set -eu
cd /legion/scratch/tmp/join
F=packages/envoy/internal/dispatch/store/migrations/20270102112005_conversations_agree.up.sql
T=$(mktemp -d); export GIT_INDEX_FILE=$T/index
git read-tree "$1"
git show "$1:$F" | python3 -I -c '
import sys
s=sys.stdin.read()
for a, b in (("after insert or update of dismissed_at, uncovered or delete on public.user_agent_comment_thread_dismissed", "after insert or update or delete on public.user_agent_comment_thread_dismissed"),
    ("after insert or update of dismissed_at, uncovered on public.user_threads", "after insert or update on public.user_threads")):
    assert s.count(a)==1
    s=s.replace(a,b)
sys.stdout.write(s)' > $T/sql
B=$(git hash-object -w $T/sql)
git update-index --cacheinfo 100644,$B,$F
git commit-tree "$(git write-tree)" -p "$1" -m "control, never to merge: the triggers of dismissals run for a key column too

INFRA-10516"
rm -r $T
