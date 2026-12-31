#!/usr/bin/env bash
# restore-small.sh: three proofs before the restore of the full-size save, in a small Job with its own small server beside it. SAVED and STANDS name the save, IMAGE_REPO the image's repository, RT_STORE the store that holds it
# 1. The save can be reached: what it is, its list, its first part against the sha256. 2. A small server with a word index is saved and comes back through the image, and its words are ranked as before. 3. The full server's own settings are taken by that server, and one that does not exist is not.
set -uo pipefail; L=$(cd "$(dirname "$0")" && pwd); W=${SMALL:-/work/tmp/small}; mkdir -p $W/s $W/real $W/out $W/state; PATH=$PATH:/usr/lib/postgresql/18/bin; bad=0; no() { echo "PROVES NOTHING: $*"; exit 1; }
. $L/apart.sh; apart || exit 1
REAL=${RT_STORE:?no store}; : ${SAVED:?no saved copy named} ${STANDS:?no commit named}
for x in about.txt state.tgz parts.txt part.0000; do t=$(date +%s%N); "$REAL" get $SAVED/$x $W/real/$x >&2 || no "$SAVED/$x is not in the store"; t=$(( ($(date +%s%N) - t) / 1000000 )); echo "NAMED STORE $x $(stat -c %s $W/real/$x) bytes in $t ms"; done
[ "$(awk '$1 == "KEPT" {print $2}' $W/real/about.txt)" = $STANDS ] || no "$SAVED does not stand at $STANDS"
[ "$(sha256sum < $W/real/part.0000 | cut -c1-64)" = "$(awk '$1 == "part.0000" {print $2}' $W/real/parts.txt)" ] || no 'the first part is not what was saved'; echo "NAMED STORE the first part is the saved one; the list says: $(tail -1 $W/real/parts.txt); state: $(tar tzf $W/real/state.tgz | wc -l) files"; rm -f $W/real/part.0000
. <(grep -E '^(q|dsn)\(\)' $L/cycle.sh); down() { :; }; say() { sed "s/^/NAMED $1 /" | cut -c1-300; }
cat > $W/store <<S
#!/usr/bin/env bash
case \$1 in put) mkdir -p "\$(dirname "$W/s/\$3")"; cp "\$2" "$W/s/\$3";; get) cp "$W/s/\$2" "\$3";; esac
S
chmod +x $W/store
words() { q z_kept_Rt -c "select md5(string_agg(id || ' ' || score, ',' order by n)) || ' ' || count(*) || ' hits, best ' || min(score) from (select row_number() over () n, id, score from (select id, round((body <@> to_bm25query('$1', 'small_words'))::numeric, 4) score from search_text_versions order by body <@> to_bm25query('$1', 'small_words'), id limit 200) r where score < 0) s"; }
for d in z_kept_Rt z_base_Rt; do q postgres -c "create database \"$d\"" > /dev/null && q $d -c 'create extension if not exists pg_textsearch' -c "create table search_text_versions as select g as id, 'w' || g % 7 || ' w' || g % 101 || ' ' || repeat('w' || g % 13 || ' ', g % 5) as body from generate_series(1, ${ROWS:-60000}) g" \
  -c "create index small_words on search_text_versions using bm25 (body) with (text_config = 'simple')" -c 'create table schema_migrations as select 1 as v' -c 'create table embeddings as select 1 as v' -c 'create table events as select 1 as v' -c 'vacuum (analyze)' > /dev/null || no "the small database $d"; done
