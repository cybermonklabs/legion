# marks-timing-v4.sh: times of the reads of the Inbox, the threads and the marks at four servers on one database server, each read at all four
# in turn in an order that changes each time: base and again (the same build of --second-ref), head (--ref), and fix (--ref with the
# agent_states.go of FIX, base64). What again differs from base is the noise. A ROW line gives the median ms of each and the median of the
# differences from base in the same round.
set -uo pipefail; LARGE=${LARGE:-}; SIDES=${SIDES:-base head}; A=/work/art; T=/work/tmp/long; mkdir -p $A $T; HR=$PWD; BR=$RT_SECOND_ROOT; P=packages/envoy/internal/dispatch/api/tests/conversations
echo "HEAD $(git rev-parse HEAD) BASE $(git -C "$BR" rev-parse HEAD)"; lscpu | grep 'Model name'
cat > $T/zz.go <<'ZZEOF'
//go:build testhooks

package conversations_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestZZTwoHeads times the reads of the Inbox and of the threads on one seed, then has Postgres log each plan that it executes.
// ZZ_ADMIN is a superuser's URL of a server of the tester's own that loads auto_explain.
func TestZZLongLists(t *testing.T) {
	text, err := os.ReadFile(os.Getenv("ZZ_SEED"))
	if err != nil {
		t.Skip("no seed")
	}
	admin, err := pgx.Connect(t.Context(), os.Getenv("ZZ_ADMIN"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	tell := func(sql string) {
		if _, err := admin.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	for _, key := range []string{"LGA", "LGP"} {
		if r := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": "Load " + key}, "person-private-owner"); r.Code != http.StatusCreated {
			t.Fatalf("project: %d %s", r.Code, r.Body.String())
		}
	}
	for n := range 1500 {
		if r := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "LGA", "title": fmt.Sprintf("Load issue %d", n), "force": true}, "person-private-owner"); r.Code != http.StatusCreated {
			t.Fatalf("issue: %d %s", r.Code, r.Body.String())
		}
	}
	apitest.SeedExec(t, rig.Database, "private", `update projects set visibility = 'private', owner = 'person-private-owner' where key = 'LGP'`)
	conn, err := rig.Database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Conn().PgConn().Exec(t.Context(), string(text)).ReadAll(); err != nil {
		t.Fatalf("seed: %v", err)
	}
	more := `
create temp table issue_conv as
  select gen_random_uuid() as id, who.login, n, i.key, now() - interval '30 days' + n * interval '20 minutes' as at
  from (select 'person-load-reader-' || lpad(r::text, 2, '0') as login, case when r = 0 then 400 else 100 end as threads, r from generate_series(0, 12) r) who
  cross join lateral generate_series(0, who.threads - 1) n
  join lateral (select key from issues where project_key = 'LGA' and number = 1 + (n * 3 + who.r * 37) % 1500) i on true;
insert into comments (id, issue_key, author, body, created_at)
  select id, key, jsonb_build_object('kind', 'user', 'id', login), 'Thread ' || n || ' on the issue: ' || repeat('what is left to do here? ', 1 + n % 5), at from issue_conv order by at, login;
insert into comments (issue_key, reply_to, author, body, created_at)
  select key, id, jsonb_build_object('kind', 'session', 'id', 'load-agent-' || (n + k) % 412), 'Answer ' || k || ' on the issue: ' || repeat('The rest is in the part below. ', 1 + (n + k) % 6), at + k * interval '1 minute'
  from issue_conv cross join lateral generate_series(1, 1 + n % 3) k order by at, login, k;
update user_threads t set dismissed_at = c.at + interval '1 hour' from issue_conv c where t.thread_id = c.id and t.login = c.login and c.n % 4 = 0;
insert into comments (id, direct_session_id, author, body, created_at) values
  ('00000000-0000-4000-8000-0000000000a1', 'load-agent-1', '{"kind": "user", "id": "person-one-conversation"}', 'The one question?', now() - interval '2 days'),
  ('00000000-0000-4000-8000-0000000000a2', 'load-agent-2', '{"kind": "user", "id": "person-one-conversation"}', 'The one that is dismissed?', now() - interval '2 days');
insert into comments (direct_session_id, reply_to, answers, author, body, created_at)
  select direct_session_id, id, id, jsonb_build_object('kind', 'session', 'id', direct_session_id), 'The one answer.', now() - interval '1 day' from comments where id in ('00000000-0000-4000-8000-0000000000a1', '00000000-0000-4000-8000-0000000000a2');
insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('person-one-conversation', '00000000-0000-4000-8000-0000000000a2', now());
insert into comments (id, direct_session_id, author, body, created_at) values
  ('00000000-0000-4000-8000-0000000000b1', 'load-agent-1', '{"kind": "user", "id": "person-long-conversation"}', 'The long one that is open?', now() - interval '20 days'),
  ('00000000-0000-4000-8000-0000000000b2', 'load-agent-2', '{"kind": "user", "id": "person-long-conversation"}', 'The long one that is dismissed?', now() - interval '20 days');
insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('person-long-conversation', '00000000-0000-4000-8000-0000000000b2', now() - interval '19 days');
insert into comments (id, direct_session_id, author, body, created_at) values
  ('00000000-0000-4000-8000-0000000000c1', 'load-agent-1', '{"kind": "user", "id": "person-long-seen"}', 'The long one that is open?', now() - interval '20 days'),
  ('00000000-0000-4000-8000-0000000000c2', 'load-agent-2', '{"kind": "user", "id": "person-long-seen"}', 'The long one that is dismissed?', now() - interval '20 days');
insert into comments (direct_session_id, reply_to, answers, author, body, created_at)
  select c.direct_session_id, c.id, c.id, jsonb_build_object('kind', 'session', 'id', c.direct_session_id), 'Long answer ' || k, now() - interval '18 days' + k * interval '1 minute' from comments c cross join generate_series(1, 2000) k where c.id in ('00000000-0000-4000-8000-0000000000c1', '00000000-0000-4000-8000-0000000000c2');
insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ('person-long-seen', '00000000-0000-4000-8000-0000000000c2', now() - interval '1 hour');
insert into comments (direct_session_id, reply_to, answers, author, body, created_at)
  select c.direct_session_id, c.id, c.id, jsonb_build_object('kind', 'session', 'id', 'load-hidden-' || k % 5), 'Long answer ' || k, now() - interval '18 days' + k * interval '1 minute' from comments c cross join generate_series(1, 2000) k where c.id in ('00000000-0000-4000-8000-0000000000b1', '00000000-0000-4000-8000-0000000000b2');
insert into comments (issue_key, author, body, created_at)
  select i.key, '{"kind": "user", "id": "person-private-owner"}', 'Note ' || k || ' on the issue.', now() - interval '60 days' + i.number * interval '1 minute' + k * interval '1 second' from issues i cross join generate_series(1, 10) k where i.project_key = 'LGA';`
	if _, err := conn.Conn().PgConn().Exec(t.Context(), more).ReadAll(); err != nil {
		t.Fatalf("threads on issues: %v", err)
	}
	database := conn.Conn().Config().Database
	conn.Release()
	config := admin.Config().Copy()
	config.Database = database
	own, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close(context.Background())
	for _, sql := range []string{
		`set session_replication_role = replica`,
		`update issues set labels = array['legion', 'load-' || (number % 7)] where number % 3 <> 0`,
		`set session_replication_role = origin`,
		`vacuum analyze`,
	} {
		if _, err := own.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var counts string
	if err := own.QueryRow(t.Context(), `select json_build_object('issues', (select count(*) from issues), 'labelled', (select count(*) from issues where cardinality(labels) > 0), 'comments', (select count(*) from comments),
		'user_threads', (select count(*) from user_threads), 'of them dismissed', (select count(*) from user_threads where dismissed_at is not null), 'dismissals', (select count(*) from user_agent_comment_thread_dismissed),
		'with a list', (select count(*) from information_schema.columns where table_name = 'user_agent_comment_thread_dismissed' and column_name = 'uncovered'), 'indexes of user_threads and comments', (select count(*) from pg_indexes where schemaname = 'public' and tablename in ('user_threads', 'comments')))::text`).Scan(&counts); err != nil {
		t.Fatal(err)
	}
	t.Logf("DATA %s", counts)
	read := func(person, path string) (time.Duration, int, int) {
		at := time.Now()
		r := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
		took := time.Since(at)
		if r.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %.300s", person, path, r.Code, r.Body.String())
		}
		var body struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(r.Body.Bytes(), &body)
		return took, len(body.Items), r.Body.Len()
	}
	tell(`alter system set autovacuum = off`)
	tell(`select pg_reload_conf()`)
	listener, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("ZZ_SERVE"))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("READY")
	reader, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	for asked := bufio.NewScanner(reader); asked.Scan(); {
		person, path, _ := strings.Cut(asked.Text(), " ")
		took, items, size := read(person, path)
		fmt.Fprintf(reader, "%d %d %d\n", took.Microseconds(), items, size)
	}
}
ZZEOF
cat > $T/agents.sql <<'ZZEOF'
-- People with conversations in the sizes of production on 2 January 2027: 1,230, 765 and 665 conversations, of which 415, 317 and 415 hold an answer.
set statement_timeout = 0;
insert into session_projects_filled select where not exists (select from session_projects_filled);
insert into agent_sessions (id, person, target_project_keys) select 'load-agent-' || n, 'person-seed', '{LGA}' from generate_series(0, 411) n on conflict do nothing;
insert into session_projects (session_id, project_key) select 'load-agent-' || n, 'LGA' from generate_series(0, 411) n on conflict do nothing;
insert into agent_sessions (id, person, target_project_keys) select 'load-hidden-' || n, 'person-private-owner', '{LGP}' from generate_series(0, 4) n on conflict do nothing;
insert into session_projects (session_id, project_key) select 'load-hidden-' || n, 'LGP' from generate_series(0, 4) n on conflict do nothing;
insert into people (email, member_kind) values ('person-many-conversations', 'full'), ('person-only-hidden', 'full'), ('person-7500-mixed', 'full'), ('person-7500-unreadable', 'full') on conflict do nothing;
create temp table conv as
  select gen_random_uuid() as id, size.login, n, n < size.answered as answered, 'load-agent-' || (n % size.agents) as session, now() - interval '40 days' + n * case when size.conversations > 2000 then interval '6 minutes' else interval '20 minutes' end as at,
         case when n >= size.answered then 'none' when size.login in ('person-only-hidden', 'person-7500-unreadable') then 'hidden' when size.login in ('person-many-conversations', 'person-7500-mixed') then case when n % 4 = 3 then 'hidden' else 'back' end
              when n % 8 < 4 then 'dismissed' when n % 8 < 6 then 'hidden' when n % 8 = 6 then 'back' else 'open' end as kind,
         case when size.login in ('person-many-conversations', 'person-only-hidden', 'person-7500-mixed', 'person-7500-unreadable') then 10 else 3 end as later
  from (select 'person-load-reader-' || lpad(r::text, 2, '0') as login, (array[1230, 765, 665])[r + 1] as conversations, (array[415, 317, 415])[r + 1] as answered, (array[412, 69, 89])[r + 1] as agents from generate_series(0, 2) r
        union all select 'person-load-reader-' || lpad(r::text, 2, '0'), 127, 40, 20 from generate_series(3, 12) r
        union all select unnest(array['person-many-conversations', 'person-only-hidden']), 1230, 415, 412 /*LARGE*/) size
  cross join lateral generate_series(0, size.conversations - 1) n;
