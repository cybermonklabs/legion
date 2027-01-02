"""edit14.py: on 804cef4b600f. Settled: the decided row for result_id, and the two tour steps that send a row of a project.
Still to write: an entry of callerHandlerChecks (api/tests/routes, beside route_callers_db_test.go:330) for the 403 RESTRICTED_MEMBER that
GET /api/v2/events gives in its handler for the whole log, with an admission control (the same caller with issue=<one of theirs> gets 200).
Open, NOT to be settled by editing the ledger: row 7a of access_cases_test."""
T='packages/envoy/internal/dispatch/api/tests/sight/'
STEPS=('	"GET /api/v2/events: the events of an issue after a seq",\n','	"GET /api/v2/events: the newest events of a document",\n')
def decided(s):
    a='item\tGET /api/v2/issues/{key}/events\titems[].payload.result_id\n'
    assert s.count(a)==1; return s.replace(a,'item\tGET /api/v2/events\titems[].payload.result_id\n'+a)
def platform(s):
    for step in STEPS: assert s.count(step)==1,step; s=s.replace(step,'')
    a='var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{\n'
    assert s.count(a)==1
    return s.replace(a,'var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{\n'+''.join(STEPS)+'})\n\n'+a)
EDIT={T+'testdata/sight_decided.tsv':decided,T+'module_platform_test.go':platform}
