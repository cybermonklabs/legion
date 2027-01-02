"""join.py: the edits that turn JOINED (stand.sh: main with #22047 and #23250, and my change with its conflict marks) into the joined
tree. Run: python3 -I ../tools/ce.py . $(cat ../f/events/JOINED) ../f/events/join.py joined, then split.sh <result> $(cat ../f/events/STAND).
Each conflict takes one side: mine for the address itself, both sides for lists. Every edit asserts the text that it replaces."""
import re,subprocess
C='/legion/scratch/tmp/i10462/clone1'; W=open('/legion/scratch/tmp/i10462/f/events/WIP').read().strip()
D='packages/envoy/internal/dispatch/'; A=D+'api/'
P='packages/contracts/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fevents.json'
MARK=re.compile(r'^<<<<<<< [^\n]*\n((?:(?!^=======$)[^\n]*\n)*?)^=======\n((?:(?!^>>>>>>> )[^\n]*\n)*?)^>>>>>>> [^\n]*\n',re.M)
def solved(s,f):
    """each conflict of s as f gives it, all of them and nothing beside them"""
    marks=len(re.findall(r'^<<<<<<< ',s,re.M)); out,n=MARK.subn(f,s)
    assert n and n==marks,(n,marks); assert not re.search(r'^(<<<<<<<|=======|>>>>>>>)( |$)',out,re.M)
    return out
def mine(s): return solved(s,lambda m:m[2])
def theirs(s): return solved(s,lambda m:m[1])
def both(s): return solved(s,lambda m:''.join(sorted((m[1]+m[2]).splitlines(True))))
def subs(*pairs,first=lambda s:s):
    def f(s):
        s=first(s)
        for a,b in pairs:
            assert s.count(a)==1,(a[:100],s.count(a)); s=s.replace(a,b)
        return s
    return f
def whole_mine(p): return lambda s:subprocess.run(['git','-C',C,'show',f'{W}:{p}'],capture_output=True,text=True,check=True).stdout
def without_func(name,first=lambda s:s,last=False):
    """drops the function name with its doc comment; with last, the second of two"""
    def f(s):
        s=first(s); m=list(re.finditer(r'(?:^//[^\n]*\n)*^func (?:\([^)]*\) )?'+name+r'\(.*?^}\n\n?',s,re.S|re.M))
        assert len(m)==(2 if last else 1),(name,len(m)); m=m[-1]
        return s[:m.start()].rstrip('\n')+'\n'+('\n'+s[m.end():] if s[m.end():].strip() else '')
    return f
def callers(s):
    """both entries of callerHandlerChecks: the line that closes one stands below the marks for the two of them"""
    return solved(s,lambda m:m[1]+'\t\t}},\n'+m[2])