insert into comments (id, direct_session_id, author, body, created_at)
  select id, session, jsonb_build_object('kind', 'user', 'id', login), 'Question ' || n || ': which port does the service of part ' || n || ' listen on, where is that set, and who changed it last? ' || repeat('Please look at the service itself. ', n % 5), at from conv order by at;
insert into comments (direct_session_id, reply_to, answers, author, body, created_at)
  select session, id, id, jsonb_build_object('kind', 'session', 'id', session), 'Answer ' || k || ': ' || repeat('The port is set in the file of the service, and the last change came with its release. ', 1 + (n + k) % 6), at + k * interval '1 minute'
  from conv cross join lateral generate_series(1, 1 + n % 4) k where answered order by at, k;
insert into user_agent_reply_read (login, session_id, reply_id)
  select conv.login, conv.session, answer.id from conv join comments answer on answer.reply_to = conv.id where conv.kind in ('dismissed', 'hidden', 'back') on conflict do nothing;
insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) select login, id, at + interval '10 minutes' from conv where kind in ('dismissed', 'hidden', 'back');
insert into comments (direct_session_id, reply_to, answers, author, body, created_at)
  select session, id, id, jsonb_build_object('kind', 'session', 'id', case when kind = 'hidden' then 'load-hidden-' || k % 5 else 'load-agent-' || (n + k) % 412 end), 'Later answer ' || k || '. ' || repeat('The port moved with the release of this week. ', 1 + k % 4), at + interval '1 day' + k * interval '1 minute'
  from conv cross join lateral generate_series(1, later) k where kind in ('hidden', 'back') order by at, k;
