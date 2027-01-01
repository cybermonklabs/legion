"""The edits that the walks ask of the two rows of /api/v2/handoffs (GET and POST), on main with a file for each module.

The walks key a request by the name of a case's entry and move it to the address that serves the case. So what sends the
read names GET /api/v2/issues/{key}/handoff-list, and the steps of the tour and their refusals name /api/v2/handoffs.
"""
# read, write, sub (replace each text once) and git are small helpers over the files of packages/envoy/internal/dispatch.
import re


def conflicted(path):
    return '<<<<<<< ' in read(path)


def ours(path):
    write(path, CONFLICT.sub(lambda m: m[1], read(path)))


entry = '/issues/{key}/handoff-list'
if conflicted('api/issues/v2_threads.go'):
    ours('api/issues/v2_threads.go')
    sub('api/issues/v2_threads.go', [('func handoffListOrder(sort routing.QuerySort) string {\n', '''type CreateHandoffOnIssueInput struct {
	Issue string `json:"issue" required:"true"`
	CreateHandoffV2Input
}

func handoffListOrder(sort routing.QuerySort) string {
''')])
ours('api/apitest/testserver/read_class_drive_v2.go')
sub('api/apitest/testserver/module_legion.go', [('	"GET /api/v2/issues/{key}/handoffs":  ',
    '	"GET /api/v2%s": {Target: "/api/v2/issues/$issue/handoff-list", Statement: apitest.StatementOf(`\\bfrom\\s+handoffs\\s+where\\s+issue_key\\s*=\\s*\\$1`)},\n	"GET /api/v2/issues/{key}/handoffs":  ' % entry)])
sub('api/tests/access/sight_plant_test.go', [('p.call("GET /api/v2/handoffs", "/api/v2/handoffs", url.Values{"issue": {issue}, "ids"',
    'p.call("GET /api/v2%s", "/api/v2/issues/"+issue+"/handoff-list", url.Values{"ids"' % entry)])
trees = 'api/tests/issues/display_trees_routes_test.go'
ours(trees)
text = read(trees)
row = re.compile(r'\t"GET /api/v2/handoffs": \{also: [^\n]*\n[^\n]*\n')
write(trees, row.sub('', text))
sub('api/tests/issues/module_legion_test.go', [('''	apitest.WorkflowStoredTextRead: {
''', '''	"GET /api/v2%s": {
		also: []string{"/api/v2/issues/$issue/handoff-list?include=body"},
		why:  "the walk makes its variants of the fields that a query states itself, and this query embeds the one that holds include",
	},
	apitest.WorkflowStoredTextRead: {
''' % entry), ('''"issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"legion": {
''', '''"issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"legion": {
		issueKeyRefused("POST /api/v2/handoffs", "issue", http.StatusNotFound, "ISSUE_NOT_FOUND", fromStep("", noProject), setting(map[string]any{"issue": "$"})),
''')])
ours('api/tests/issues/issue_key_census_test.go')
import subprocess as sp
census = sp.run(['git', '-C', REPO, 'show', '622b176dbdb206d0bcc81eb9f8581e0f1a67549a:' + D + 'api/testdata/issue_key_census.txt'], check=True, stdout=sp.PIPE).stdout.decode()
taken = [l for l in census.split('\n') if l.startswith('issues.CreateHandoffOnIssueInput ')]
assert len(taken) == 23, len(taken)
legion = 'api/testdata/issue_key_census/legion.txt'
lines = read(legion).rstrip('\n').split('\n')
at = next(i for i, l in enumerate(lines) if l.startswith('issues.CreateHandoffV2Input '))
write(legion, '\n'.join(lines[:at] + taken + lines[at:]) + '\n')
git('update-index', '--force-remove', D + 'api/testdata/issue_key_census.txt')
for path, keep in (('api/tests/routes/repeated_write_sight_test.go', 'both'), ('api/tests/routes/v2_every_create_stores_its_node_test.go', 'ours'), ('api/tests/routes/routes_v2_tour_refusals_test.go', 'ours')):
    if conflicted(path):
        write(path, CONFLICT.sub(lambda m: {'ours': m[1], 'both': m[2] + m[1]}[keep], read(path)))
sub('api/tests/routes/module_legion_test.go', [('	"POST /api/v2/issues/{key}/handoffs":                     {postCall: noObject},\n',
    '	"POST /api/v2/handoffs":                                  {postCall: noObject},\n	"POST /api/v2/issues/{key}/handoffs":                     {postCall: noObject},\n'),
    ('	"GET /api/v2/issues/{key}/handoffs/bodies": {\n		{Name: "an empty id"', '''	"GET /api/v2/handoffs": {
		{Name: "an empty id", Change: refusalQueryReplaced("ids", ","), Code: apicode.InvalidQuery},
		{Name: "an id that is no uuid", Change: refusalQueryReplaced("ids", "not-a-uuid"), Code: apicode.HandoffIDInput},
		{Name: "an issue that does not exist", Change: refusalQueryReplaced("issue", "CORE-404"), Code: apicode.IssueNotFound},
	},
	"POST /api/v2/handoffs": {
		{Name: "a body past its byte bound", Change: refusalBody("body", strings.Repeat("a", contracts.DispatchHandoffBodyMax+1)), Code: apicode.CapExceededTooLarge},
	},
	"GET /api/v2/issues/{key}/handoffs/bodies": {
		{Name: "an empty id"''')])
rows = 'api/testdata/caller_answers/legion.json'
text = read(rows)
old = '"pattern":"/api/v2/handoffs","hooks"'
assert text.count(old) == 4, text.count(old)
write(rows, text.replace(old, '"pattern":"/api/v2/handoffs","case":"issue","hooks"'))
decided = 'api/tests/access/testdata/sight_decided.tsv'
lines = read(decided).rstrip('\n').split('\n')
head, held = [l for l in lines if l.startswith('#')], [l for l in lines if not l.startswith('#')]
row = 'agent\tGET /api/v2/handoffs\titems[].author.id'
assert held.count(row) == 1
held.remove(row)
assert held == sorted(held), 'sight_decided.tsv has another order'
write(decided, '\n'.join(head + sorted(held + ['agent\tGET /api/v2%s\titems[].author.id' % entry])) + '\n')
reasons = 'api/tests/access/sight_writes_reasons_test.go'
made, count = re.subn(r'^\t"POST /api/v2/handoffs": +2,\n', '', read(reasons), flags=re.M)
assert count == 1, count
write(reasons, made)
sub('api/tests/access/sight_writes_conversations_test.go', [('''			named := maps.Clone(handoff)
			named["issue"] = visible
			ask("a handoff that cites a hidden issue", post, v+"/handoffs", v+"/handoffs", named)
''', ''), ('	"maps"\n', '')])
