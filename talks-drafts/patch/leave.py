import re,shutil,os
here=os.path.dirname(os.path.abspath(__file__))
S='/legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/internal/dispatch/store/'
M='20270102084506_dismissed_conversations_leave_the_key_fill'
class F:
    def __init__(s,p): s.p=S+p; s.s=open(s.p).read()
    def rep(s,a,b,n=1):
        assert s.s.count(a)==n,(s.p,s.s.count(a),a)
        s.s=s.s.replace(a,b); return s
    def save(s): open(s.p,'w').write(s.s)
f=F('row_security_comment_acts.go')
f.rep('''func judgedBeforeCommentActs()''','''// dismissedConversationsLeave is the migration from which on the key fill passes both tables of dismissed conversations by:
// user_threads holds them.
const dismissedConversationsLeave = "'''+M+'''"

func judgedBeforeCommentActs()''')
f.rep('''and a comment gives its keys to one row of each person"
''','''and a comment gives its keys to one row of each person"
			table.Leaving = dismissedConversationsLeave
''')
f.save()
f=F('row_security_classes.go')
f.rep('''and a message gives its keys to one row of each person"},''','''and a message gives its keys to one row of each person", Leaving: dismissedConversationsLeave},''')
f.save()
f=F('row_security_materialize_test.go')
f.rep('''		RowSecurityClasses[threadFollows].Leaving: func() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses[threadFollows].Leaving) },
''','''		RowSecurityClasses[threadFollows].Leaving: func() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses[threadFollows].Leaving) },
		dismissedConversationsLeave:               func() (string, error) { return RowSecurityLeavingSQL(dismissedConversationsLeave) },
''')
f.save()
f=F('row_security_generated_functions_test.go')
f.rep('''		func() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses[threadFollows].Leaving) },
''','''		func() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses[threadFollows].Leaving) },
		func() (string, error) { return RowSecurityLeavingSQL(dismissedConversationsLeave) },
''')
f.save()
f=F('key_fill_past_conversations_test.go')
f.rep('''const conversationsVersion = 20270102062003
''','''const (
	conversationsVersion     = 20270102062003
	conversationsLastVersion = 20270102062005
)
''')
f.rep('''	fill := holdKeyFillOf(t, database, RowSecurityClasses, slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return !slices.Contains(tables, fill.table) }))

	if err := database.Migrate(ctx); err != nil {
''','''	earlier := leftThrough(RowSecurityClasses, "")
	fill := holdKeyFillOf(t, database, earlier, slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool { return !slices.Contains(tables, fill.table) }))

	if err := database.MigrateThrough(ctx, conversationsLastVersion); err != nil {
''')
f.save()
shutil.copy(here+'/key_fill_leaves_conversations_test.go',S)
