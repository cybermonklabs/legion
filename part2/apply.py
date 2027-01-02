"""usage: python3 -I apply.py <worktree>: adds artifact=, ids=, reply_to=none, include=replies and sort=-created_at to the list of comments. Each line is checked."""
import sys,os
E=sys.argv[1]+'/packages/envoy/'; H=os.path.dirname(os.path.abspath(__file__))+'/'
def edit(path,*changes):
    s=open(E+path).read()
    for a,b in changes:
        assert s.count(a)==1,(path,s.count(a),a[:90]); s=s.replace(a,b)
    open(E+path,'w').write(s)
edit('dispatchops/comments/list.go',
('''// ListPaging is the paging of the list, oldest first. The statement that reads a page names its rows listed.
var ListPaging = resource.PagedBy(keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "listed.created_at", Type: keyset.Time}, {SQL: "listed.id", Type: keyset.UUID},
}})
''','''// created is the order of the list, which sort reads forwards or backwards. The statement that reads a page names its rows listed.
var created = keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "listed.created_at", Type: keyset.Time}, {SQL: "listed.id", Type: keyset.UUID},
}}

var oldestFirst, newestFirst = resource.PagedBy(created), resource.PagedBy(created.Reversed())

// Paging is the paging of the list in the order that the query names.
func (in *ListInput) Paging() resource.Paging {
	if in.Sort == "-created_at" {
		return newestFirst
	}
	return oldestFirst
}
'''),
('''"List the comments of an issue, oldest first: its own, its messages, those in its documents, those under its questions, and the replies. " +
''','''"List comments, oldest first. Send exactly one of issue, artifact and ids: with none or with two the answer is 400 INVALID_INPUT. " +
			"With reply_to=none a row is the first comment of a thread, and include=replies gives each row the whole thread below it. " +
'''),
('"404 ISSUE_NOT_FOUND for an issue that does not exist or that the caller may not see."','"404 for an issue or a document that does not exist or that the caller may not see."'),
('''		AbsentFields: asof.StillRequiring("The answers of other reads hold this member in the same type, and they give it always.", asof.CommentItemFields("/items/*"),
			"/items/*/reply_block/text", "/items/*/reply_block/removed", "/items/*/anchor/orphaned", "/items/*/anchor/block_id"),
''','''		AbsentFields: slices.Concat(absentFieldsOf("/items/*"), absentFieldsOf("/items/*/replies/*")),
'''),
('		List:   routing.ListBounds{','		List:         routing.ListBounds{'),
('		Orders: ListPaging.Orders(),\n','		Orders:       oldestFirst.Orders(),\n'),
('slices.Concat(resource.ListRefusals, ListPaging.Refusals(), ','slices.Concat(resource.ListRefusals, oldestFirst.Refusals(), '),
('''			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
''','''			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
			{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed},
'''),
('''type ListInput struct {
''','''func absentFieldsOf(comment string) []asof.AbsentField {
	return asof.StillRequiring("The answers of other reads hold this member in the same type, and they give it always.", asof.CommentItemFields(comment),
		comment+"/reply_block/text", comment+"/reply_block/removed", comment+"/anchor/orphaned", comment+"/anchor/block_id")
}

type ListInput struct {
'''),
('''	Issue     string   `query:"issue" required:"true" doc:"The key of the issue."`
	Include   []string `query:"include" enum:"deliveries" doc:"The parts that each row has only where the query asks for them: deliveries."`
''','''	Issue     string   `query:"issue" doc:"The key of an issue: its own comments and messages, those in its documents, those under its questions, and the replies."`
	Artifact  string   `query:"artifact" doc:"The id of a document: each comment on a document of a project, and for a document of an issue the threads that begin at its text, with their replies."`
	IDs       []string `query:"ids" maxItems:"256" doc:"The ids of comments. One that no comment has, or that the caller may not read, is left out."`
	ReplyTo   string   `query:"reply_to" enum:"none" doc:"none keeps the first comment of each thread alone."`
	Include   []string `query:"include" enum:"replies,deliveries" doc:"The parts that each row has only where the query asks for them: replies, every comment below the row, which needs reply_to=none or ids, and deliveries, of the row and of its replies."`
	Sort      string   `query:"sort" enum:"created_at,-created_at" default:"created_at" doc:"The order of the rows: the oldest first, or with -created_at the newest. The replies of a row stand oldest first in both."`
'''),
('	dispatchwire.List[displaymodel.CommentItem]\n}','''	dispatchwire.List[CommentRow]
}

// CommentRow is one comment of the list.
type CommentRow struct {
	displaymodel.CommentItem
	Replies []displaymodel.CommentItem `json:"replies,omitzero" doc:"Every comment below this one, oldest first. Left out unless the query includes replies."`
}'''))
C='internal/dispatch/api/conversations/'
for name in ('comment_list.go','comment_list_ids.go','comment_list_owners.go'):
    open(E+C+name,'w').write(open(H+name).read())
