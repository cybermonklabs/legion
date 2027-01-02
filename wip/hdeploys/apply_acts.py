import pathlib,re,sys
w=pathlib.Path(sys.argv[1]); e=w/'packages/envoy'; d=e/'internal/dispatch'; i=d/'api/issues'
def sub(path,*pairs):
    text=path.read_text()
    for old,new in pairs:
        if text.count(old)!=1: sys.exit(f'{path}: {text.count(old)} of {old[:80]!r}')
        text=text.replace(old,new)
    path.write_text(text)
row=i/'route_api_v2_priorities_{id}_acts+get.go'
words=re.search(r'Description: (.*?),\n\t\tHandler:',row.read_text(),re.S)[1]
row.unlink()
p=e/'dispatchops/priorities/priorities.go'
sub(p,('var (\n	inputInvalid ','''var Acts = routing.Declare(Operations, routing.Operation[ActsInput, ActsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/priorities/{id}/acts",
		Description: '''+words+''',
	},
	Policy: routing.Policy{
		Resource: "acts",
		Kind:     routing.KindCollection,
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightOpenOnly,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		IDs:      priority.Policy.IDs,
		Refusals: append(slices.Clone(resource.DecodedOffsetRefusals), priority.Missing),
	},
})

var (
	inputInvalid '''),
 ('	"encoding/json"\n	"net/http"\n','	"encoding/json"\n	"net/http"\n	"slices"\n'),
 ('type ListAnswer struct{ Body PrioritiesV2 }\n','''type ActsInput struct {
	routing.Chain
	ID     string `path:"id"`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset int    `query:"offset" minimum:"0" default:"0"`
	Sort   string `query:"sort" enum:"at,-at" default:"-at"`
}

type ListAnswer struct{ Body PrioritiesV2 }
'''),
 ('type Answer struct{ Body displaymodel.Priority }\n','''type Answer struct{ Body displaymodel.Priority }

type ActsAnswer struct {
	Body dispatchwire.Page[displaymodel.PriorityAct]
}
'''))
sub(i/'priority_operations.go',
 ('		routing.Bind(priorities.Delete, handle.delete, routing.Hooks{}),\n','		routing.Bind(priorities.Delete, handle.delete, routing.Hooks{}),\n		routing.Bind(priorities.Acts, handle.acts, routing.Hooks{}),\n'),
 ('func (s *Server) priorityHeld(','''func (h priorityHandlers) acts(ctx context.Context, in *priorities.ActsInput) (*priorities.ActsAnswer, error) {
	s := &Server{Server: h.server()}
	if err := s.priorityHeld(ctx, in.ID); err != nil {
		return nil, err
	}
	acts, err := priorityActsOf(ctx, s.Deps.Store.Pool, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Sort == "at" {
		slices.Reverse(acts)
	}
	page := core.PageOf(acts, routing.PageQuery{Limit: in.Limit, Offset: in.Offset})
	reader := s.ReadDisplayTrees(ctx, wantsTrees(ctx))
	shapePriorityActs(reader, page.Items)
	reader.Resolve()
	return &priorities.ActsAnswer{Body: page}, nil
}

func (s *Server) priorityHeld('''))
v=i/'v2_projects.go'; t=v.read_text()
a=t.index('// refused with the same code by the store itself'); b=t.index('type priorityActsV2Query struct {')
t=t[:a]+t[b:]; a=t.index('type priorityActsV2Query struct {'); n=re.search(r'func \(s \*Server\) listPriorityActsV2\(.*?\n}\n\n?',t[a:],re.S)
t=t[:a]+t[a+n.end():]
t=t.replace('var priorityMissingRefusal = apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound}\n\n','')
for gone in ('"fmt"','"slices"','"github.com/sjawhar/envoy/internal/dispatch/prioritystore"','"github.com/sjawhar/envoy/internal/dispatch/texttrees"'):
    t=t.replace('\t'+gone+'\n','',1)
v.write_text(t.rstrip('\n')+'\n')
sub(d/'app/modules.go',('"DELETE /priorities/{id}",\n','"DELETE /priorities/{id}",\n		"GET /priorities/{id}/acts",\n'))
sub(d/'app/priorities_test.go',('''	deleted, err := apptest.Call(''','''	acts := priorities.ActsInput{ID: "ship-it", Limit: 1}
	if stated, err := apptest.Call(t.Context(), priorities.Acts, client, address, acts); err != nil || stated.Status != http.StatusOK || len(stated.Output.Body.Items) != 1 || stated.Output.Body.Items[0].Value != title || stated.Output.Body.Total < 2 {
		t.Errorf("the newest act answered %d %+v, %v, want 200 and the new title, one of two acts or more", stated.Status, stated.Output, err)
	}
	acts.Sort = "at"
	if stated, err := apptest.Call(t.Context(), priorities.Acts, client, address, acts); err != nil || len(stated.Output.Body.Items) != 1 || stated.Output.Body.Items[0].Value == title {
		t.Errorf("the oldest act answered %+v, %v, want one of the create", stated.Output, err)
	}

	deleted, err := apptest.Call('''),
 ('''t.Errorf("the delete sent again answered %v, want PRIORITY_NOT_FOUND", err)
	}
''','''t.Errorf("the delete sent again answered %v, want PRIORITY_NOT_FOUND", err)
	}
	acts.Sort = ""
	if stated, err := apptest.Call(t.Context(), priorities.Acts, client, address, acts); err != nil || len(stated.Output.Body.Items) != 1 || stated.Output.Body.Items[0].Value != "gone" {
		t.Errorf("the newest act of the deleted priority answered %+v, %v, want its delete", stated.Output, err)
	}
	if _, err := apptest.Call(t.Context(), priorities.Acts, client, address, priorities.ActsInput{ID: "none"}); refusedWith(err) != "PRIORITY_NOT_FOUND" {
		t.Errorf("the acts of no priority answered %v, want PRIORITY_NOT_FOUND", err)
	}
'''))
