D='packages/envoy/internal/dispatch/'
S='packages/contracts/schemas/dispatch-openapi-v2/'
def subs(*pairs):
    def f(s):
        for a,b in pairs:
            assert s.count(a)==1,(a[:90],s.count(a)); s=s.replace(a,b)
        return s
    return f
AFTER=('one above the newest event is POSITION_INVALID.','one above the newest event is POSITION_INVALID, and with as_of an empty page.')
def test(s):
    a=s.index('	beyond := testserver.WithAsOf(t, fmt.Sprintf("/api/v2/events?after=%d", newest), cut)\n')
    b=s.index('	named := testserver.WithAsOf(t, fmt.Sprintf("/api/v2/events?ids=%d,%d", later[0], newest), cut)\n')
    s=s[:a]+'''	later := readEventsPage(t, handler, fmt.Sprintf("/api/v2/events?after=%d", newest)).ids()
	if len(later) == 0 {
		t.Fatal("no event is later than the cut, so no read at the cut shows that it leaves one out")
	}
	for _, after := range []int64{newest, later[len(later)-1] + 1, math.MaxInt64} {
		beyond := testserver.WithAsOf(t, fmt.Sprintf("/api/v2/events?after=%d", after), cut)
		if page := readEventsPage(t, handler, beyond); len(page.Items) != 0 || page.Next != nil {
			t.Errorf("GET %s holds the events %v and next %v, want none: each is later than the cut", beyond, page.ids(), page.Next)
		}
	}
'''+s[b:]
    if '	"math"\n' not in s: s=s.replace('	"net/http"\n','	"math"\n	"net/http"\n',1)
    return s
EDIT={
 S+'components/schemas/Event.json':lambda s:None,
 S+'paths/%2Fapi%2Fv2%2Fevents.json':subs(AFTER),
 'packages/daemon/internal/dispatch/api_calls_test.go':subs(('{"Event issue_key", "ScopedEvent issue_key"}','{"ScopedEvent issue_key"}')),
 'packages/envoy/dispatchops/events/events.go':subs(AFTER,('AtACut: "At a cut the list holds only the events written at or before the cut."','AtACut: "At a cut the list holds only the events written at or before the cut. An after above the newest of them gives an empty page, however far above it is, since a refusal would say how far the log reaches now."')),
 D+'api/usecases/events.go':subs(('	if !ofOwner && query.After != nil {\n		highest, err := s.HighestEventID(asof.WithoutCut(ctx))()\n','	if _, past := asof.CutFrom(ctx); !past && !ofOwner && query.After != nil {\n		highest, err := s.HighestEventID(ctx)()\n')),
 D+'api/core/requestkit/conditional_reads.go':subs(('	decided bool\n	holding bool\n	held    *bytes.Buffer\n','	decided bool\n	status  int\n	holding bool\n	held    *bytes.Buffer\n'),
   ('	w.decided = true\n	header := w.Header()\n','	w.decided, w.status = true, status\n	header := w.Header()\n'),
   ('''		return w.held.Write(body)
	}
	if core.AnswerNamesNoType(w.Header(), http.StatusOK) {''','''		return w.held.Write(body)
	}
	if core.AnswerNamesNoType(w.Header(), w.status) {''')),
 D+'api/testdata/owner-pool-routes/GET%20%2Fapi%2Fv2%2Fevents':lambda s:'',
 D+'routes/v2/refusalfaults/GET%20%2Fapi%2Fv2%2Fevents':lambda s:"ARTIFACT_AGENT_OWNED file of an agent's conversation\nARTIFACT_LINKED document of an issue\n",
 D+'api/testdata/v2-refusal-codes-beside.txt':subs(('REPOSITORY_NOT_THE_PROJECTS\n','REPOSITORY_NOT_THE_PROJECTS\nRESTRICTED_MEMBER\n')),
 D+'api/tests/routes/events_address_test.go':test,
}