one=$(words 'w3 w55') && two=$(words w11) && [ -n "$one" ] && [ "$one" != "$two" ] || no "the small server ranks no words: $one | $two"; echo "NAMED WORDS before: $one | $two"
tar tzf $W/real/state.tgz | ( . $L/restore.sh; marks $L Rt ) || bad=1
N=Rt S=$W/state O=$W/out RP=$W/out/replay.json SAVING=$W/saving PART=20M SAVEFILE=$W/file; ROOM=2147483648; export PART SAVEFILE ROOM; echo '[]' > $RP; echo $STANDS > $S/pair; echo "stands $STANDS" > $W/file; export RT_STORE=$W/store; . $L/restore.sh
trysave small | grep -aE 'SAVED saved-small after|NOT SAVED|REFUSED' | tee $W/saved.txt; grep -q 'SAVED saved-small after' $W/saved.txt && ! grep -qE 'NOT SAVED|REFUSED' $W/saved.txt || no 'the small server was not saved'
OWN=$DISPATCH_TEST_DATABASE_URL; export STATE_ROOT=$W/root RESTORED=$W/back; mkdir -p $STATE_ROOT; restored saved-small $STANDS || { tail -5 $W/back/server.log 2>/dev/null; no 'the small server does not come back'; }; [ ! -e $W/back/VOID ] || { echo 'NAMED SMALL: the restored server differs in more than its log'; bad=1; }
[ "$DISPATCH_TEST_DATABASE_URL" != "$OWN" ] || no 'the address is still that of the Job'"'"'s own server'; echo "NAMED WORDS asked at ${DISPATCH_TEST_DATABASE_URL##*@}: $(q postgres -c 'select version()' | cut -c1-60)"
[ "$(words 'w3 w55')" = "$one" ] && [ "$(words w11)" = "$two" ] && echo 'NAMED WORDS THE SAME after the restore' || { echo "NAMED WORDS DIFFER after the restore: $(words 'w3 w55') | $(words w11)"; bad=1; }
a=(); while IFS= read -r x; do a+=(-c "$x"); done < <(args $W/real/about.txt); echo "NAMED SETTINGS of the full server: ${#a[@]} words"; ROOM=0 fits $W/real/about.txt <(echo "whole 0 0") $W | sed "s/^PROVES NOTHING/NAMED FULL, not here/" | grep -v "FULL, not here: memory"
v=$(img /usr/lib/postgresql/18/bin/postgres -D $RESTORED/data "${a[@]}" -C shared_buffers 2> $W/set.err) && [ "$v" = "$(sed -n 's/^SETTING shared_buffers=//p' $W/real/about.txt)" ] && echo "NAMED SETTINGS are taken, shared_buffers $v" || { echo "NAMED SETTINGS ARE NOT TAKEN: $v $(head -2 $W/set.err | cut -c1-300)"; bad=1; }
img /usr/lib/postgresql/18/bin/postgres -D $RESTORED/data "${a[@]}" -c no_such_setting=1 -C shared_buffers > /dev/null 2>&1 && { echo 'PROVES NOTHING: a setting that does not exist is taken too'; bad=1; } || echo 'NAMED SETTINGS control: one that does not exist is refused'
unrestored; p=${RESTORE_PORT:-5544}; img /usr/lib/postgresql/18/bin/postgres -D $RESTORED/data -p $p -c listen_addresses=127.0.0.1 -c unix_socket_directories=$RESTORED "${a[@]}" -c shared_buffers=16384 -c huge_pages=off > $W/real.log 2>&1 & for _ in $(seq 60); do pg_isready -q -h 127.0.0.1 -p $p -d postgres && break; sleep 1; done
less='^SETTING (port|listen_addresses|unix_socket_[a-z]+|shared_buffers|huge_pages|shared_memory_size[a-z_]*|huge_pages_status|num_os_semaphores)='  # the first ones are set otherwise here on purpose or follow from the memory
q postgres -c "select 'SETTING ' || name || '=' || setting from pg_settings where source in ('command line', 'configuration file', 'override') and name !~ '(file|directory|path)' order by name" 2> $W/real.err | grep -vE "$less" | sort > $W/set.now; grep '^SETTING ' $W/real/about.txt | grep -vE "$less" | sort > $W/set.saved
[ $(wc -l < $W/set.now) -ge 10 ] && diff $W/set.saved $W/set.now > $W/set.diff && echo "NAMED SETTINGS THE SAME as the real save's, compared one by one: $(wc -l < $W/set.now)" || { echo "NAMED SETTINGS DIFFER from the real save's:"; head -12 $W/set.diff $W/real.err | cut -c1-200; tail -3 $W/real.log | cut -c1-300; bad=1; }
unrestored; echo "NAMED SMALL RESTORE $([ $bad = 0 ] && echo PASS || echo FAIL)"; exit $bad