print('edited')
edit(C+'BUILD.bazel',('        "comment_list_ids.go",\n','        "comment_list_ids.go",\n        "comment_list_owners.go",\n'))
T='internal/dispatch/api/tests/conversations/'
open(E+T+'comment_list_threads_test.go','w').write(open(H+'comment_list_threads_test.go').read())
edit(T+'comment_list_test.go',
('''	"a document":                      {http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "artifact"},
''','''	"an issue and a document":         {http.StatusBadRequest, "INVALID_INPUT", "artifact"},
	"a document that does not exist":  {http.StatusNotFound, "ARTIFACT_NOT_FOUND", "artifact"},
	"what is no id of a document":     {http.StatusNotFound, "ARTIFACT_NOT_FOUND", "artifact"},
	"replies below each reply":        {http.StatusBadRequest, "INVALID_INPUT", "include"},
	"the thread of one reply":         {http.StatusBadRequest, "INVALID_INPUT", "reply_to"},
	"an order that the list lacks":    {http.StatusBadRequest, "INVALID_INPUT", "sort"},
	"the page token of another order": {http.StatusBadRequest, "PAGE_TOKEN_FILTERS", "page_token"},
	"ids at a past time":              {http.StatusBadRequest, "AS_OF_NOT_SERVED", "ids"},
'''),
('''		"a document":                      "issue=" + f.issue + "&artifact=" + f.document,
''','''		"an issue and a document":         "issue=" + f.issue + "&artifact=" + f.document,
		"a document that does not exist":  "artifact=00000000-0000-4000-8000-000000000000",
		"what is no id of a document":     "artifact=the-plan",
		"replies below each reply":        "issue=" + f.issue + "&include=replies",
		"the thread of one reply":         "issue=" + f.issue + "&reply_to=" + f.ids["on the text"],
		"an order that the list lacks":    "issue=" + f.issue + "&sort=author",
		"the page token of another order": "issue=" + f.issue + "&limit=2&sort=-created_at&page_token=" + url.QueryEscape(next.Query().Get("page_token")),
		"ids at a past time":              "ids=" + f.ids["on the text"] + "&as_of=" + url.QueryEscape(f.rig.Cut(t).String()),
'''))
print('tests edited')
edit('internal/dispatch/api/tests/access/posts_of_direct_conversations_test.go',
('	"slices"\n	"testing"\n','	"slices"\n	"strings"\n	"testing"\n'),
('''// requirePostsAsAlone gives the ids of ids that the caller of get reads together, which have to be those that it reads alone, each
// with the same words, replies and tries.
''','''// requirePostsAsAlone gives the ids of ids that the caller of get reads together, which have to be those that it reads alone, each
// with the same words, replies and tries. The list of comments by their ids has the same ones, and counts no other.
'''),
('''		t.Errorf("%s gets %v together, want %v, which it reads alone", who, got, want)
	}
''','''		t.Errorf("%s gets %v together, want %v, which it reads alone", who, got, want)
	}
	answer := get("/api/v2/comments?ids=" + strings.Join(ids, ","))
	apitest.RequireTaken(t, who+" lists the posts by their ids", answer, http.StatusOK)
	list := apitest.DecodeBody[struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Total int `json:"total"`
	}](t, answer)
	listed := []string{}
	for _, item := range list.Items {
		listed = append(listed, item.ID)
	}
	slices.Sort(listed)
	if want := slices.Sorted(slices.Values(got)); !slices.Equal(listed, want) || list.Total != len(want) {
		t.Errorf("%s lists %v by their ids, %d in all, want %v", who, listed, list.Total, want)
	}
'''))
print('guard edited')
R='internal/dispatch/api/tests/rest/'
open(E+R+'paged_comments_test.go','w').write(open(H+'paged_comments_test.go').read())
edit(R+'paged_lists_test.go',
('	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"\n','	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"\n	"github.com/sjawhar/envoy/internal/dispatch/apptest"\n'),
('requestkit.ServedAtForTest(core.ApiV2ForTest, api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}))','requestkit.ServedAtForTest(core.ApiV2ForTest, apptest.Table(false))'),
('''	request, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, "/api/v2/list", nil), route)
	if err != nil {
		t.Fatalf("GET %s without a query: %v", route.Pattern, err)
	}
	decoded, _ := core.DecodedV2(request)
	order, named := routing.OrderNamed(route.Orders, reflect.ValueOf(decoded.Query).FieldByIndex(sort.Index).Interface().(core.QuerySort))
''','''	asked := sort.Fallback.Interface().(core.QuerySort)
	if !route.HumaReads {
		request, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, "/api/v2/list", nil), route)
		if err != nil {
			t.Fatalf("GET %s without a query: %v", route.Pattern, err)
		}
		decoded, _ := core.DecodedV2(request)
		asked = reflect.ValueOf(decoded.Query).FieldByIndex(sort.Index).Interface().(core.QuerySort)
	}
	order, named := routing.OrderNamed(route.Orders, asked)
'''),
('var pagedLists = map[string]func(t *testing.T) pagedList{\n','var pagedLists = map[string]func(t *testing.T) pagedList{\n	"/api/v2/comments": pagedComments,\n'))
print('walk edited')
edit('internal/dispatch/api/tests/routes/openapi_closed_sets_test.go',('		"CommentItem.state":    true,\n','		"CommentItem.state":    true,\n		"CommentRow.state":     true,\n'))
print('closed sets edited')