select login, kind, count(*) from conv group by 1, 2 order by 1, 2;
analyze comments; analyze user_threads; analyze user_agent_comment_thread_dismissed; analyze user_agent_reply_read; analyze session_projects; analyze agent_sessions;
ZZEOF
cp $T/zz.go $HR/$P/zz_long_test.go; cp $T/zz.go $BR/$P/zz_long_test.go
printf '%s' "$FIX" | base64 -d > $T/agent_states.go; I=packages/envoy/internal/dispatch/api/inbox/agent_states.go
printf '{"Replace":{"%s":"%s"}}' "$HR/$I" "$T/agent_states.go" > $T/overlay.json
build() { (cd $2/packages/envoy && go test -c -tags testhooks ${3:-} -o $T/$1.test ./internal/dispatch/api/tests/conversations) 2>&1 | grep -v 'go: downloading'; [ -x $T/$1.test ] || { echo "no $1"; exit 9; }; }
build head $HR; build fix $HR "-overlay $T/overlay.json"; build base $BR; cp $T/base.test $T/again.test; cmp -s $T/head.test $T/fix.test && { echo "the repair is not in the build"; exit 9; }; echo "BUILT $(date -u +%TZ)"
export ZZ_ADMIN="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:?no database}}" ZZ_SEED=$T/agents.sql ZZ_LARGE=$LARGE
[ -z "$LARGE" ] || sed -i "s#/\*LARGE\*/#union all select unnest(array['person-7500-mixed', 'person-7500-unreadable']), 7500, 7500, 412#" $ZZ_SEED
port=7101; for x in base again head fix; do d=$HR; case $x in base|again) d=$BR;; esac
  (cd $d/$P && ZZ_SERVE=$port exec $T/$x.test -test.v -test.timeout 100m -test.count=1 -test.run '^TestZZLongLists$') > $A/$x.log 2>&1 &
  port=$((port+1)); done
