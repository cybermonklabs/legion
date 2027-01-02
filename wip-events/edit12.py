A='packages/envoy/internal/dispatch/api/tests/'
def subs(*pairs):
    def f(s):
        for a,b,n in pairs:
            assert s.count(a)==n,(a[:70],s.count(a)); s=s.replace(a,b)
        return s
    return f
T='testserver.TableRoute('
V='apptest.TableRoute('
M='	"github.com/sjawhar/envoy/internal/dispatch/model"\n'
I='	"github.com/sjawhar/envoy/internal/dispatch/apptest"\n'
EDIT={
 A+'requests/event_parent_visibility_test.go':subs((T,V,3),('	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"\n','	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"\n'+I,1)),
 A+'conversations/event_server_fields_test.go':subs((T,V,1),(M,I+M,1)),
 'packages/daemon/internal/dispatch/api_calls_test.go':subs(('	"LogPageOfEvent.items[]":                    reflect.TypeFor[dispatch.Event](),\n','	"EventList.items[]":                         reflect.TypeFor[dispatch.Event](),\n',1),('		"unnamed LogPageOfEvent",\n','',1),('		"unnamed CreateCommentInput",\n','		"unnamed CreateCommentInput",\n		"unnamed EventList",\n',1)),
 'packages/contracts/schemas/dispatch-openapi-v2/components/schemas/LogPageOfEvent.json':lambda s:None,
}
