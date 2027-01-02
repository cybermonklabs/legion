import sys
p='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/internal/dispatch/store/migrations/20270102062005_conversations_agree.up.sql'
s=open(p).read()
pairs=[('''  after insert or update of dismissed_at on public.user_threads
''','''  after insert or update on public.user_threads
'''),('''  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at
    where held.dismissed_at is distinct from excluded.dismissed_at;
''','''  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at;
''')]
for a,b in pairs:
    if sys.argv[1]=='undo': a,b=b,a
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
open(p,'w').write(s)
