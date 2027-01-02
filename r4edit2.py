import os
R=os.environ['TMPDIR']+'/r4/packages/envoy/'; D=R+'internal/dispatch/'
def ed(p,*reps):
    s=open(D+p).read()
    for a,b,*n in reps:
        n=n[0] if n else 1; c=s.count(a)
        assert c==n,(p,a[:100],c)
        s=s.replace(a,b)
    open(D+p,'w').write(s)
IM='\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n'
ed('api/graph/server_questions_state.go',('ReadingWith(s.Deps.Texts)','ReadingWith(deps.Texts)'))
ed('api/core/conversationkit/ask_uses.go',('Origins: s.Deps.Origins, Server:','Origins: s.Deps.Origins, Texts: s.Deps.Texts, Server:'))
ed('usecases/asking/asks.go',('\t"github.com/sjawhar/envoy/internal/dispatch/events"\n',IM+'\t"github.com/sjawhar/envoy/internal/dispatch/events"\n'),
('func (a *Asks) withDocuments(','''func (a *Asks) readAhead(ctx context.Context, words model.Ask) error {
	return a.Texts.ReadAhead(ctx, refs.AskTexts(words)...)
}

func (a *Asks) withDocuments('''))
ed('usecases/asking/open.go',('''	named := threads.PeopleIn(ask.Question, a.Origins)
''','''	if err := a.readAhead(ctx, model.Ask{Question: ask.Question, Options: ask.Options}); err != nil {
		return Written{}, err
	}
	named := threads.PeopleIn(ask.Question, a.Origins)
'''))
ed('usecases/asking/endings.go',('''	var dismissed Dismissal
	named := answer.Named(a.Origins)
''','''	var dismissed Dismissal
	if err := a.readAhead(ctx, model.Ask{Answer: &model.AskAnswer{Selected: answer.Selected, Text: answer.Text}}); err != nil {
		return Written{}, err
	}
	named := answer.Named(a.Origins)
'''))
ed('usecases/asking/reword.go',('''	var event *model.Event
	var lock store.OwnerLock
	committed, err := a.withDocuments(ctx, a.holding(askID, ToReword''','''	var event *model.Event
	wording := edit.of(asks.Ask{})
	if err := a.readAhead(ctx, model.Ask{Question: wording.Question, Options: wording.Options}); err != nil {
		return Reworded{}, err
	}
	var lock store.OwnerLock
	committed, err := a.withDocuments(ctx, a.holding(askID, ToReword'''))
ed('refs/ask_blocks.go',('func (t AskText) PartLinks(','''// AskTexts is each text that the index of ask, or of an ask whose words ask holds, can read references
// in.
func AskTexts(ask model.Ask) []string {
	return append(AskIndexedText(ask, false).partLinks(AskParts(ask)), AskIndexedText(ask, true).answer)
}

func (t AskText) PartLinks('''))
ed('api/issues/priorities.go',
('''	cited := make([][]string, len(rows))
''','''	descriptions := make([]string, len(rows))
	for index, row := range rows {
		descriptions[index] = row.Description
	}
	places, err := s.Deps.Texts.Places(r.Context(), doctext.Whole, descriptions...)
	if err != nil {
		s.Log().Warn("dispatch: the priorities read names no reference, since nothing read the descriptions", "error", err)
		return
	}
	cited := make([][]string, len(rows))
'''),
('descriptionReferences(rows[index].Description, s.Deps.Origins)','descriptionReferences(rows[index].Description, s.Deps.Origins, places[index].Code)'),
('\terr := core.ErrNoAdmittedCaller\n','\terr = core.ErrNoAdmittedCaller\n'),
('func descriptionReferences(description string, origins text.Origins) ([]string, error) {\n\tlocated, err := mentions.Mentions(','func descriptionReferences(description string, origins text.Origins, code []text.CodeRange) ([]string, error) {\n\tlocated, err := mentions.Mentions('),
('\t\tif mention.InCode {\n','\t\tif text.InCode(code, mention.Offset) {\n'))
s=open(D+'api/issues/priorities.go').read(); k='\t"github.com/sjawhar/envoy/internal/dispatch/displaymodel"\n'; assert k in s; s=s.replace(k,k+IM); open(D+'api/issues/priorities.go','w').write(s)
# tests
ed('refs/scope_questions_cost_test.go',
('''			if change.reachesAny(texts, text.Origins{}) {
				t.Error("no option names''','''			if reached, err := change.reachesAny(t.Context(), nil, texts, text.Origins{}); err != nil || reached {
				t.Error("no option names'''),
('''			if !change.reachesAny(append(texts[:len(texts):len(texts)], "#q499"), text.Origins{}) {''','''			if reached, err := change.reachesAny(t.Context(), nil, append(texts[:len(texts):len(texts)], "#q499"), text.Origins{}); err != nil || !reached {'''),
('pairs := askPartPairs(','pairs, err := askPartPairs('),
('			if len(pairs) != 2 {\n				t.Errorf("the parts hold %d links, want the option\'s and the answer\'s: %#v", len(pairs), pairs)','			if err != nil || len(pairs) != 2 {\n				t.Errorf("the parts hold %d links (%v), want the option\'s and the answer\'s: %#v", len(pairs), err, pairs)'))
for p in ('refs/question_blocks_cache_test.go','refs/question_blocks_cache_hooks_test.go','refs/question_blocks_schema_install_test.go'):
    s=open(D+p).read(); n=s.count('cache.versionBlocks('); s=s.replace('cache.versionBlocks(','cache.versionBlocks(t.Context(), '); print(p,n); open(D+p,'w').write(s)
ed('refs/question_blocks_cache_hooks_test.go',('		QueueQuestionMap(ctx, batch, alice, doc, cache, &meta)\n','		if err := QueueQuestionMap(ctx, batch, alice, doc, cache, &meta); err != nil {\n\t\t\tt.Fatal(err)\n\t\t}\n'))