cat > $T/drive.py <<'PY'
import random,socket,sys,time,statistics as st
A=sys.argv[1]; rounds=int(sys.argv[2]); sides=['base','again','head','fix']; random.seed(11)
start=time.time()
while True:
    logs={x:open(f'{A}/{x}.log',errors='replace').read() for x in sides}
    if all('READY' in l for l in logs.values()): break
    dead=[x for x in sides if '--- FAIL' in logs[x] or '\nFAIL' in logs[x]]
    if dead or time.time()-start>3600: print('NOT READY',dead,logs[(dead or sides)[0]][-1500:],flush=True); sys.exit(1)
    time.sleep(5)
for x in sides: print(x,[l.strip()[:260] for l in logs[x].split('\n') if 'DATA {' in l],flush=True)
time.sleep(20)
con={}
for n,x in enumerate(sides):
    s=socket.create_connection(('127.0.0.1',7101+n)); con[x]=s.makefile('rw')
def read(x,person,path):
    f=con[x]; f.write(f'{person} {path}\n'); f.flush(); us,items,size=f.readline().split(); return int(us)/1000,int(items),int(size)
M='/api/v2/me/'
paths=['inbox','inbox?shape=counts','threads?kind=agent&state=inbox&limit=50','threads?kind=agent&state=dismissed&limit=50','marks?kind=message&limit=50','marks?kind=agent&limit=50','marks?limit=50','marks?kind=thread&limit=50']
todo=[(p,q) for p in ('person-one-conversation','person-long-conversation','person-long-seen','person-load-reader-00','person-load-reader-05','person-many-conversations') for q in paths]
todo+=[(p,q) for p in ('person-7500-mixed','person-7500-unreadable') for q in paths[3:6]+paths[7:]]
for person,q in todo:
    for x in sides:
        for _ in range(2): read(x,person,M+q)
    took={x:[] for x in sides}; items={}
    for _ in range(rounds):
        order=sides[:]; random.shuffle(order)
        for x in order:
            ms,n,size=read(x,person,M+q); took[x].append(ms); items[x]=n
    med={x:st.median(took[x]) for x in sides}
    pair=lambda x:st.median(b-a for a,b in zip(took['base'],took[x]))
    print('ROW',person,q,' '.join(f'{med[x]:.2f}' for x in sides),'|',' '.join(f'{pair(x):+.2f}' for x in sides[1:]),'|',' '.join(str(items[x]) for x in sides),flush=True)
print('DRIVEN',flush=True)
PY
python3 -I $T/drive.py $A ${ROUNDS:-15}; r=$?; echo "DRIVE exit $r $(date -u +%TZ)"; grep -aE '^--- |^panic|_test.go:[0-9]+:' $A/*.log | grep -v 'DATA\|cloned from' | cut -c1-300 | head -20; kill $(jobs -p) 2>/dev/null; exit $r
