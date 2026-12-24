#!/usr/bin/env bash
set -euo pipefail

# shellcheck source-path=SCRIPTDIR source=lib/pg-compression.sh
. "$(dirname "$0")/lib/pg-compression.sh"

container="dispatch-pg"
image="ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442"
run_flags=(-d --name "$container" --cpus 2 --memory 2g --shm-size 1g -e POSTGRES_PASSWORD=dispatch -e POSTGRES_DB=dispatch -p 127.0.0.1:55432:5432)
server_args=(-c shared_preload_libraries=pg_stat_statements,pg_textsearch -c pg_textsearch.compress_segments=off -c max_prepared_transactions=10)
database_url="postgres://postgres:dispatch@127.0.0.1:55432/dispatch?sslmode=disable"

refuse() {
  printf 'dev-postgres: %s\n' "$@" >&2
  exit 1
}

quote() {
  local words=() word
  for word in "$@"; do
    if [[ "$word" =~ ^[A-Za-z0-9_@%+=:,./-]+$ ]]; then
      words+=("$word")
    else
      words+=("'${word//\'/\'\\\'\'}'")
    fi
  done
  printf '%s' "${words[*]}"
}

if ! docker container inspect "$container" >/dev/null 2>&1; then
  docker run "${run_flags[@]}" "$image" "${server_args[@]}" >/dev/null
  printf '%s\n' "DATABASE_URL=$database_url"
  exit 0
fi

container_image_id="$(docker container inspect -f '{{.Image}}' "$container")"
pinned_image_id="$(docker image inspect -f '{{.Id}}' "$image" 2>/dev/null || true)"
running="$(docker container inspect -f '{{.State.Running}}' "$container")"
wait_ready=(docker exec "$container" pg_isready -h 127.0.0.1 -U postgres)
if [ "$container_image_id" != "$pinned_image_id" ]; then
  container_image="$(docker container inspect -f '{{.Config.Image}}' "$container")"
  reason="$container runs $container_image (image $container_image_id), not the pinned $image, which is pgvector on PostgreSQL 18 with pg_textsearch 1.5.1 preloaded."
else
  shm_size="$(docker container inspect -f '{{.HostConfig.ShmSize}}' "$container")"
  if [ "$shm_size" -lt 1073741824 ]; then
    reason="$container runs the pinned $image, but its /dev/shm is $shm_size bytes, not 1 GiB. Docker sets /dev/shm only when it creates a container, so $container must be created again."
  elif [ "$running" != "true" ] && ! pg_container_compression_off "$container"; then
    reason="$container was created without pg_textsearch.compress_segments=off, so starting it would enable compression. The server takes the setting from the arguments passed at container creation, so $container must be created again."
  else
    if [ "$running" != "true" ]; then
      docker start "$container" >/dev/null
      running=true
    fi
    for _ in $(seq 1 30); do
      if "${wait_ready[@]}" >/dev/null; then
        break
      fi
      sleep 1
    done
    preload="$(docker exec "$container" psql -h 127.0.0.1 -U postgres -Atc 'show shared_preload_libraries')"
    max_prepared="$(docker exec "$container" psql -h 127.0.0.1 -U postgres -Atc 'show max_prepared_transactions')"
    if ! [[ "$max_prepared" =~ ^[0-9]+$ ]] || [ "$max_prepared" -lt 10 ]; then
      reason="$container runs the pinned $image, but its server reports max_prepared_transactions as '$max_prepared'; at least 10 is required. The event horizon's tests prepare transactions. Where the container's arguments do not set it, the setting can be changed in place, keeping the container and its data: \`$(quote docker exec "$container" psql -h 127.0.0.1 -U postgres -c 'alter system set max_prepared_transactions = 10')\`, then \`$(quote docker restart "$container")\`. A setting the arguments passed at container creation outranks ALTER SYSTEM, so a container created with one must be created again."
    elif [[ "$preload" =~ (^|,)[[:space:]]*pg_stat_statements[[:space:]]*(,|$) \
       && "$preload" =~ (^|,)[[:space:]]*pg_textsearch[[:space:]]*(,|$) ]]; then
      compression="$(docker exec "$container" psql -h 127.0.0.1 -U postgres -Atc 'show pg_textsearch.compress_segments')"
      if [ "$compression" = off ]; then
        printf '%s\n' "DATABASE_URL=$database_url"
        exit 0
      fi
      reason="$container runs the pinned $image, but its server runs with pg_textsearch.compress_segments '$compression', not off, and pg_textsearch 1.5.1 cannot read a compressed posting block near a segment's end. The server takes the setting from the arguments passed at container creation, so $container must be created again."
    else
      reason="$container runs the pinned $image, but its server does not preload both pg_stat_statements and pg_textsearch (shared_preload_libraries is '$preload'). The priorities read's bound test needs pg_stat_statements, and Dispatch needs pg_textsearch. The server loads these libraries at startup from the arguments passed at container creation, so $container must be created again."
    fi
  fi
fi