def lists(s):
    s=mine(s)
    return subs(('	answers := map[string]answer{}\n	addresses := []struct {','	answers, past := map[string]answer{}, apitest.DatabaseCut(t, f.Rig.Database)\n	addresses := []struct {'),
      ('			ids := fmt.Sprintf("%sids=%d,%d", address.join, answer.hidden, first)\n','''			if strings.HasPrefix(path, "/api/v2/") {
				at := testserver.WithAsOf(t, path, past)
				same(at, reader, read(at, reader), atACut(rows))
			}
			ids := fmt.Sprintf("%sids=%d,%d", address.join, answer.hidden, first)
'''))(s)
ITEM=subs(('	canonicalizeUUIDPath(entry, path, set)\n	prefix, _ := shortIDs(entry, path)\n','	CanonicalizeUUIDPath(entry, path, set)\n	prefix, _ := ShortIDs(entry, path)\n'),
  ('	actor, human, ok := core.AdmittedCallerIn(ctx)\n','	actor, _, ok := core.AdmittedCallerIn(ctx)\n'),
  ('	viewer := refs.Viewer{Human: human, Origins: s.Deps.Origins, Projects: seen, Documents: true}\n','	person, proven := refs.DirectPostReader(actor)\n	viewer := refs.Viewer{Human: person, Session: proven, Origins: s.Deps.Origins, Projects: seen, Documents: true}\n'),
  ('	missing, err := s.resolveShortIDs(ctx, q, entry, nil, path, set, prefix, "", actor, viewer)\n','''	missing, err := ResolveShortIDs(ctx, q, entry, nil, path, set, prefix, "", viewer.Projects, func(kind string, scope refs.Scope, prefix string) (string, error) {
		return core.WholeID(ctx, q, kind, scope, prefix, actor, viewer)
	})
'''))
EDIT={
 A+'core/requestkit/id_prefix.go':ITEM,
 A+'tests/sight/event_lists_test.go':lists,
 D+'asof/testdata/absent-fields.json':theirs,
 A+'tests/routes/route_callers_vary_test.go':callers,
 A+'apitest/testserver/module_api.go':subs(('''	{Route: "GET /api/v2/events", Reads: func(*AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/events"}, {Target: "/api/v2/events?after=3&limit=5&offset=2"}, {Target: "/api/v2/events?sort=-id&limit=5"},
		}
	}},
''','')),
 A+'apitest/testserver/module_platform.go':subs(('''		return []apitest.AsOfRead{{Target: "/api/v2/events?after=0"}, {Target: "/api/v2/events?issue=" + w.Parent}, {Target: "/api/v2/events?artifact=" + w.handbook}}
''','''		return []apitest.AsOfRead{
			{Target: "/api/v2/events"}, {Target: "/api/v2/events?after=3&limit=5&offset=2"}, {Target: "/api/v2/events?sort=-id&limit=5"},
			{Target: "/api/v2/events?issue=" + w.Parent}, {Target: "/api/v2/events?artifact=" + w.handbook},
		}
''')),
 P:whole_mine(P),
 'packages/daemon/internal/dispatch/api_calls_test.go':both,
 A+'access/events.go':mine,
 A+'access/events_as_of.go':mine,
 A+'access/route_api_v2_events+get.go':lambda s:None,
 A+'access/v2_logs.go':lambda s:None,
 A+'access/thread_logs.go':without_func('SeenDocumentV2',last=True),
 A+'tests/rest/BUILD.bazel':both,
 A+'usecases/BUILD.bazel':both,
 D+'app/BUILD.bazel':both,
 A+'core/events.go':without_func('ReadEventLogIn'),
 A+'core/v2_logs.go':subs((' With a nil last it refuses none for its size.',''),('positions.After == nil || last == nil','positions.After == nil')),
 A+'core/event_list.go':subs(
  ('	"strings"\n\n','	"strings"\n\n	"github.com/jackc/pgx/v5"\n\n'),
  ('''// EventPageOf is the page of at most limit events that rows holds, as the caller of ctx reads it. last
// is its last event where the log holds more, and nil where it holds no more.
func (s *Server) EventPageOf(ctx context.Context, rows EventRows, limit int, trees bool) (page []ScopedEvent, last *model.Event, err error) {
''','''// EventPageOf is the page of at most limit events that rows holds, as the caller of ctx reads it. last
// is its last event where the log holds more, and nil where it holds no more.
func (s *Server) EventPageOf(ctx context.Context, rows EventRows, limit int) (page []model.Event, last *model.Event, err error) {
	return s.eventPageOf(ctx, s.eventReads(), rows, limit)
}

// EventPageIn is EventPageOf in the snapshot of tx.
func (s *Server) EventPageIn(ctx context.Context, tx pgx.Tx, rows EventRows, limit int) (page []model.Event, last *model.Event, err error) {
	return s.eventPageOf(ctx, s.eventReadsIn(tx), rows, limit)
}

func (s *Server) eventPageOf(ctx context.Context, reads eventReads, rows EventRows, limit int) (page []model.Event, last *model.Event, err error) {
'''),
  ('s.fillEventPage(ctx, s.eventReads(), caller, rows.events, rows.planViewer)','s.fillEventPage(ctx, reads, caller, rows.events, rows.planViewer)'),
  ('''	if err := EventPageAtTheCut(ctx, events, "/items"); err != nil {
		return nil, nil, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	AttachEventTrees(events, reader)
	reader.Resolve()
	return ScopedEvents(events), last, nil
}
''','''	return events, last, EventPageAtTheCut(ctx, events, "/items")
}

// ScopedEventsOf is page as an answer gives it, with the display trees of its texts where trees asks for them.
func (s *Server) ScopedEventsOf(ctx context.Context, page []model.Event, trees bool) []ScopedEvent {
	reader := s.ReadDisplayTrees(ctx, trees)
	AttachEventTrees(page, reader)
	reader.Resolve()
	return ScopedEvents(page)
}
''')),
 A+'usecases/events.go':subs(
  ('	if _, past := asof.CutFrom(ctx); !past && !ofOwner && query.After != nil {\n','	_, past := asof.CutFrom(ctx)\n	if !past && !ofOwner && query.After != nil {\n'),
  ('	answer, answered := &events.ListAnswer{}, false\n	if err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {\n','	var page []model.Event\n	var last *model.Event\n	answer, answered := &events.ListAnswer{}, false\n	if err := asof.InSnapshot(ctx, s.Deps.Store.Pool, func(tx pgx.Tx) error {\n'),
  ('''			rows, err = log.ReadEventLogPage(ctx, tx, through, query)
			return err
		}
''','''			if rows, err = log.ReadEventLogPage(ctx, tx, through, query); err != nil || !past {
				return err
			}
			page, last, err = s.EventPageIn(ctx, tx, rows, query.Limit)
			return err
		}
'''),
  ('		if _, past := asof.CutFrom(ctx); in.Issue.Set && !limited && !past {\n','		if in.Issue.Set && !limited && !past {\n'),
  ('''		rows, err = s.ReadOwnerEventRows(ctx, tx, *owner, query)
		return err
	}); err != nil {
''','''		if rows, err = s.ReadOwnerEventRows(ctx, tx, *owner, query); err != nil || !past {
			return err
		}
		page, last, err = s.EventPageIn(ctx, tx, rows, query.Limit)
		return err
	}); err != nil {
'''),
  ('''	page, last, err := s.EventPageOf(ctx, rows, query.Limit, trees)
	if err != nil {
		return nil, err
	}
	list := events.EventList{Items: page, Limit: query.Limit, Offset: query.Offset}
''','''	if !past {
		if page, last, err = s.EventPageOf(ctx, rows, query.Limit); err != nil {
			return nil, err
		}
	}
	list := events.EventList{Items: s.ScopedEventsOf(ctx, page, trees), Limit: query.Limit, Offset: query.Offset}
''')),
}
