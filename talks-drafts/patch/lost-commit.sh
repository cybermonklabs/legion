# prints a commit on top of $1 in which the database drops each dismissal of bela, so both builds lose it
set -eu
cd /legion/scratch/tmp/join
F=packages/envoy/internal/dispatch/store/migrations/20270102112005_conversations_agree.up.sql
T=$(mktemp -d); export GIT_INDEX_FILE=$T/index
git read-tree "$1"
{ git show "$1:$F"; cat <<'SQL'

create function public.control_loses_dismissals() returns trigger language plpgsql as $$
begin
  if tg_table_name = 'user_agent_comment_thread_dismissed' then
    return null;
  end if;
  new.dismissed_at := null;
  return new;
end;
$$;
create trigger a_control_loses_dismissals before insert or update on public.user_agent_comment_thread_dismissed
  for each row when (new.login = 'bela') execute function public.control_loses_dismissals();
create trigger a_control_loses_dismissals before insert or update on public.user_threads
  for each row when (new.login = 'bela') execute function public.control_loses_dismissals();
SQL
} > $T/sql
B=$(git hash-object -w $T/sql)
git update-index --cacheinfo 100644,$B,$F
git commit-tree "$(git write-tree)" -p "$1" -m "control, never to merge: the database drops each dismissal of one person

INFRA-10516"
rm -r $T
