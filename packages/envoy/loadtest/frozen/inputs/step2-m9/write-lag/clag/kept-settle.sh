# kept-settle.sh: the wait for a settled ask kept count (cybermonklabs/legion#10660), which a
# harness runs against each server's database before its first timed or compared request where the
# server booted over a seeded or copied database.
#
# kept_settle <server> <bound seconds> <psql connection arguments...>: reads KEPT_SETTLE_SQL every
# 2 s until it reads settled=t, and prints one KEPT-SETTLED line with that reading and the seconds
# it waited; every 60 s it prints a KEPT-SETTLE line with the reading so far; past the bound it
# prints KEPT-SETTLE-TIMEOUT with the last reading and returns 1, and a reading psql cannot make
# returns 2. The caller fails its run on either. Lines start with ${P:-KEPT}-.

# Every ask has its row, keyed as the worker keys it (refs/kept_counts_worker.go at b57518e8: the
# fill's list and its upsert, target_kind 'ask' and the ask's id as text), and no mark or pending
# row is left. psql's \if keeps a schema without #10660's tables from parsing the read: such a
# database owes the worker nothing.
KEPT_SETTLE_SQL=$(cat << 'KEPT_SETTLE_SQL_TEXT'
select (pg_catalog.to_regclass('public.backlink_counts') is not null) as kept_present \gset
\if :kept_present
select 'kept=present asks=' || s.asks || ' rows=' || s.rows_ || ' missing=' || s.missing || ' marks=' || s.marks
  || ' pending=' || s.pending || ' definitions=' || s.definitions || ' storages=' || s.storages || ' epoch=' || s.epoch
  || ' newest_count_age_s=' || coalesce(s.newest_age::text, 'none')
  || ' settled=' || case when s.missing = 0 and s.marks = 0 and s.pending = 0 then 't' else 'f' end
from (
  select
    (select count(*) from public.asks) as asks,
    (select count(*) from public.backlink_counts where target_kind = 'ask') as rows_,
    (select count(*) from public.asks a
      where not exists (select from public.backlink_counts c where c.target_kind = 'ask' and c.target_id = a.id::text)) as missing,
    (select count(*) from public.backlink_marks) as marks,
    (select count(*) from public.backlink_pending) as pending,
    (select count(distinct definition) from public.backlink_counts) as definitions,
    (select count(distinct storage) from public.backlink_counts) as storages,
    (select epoch from public.backlink_count_epochs) as epoch,
    (select round(extract(epoch from now() - max(counted_at)))::bigint from public.backlink_counts) as newest_age
) s;
\else
select 'kept=absent settled=t';
\endif
KEPT_SETTLE_SQL_TEXT
)

kept_settle_read() {
  psql -X -q -tA -v ON_ERROR_STOP=1 "$@" <<< "$KEPT_SETTLE_SQL" 2>&1
}

kept_settle() {
  local server=$1 bound=$2 started=$SECONDS shown=$SECONDS line
  shift 2
  while :; do
    if ! line=$(kept_settle_read "$@"); then
      echo "${P:-KEPT}-KEPT-SETTLE-FAILED server=$server the reading failed: $(paste -sd' ' <<< "$line")"
      return 2
    fi
    if [[ $line == *' settled=t' ]]; then
      echo "${P:-KEPT}-KEPT-SETTLED server=$server waited_s=$((SECONDS - started)) bound_s=$bound $line"
      return 0
    fi
    if [ $((SECONDS - started)) -ge "$bound" ]; then
      echo "${P:-KEPT}-KEPT-SETTLE-TIMEOUT server=$server waited_s=$((SECONDS - started)) bound_s=$bound $line"
      return 1
    fi
    if [ $((SECONDS - shown)) -ge 60 ]; then
      echo "${P:-KEPT}-KEPT-SETTLE server=$server waited_s=$((SECONDS - started)) bound_s=$bound $line"
      shown=$SECONDS
    fi
    sleep 2
  done
}
