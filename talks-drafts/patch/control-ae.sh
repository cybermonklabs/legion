# control-ae.sh <base>: a commit on <base> without the repairs of A and E
set -e
cd /legion/scratch/tmp/join
B=$1; W=$(mktemp -d -p /legion/scratch/tmp/talks); export GIT_INDEX_FILE=$W/index
D=packages/envoy/internal/dispatch
git read-tree "$B"
python3 -I - "$B" "$W" "$D" <<'PY'
import subprocess,sys
B,W,D=sys.argv[1:]
def edit(path,a,b):
    s=subprocess.run(['git','show',f'{B}:{D}/{path}'],capture_output=True,text=True,check=True).stdout
    assert s.count(a)==1,(path,a); s=s.replace(a,b)
    f=W+'/f'; open(f,'w').write(s)
    h=subprocess.run(['git','hash-object','-w',f],capture_output=True,text=True,check=True).stdout.strip()
    subprocess.run(['git','update-index','--cacheinfo',f'100644,{h},{D}/{path}'],check=True)
edit('store/migrations/20270102112005_conversations_agree.up.sql',"""  on conflict (login, reply_id) do update set session_id = excluded.session_id
    where listed.session_id <> excluded.session_id;""","  on conflict (login, reply_id) do nothing;")
edit('inbox/inboxsql/conversations.go',"return `(` + dismissal + ` is null or ` + ReplyLeftOut(reply) + `)","return `(` + dismissal + ` is null or true)")
edit('api/inbox/agent_states.go',"""(held.read_through >= reply.created_at
				or held.dismissed_at is not null and not ` + inboxsql.ReplyLeftOut("reply") + `) offset 0)`""","""held.read_through >= reply.created_at offset 0)`""")
PY
git commit-tree "$(git write-tree)" -p "$B" -m "control, never to merge: no repair of a second agent's reply and of a covered reply

INFRA-10516"
rm -r "$W"