backup="$container-$(printf '%s' "${container_image_id#sha256:}" | cut -c1-12)"
dump="${TMPDIR:-/tmp}/$backup.sql"
steps=()
if [ "$running" != "true" ]; then
  steps+=(
    "  $(quote docker start "$container")"
    "Repeat this until it reports accepting connections; a dump taken before then is refused and leaves an empty file:"
    "  $(quote "${wait_ready[@]}")"
  )
fi
list_databases=(docker exec "$container" psql -U postgres -Atc 'select datname from pg_database where not datistemplate and datallowconn and datconnlimit <> -2 order by 1')
count_dispatch=(docker exec "$container" psql -U postgres -d dispatch -Atc "select count(*), coalesce(sum((xpath('/row/c/text()', query_to_xml(format('select count(*) as c from %I.%I', schemaname, tablename), false, true, '')))[1]::text::bigint), 0) from pg_tables where schemaname = 'public'")
# The restore loads every table's rows before it makes the triggers, so no row it loads leaves the
# mark Dispatch's background backlink count keeps each issue's count by. So once the counts above
# match, every issue of each restored database is marked for counting again
# (issue_backlink_mark_every_issue): the first psql writes, for each database the listing names, a
# \connect to it and that call, and the second runs them, stopping at the first that fails. The
# pipeline has pipefail in its own subshell, so a failed listing cannot pass as a successful empty
# input to the second psql. In a database whose migrations have not made the function the call
# does nothing. It comes after the count, which its mark would move by a row.
mark_every_issue="do \$\$ begin if to_regprocedure('public.issue_backlink_mark_every_issue(text)') is not null then perform public.issue_backlink_mark_every_issue('restore'); end if; end \$\$"
sql_quote="'"
mark_each_database=(docker exec "$container" psql -U postgres -Atc "select format('\\connect %I', datname) || chr(10) || '${mark_every_issue//$sql_quote/$sql_quote$sql_quote};' from pg_database where not datistemplate order by 1")
run_marks=(docker exec -i "$container" psql -U postgres -q --set=ON_ERROR_STOP=1)
steps+=(
  "Keep the output of this: the databases the old container holds that the dump carries, every one of which the new container must list after the restore. It leaves out each database that refuses connections or that a cut-off drop left invalid, which pg_dumpall does not dump: the templates the Go tests keep are such databases, and the next test run makes them again."
  "  $(quote "${list_databases[@]}")"
  "Keep the output of this too: the number of tables in the old container's dispatch database and the rows they hold. It counts the dispatch database alone; the check after the dump covers every database. Stop anything that writes to this container (a Dispatch server, a test run) before these counts and the dump, or the counts after the restore cannot match them."
  "  $(quote "${count_dispatch[@]}")"
  "Then dump them:"
  "  $(quote docker exec "$container" pg_dumpall -U postgres --clean --if-exists) > $(quote "$dump")"
  "This prints 1 when pg_dumpall finished every database; if it prints 0 (a failed, cut or empty dump), stop here: the old container is still running and untouched."
  "  $(quote grep -c -x -- '-- PostgreSQL database cluster dump complete' "$dump")"
  "Then move the old container aside:"
  "  $(quote docker stop "$container")"
  "  $(quote docker rename "$container" "$backup")"
  "  $(quote docker run "${run_flags[@]}" "$image" "${server_args[@]}")"
  "Repeat this until it reports accepting connections. It asks over TCP because the new container's first-start setup server listens only on its socket, and stops before the server that keeps running starts:"
  "  $(quote "${wait_ready[@]}")"
  "Then restore the dump. psql reports two errors, which are expected: role \"postgres\" already exists, and current user cannot be dropped."
  "  $(quote docker exec -i "$container" psql -h 127.0.0.1 -U postgres -q -f -) < $(quote "$dump")"
  "This lists the new container's databases. It must list every database the old container's listing printed; if one is missing, the dump is incomplete, so stop here and keep the old container and the dump:"
  "  $(quote "${list_databases[@]}")"
  "This counts the tables in the new container's dispatch database and the rows they hold, the dispatch database alone. It must print the same two numbers as the old container did; if either differs (a dump that failed or stopped partway, or a write to the old container's dispatch database after its count), stop here and keep the old container and the dump:"
  "  $(quote "${count_dispatch[@]}")"
  "Then mark every issue's backlink count in each restored database for counting again: the restore wrote every table's rows before it made the triggers, so no row it wrote left the mark Dispatch counts each issue's backlinks again by. In a database Dispatch's migrations have not reached it does nothing:"
  "  (set -o pipefail && $(quote "${mark_each_database[@]}") | $(quote "${run_marks[@]}"))"
  "These print 1 and 18xxxx once the new container serves the restored data:"
  "  $(quote docker exec "$container" psql -U postgres -Atc "select 1 from pg_available_extensions where name = 'vector'")"
  "  $(quote docker exec "$container" psql -U postgres -Atc 'show server_version_num')"
  "Once the checks match, the dump can go:"
  "  $(quote rm "$dump")"
)
refuse "$reason" \
  "To move every database in it to a new $container on the pinned image, from any image or PostgreSQL major and with no volume needed, run these in order; the old container stays, stopped, as $backup:" \
  "${steps[@]}" \
  "The old one can come back: once it is renamed, \`$(quote docker rm -f -v "$container")\` removes the new one, with its anonymous data volume, if you created it, then \`$(quote docker rename "$backup" "$container")\` and \`$(quote docker start "$container")\` put the old one back." \
  "The old container stays, stopped, as $backup; once Dispatch works on the new container, \`$(quote docker rm -v "$backup")\` deletes it and its data."
