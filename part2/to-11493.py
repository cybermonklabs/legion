"""usage: python3 -I to-11493.py <worktree>: gives the statement of ids= the two conditions of #11493's tables. Run it after apply.py, and after the step for ReadPosts, which adds refs.DirectPostPartySQL."""
import sys
p=sys.argv[1]+'/packages/envoy/internal/dispatch/api/conversations/'
def edit(name,*changes):
    s=open(p+name).read()
    for a,b in changes:
        assert s.count(a)==1,(name,s.count(a),a[:90]); s=s.replace(a,b)
    open(p+name,'w').write(s)
edit('comment_list_ids.go',
('func commentsByID(viewer model.Viewer, ids []string, firstAlone bool) commentListing {\n','func commentsByID(who model.Actor, viewer model.Viewer, ids []string, firstAlone bool) commentListing {\n	person, session := refs.DirectPostReader(who)\n'),
('` or ` + access.ItemClause("listed", "$2") + `)`','` or ` + access.PostClause("listed", "$2") + `) and ` + refs.DirectPostPartySQL("listed", "$3", "$4")'),
('arguments: []any{ids, access.VisibilityArgument(viewer)},','arguments: []any{ids, access.VisibilityArgument(viewer), person, session},'),
('	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"\n','	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"\n	"github.com/sjawhar/envoy/internal/dispatch/refs"\n'))
edit('comment_list_owners.go',
('		return commentsByID(viewer, ids, firstAlone), nil\n','''		who, _, admitted := core.AdmittedCallerIn(ctx)
		if !admitted {
			return commentListing{}, core.ErrNoAdmittedCaller
		}
		return commentsByID(who, viewer, ids, firstAlone), nil
'''))
print('edited')
