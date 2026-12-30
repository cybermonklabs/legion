import sys
D='packages/envoy/internal/dispatch/'; I,Q,P,S=D+'asof/shadows_issues.go',D+'api/issue_queries.go',D+'asof/shadows_posts.go',D+'sessionanswers/sessionanswers.go'
B={
 'lists:every-issue-as-today':[(I,"return `(` + issue + `.updated_at <= ` + cut + `)`","return `(` + issue + `.updated_at <= ` + cut + ` or true)`")],
 'lists:priority-of-todays-parent':[(Q,'''asof.IssueThen("present_parent", cut, "p", "key", "parent_key", "priority"))''','''` cross join lateral (select present_parent.key, present_parent.parent_key, present_parent.priority) p`)''')],
 'lists:changed-issues-lose-their-parent':[(Q,"case when ` + byPriority + ` or $3 <> '' then i.parent_key end","case when $3 <> '' then i.parent_key end")],
 'answers:attempts-to-the-cut-alone':[(P,"and sent.created_at <= ` + cut + ` + ` + rowClockMargin","and sent.created_at <= ` + cut")],
 'answers:attempts-from-an-hour-later':[(P,"and sent.created_at >= ` + since + `","and sent.created_at >= ` + since + ` + interval '1 hour'")],
 'answers:session-of-the-attempt-not-tested':[(S,"where cd.session_id = $1 and cd.state in","where cd.state in")],
}
if sys.argv[1]=='list': print(*[n for n in B if n.startswith(sys.argv[2]+':') and all(open(f).read().count(a) for f,a,b in B[n])]); sys.exit()
for f,a,b in B[sys.argv[1]]:
    s=open(f).read(); n=s.count(a)
    if n!=1: print('PROVES NOTHING: the break',sys.argv[1],'fits',n,'times in',f); sys.exit(1)
    open(f,'w').write(s.replace(a,b))
print('BROKEN',sys.argv[1])
