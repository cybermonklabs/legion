import os,re
R=os.environ['TMPDIR']+'/r4/packages/envoy/'; D=R+'internal/dispatch/'
def ed(p,*reps):
    s=open(D+p).read()
    for a,b,*n in reps:
        n=n[0] if n else 1; c=s.count(a)
        assert c==n,(p,a[:100],c)
        s=s.replace(a,b)
    open(D+p,'w').write(s)
# mentions
ed('text/mentions/mentions.go',
('func Mentions(body string, origins text.Origins, r Resolver) ([]text.Located, error) {\n','''// Code answers the ranges of a text that are code.
type Code func() ([]text.CodeRange, error)

// Mentions is MentionsByCode with the code that the server's Go reader finds.
func Mentions(body string, origins text.Origins, r Resolver) ([]text.Located, error) {
	return MentionsByCode(body, origins, r, nil)
}

// MentionsByCode is the references of body. It asks code only for a bare key or a `#id` that leads
// somewhere, and passes its error on. The InCode of an address is the Go reader's: an address is a
// reference in code too (text.Indexed).
func MentionsByCode(body string, origins text.Origins, r Resolver, code Code) ([]text.Located, error) {
'''),
('\tlocated, code := text.ExtractSpans(body, origins, spans, true)\n\tif r == nil','\tlocated, ranges := text.ExtractSpans(body, origins, spans, true)\n\tif r == nil'),
('''					Ref:    text.Ref{Kind: "issue", IssueKey: item.key, ID: item.key},
					Offset: item.offset,
					InCode: text.InCode(code, item.offset),
''','''					Ref:    text.Ref{Kind: "issue", IssueKey: item.key, ID: item.key},
					Offset: item.offset,
'''),
('''			resolved = append(resolved, text.Located{
				Ref:    ref,
				Offset: item.offset,
				InCode: text.InCode(code, item.offset),
			})
''','''			resolved = append(resolved, text.Located{Ref: ref, Offset: item.offset})
'''),
('''	if len(resolved) == 0 {
		return located, nil
	}
''','''	if len(resolved) == 0 {
		return located, nil
	}
	if code != nil {
		var err error
		if ranges, err = code(); err != nil {
			return nil, err
		}
	}
	for index := range resolved {
		resolved[index].InCode = text.InCode(ranges, resolved[index].Offset)
	}
'''),
('''// CitesQuestion says whether body writes a `#id`, outside code, that leads to one of questions, or would
// if that question had no other beside it: a short name that two of them begin with counts, though it
// leads to neither.
func CitesQuestion(body string, origins text.Origins, questions Questions) bool {
	if questions.Len() == 0 {
		return false
	}
''','''// CitesQuestion is CitesQuestionByCode with the code that the server's Go reader finds.
func CitesQuestion(body string, origins text.Origins, questions Questions) bool {
	cites, _ := CitesQuestionByCode(body, origins, questions, nil)
	return cites
}

// CitesQuestionByCode says whether body writes a `#id`, outside code, that leads to one of questions, or
// would if that question had no other beside it: a short name that two of them begin with counts, though
// it leads to neither. It asks code only where body writes such a `#id`, and passes its error on.
func CitesQuestionByCode(body string, origins text.Origins, questions Questions, code Code) (bool, error) {
	if questions.Len() == 0 {
		return false, nil
	}
'''),
('\tif !hasID {\n\t\treturn false\n\t}\n','\tif !hasID {\n\t\treturn false, nil\n\t}\n'),
('\tif len(cited) == 0 {\n\t\treturn false\n\t}\n\t_, code := text.ExtractSpans(body, origins, spans, true)\n\treturn slices.ContainsFunc(cited, func(item bareMention) bool { return !text.InCode(code, item.offset) })\n',
'''	if len(cited) == 0 {
		return false, nil
	}
	if code == nil {
		code = func() ([]text.CodeRange, error) {
			_, ranges := text.ExtractSpans(body, origins, spans, true)
			return ranges, nil
		}
	}
	ranges, err := code()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(cited, func(item bareMention) bool { return !text.InCode(ranges, item.offset) }), nil
'''),
('// BareIssueKeys is each key','''// WritesBare says whether body writes a bare key or a `#id`, which decides whether a reader of its
// references can need its code.
func WritesBare(body string) bool {
	candidates, _, _ := bareCandidates(body, text.ReferenceSpans(body))
	return len(candidates) > 0
}

// BareIssueKeys is each key'''))
# doctext
ed('doctext/texts.go',
('func divisions(','''// Questions answers the question blocks of each of texts, which are whole documents. An error is that of
// Codec.Places.
func (t *Texts) Questions(ctx context.Context, texts ...string) ([][]pmdoc.QuestionBlock, error) {
	return ask(ctx, t, "questions", Whole, texts, questionBlocks)
}

// Code is what mentions.MentionsByCode asks for the code of body, a whole text. A nil Texts leaves body
// to the Go reader.
func (t *Texts) Code(ctx context.Context, body string) mentions.Code {
	if t == nil {
		return nil
	}
	return func() ([]text.CodeRange, error) {
		places, err := t.Places(ctx, Whole, body)
		if err != nil {
			return nil, err
		}
		return places[0].Code, nil
	}
}

// ReadAhead reads what the references of each of bodies can ask for, so that a write that calls it before
// its transaction opens asks the Codec nothing inside it. An error is that of Codec.Places.
func (t *Texts) ReadAhead(ctx context.Context, bodies ...string) error {
	if t == nil {
		return nil
	}
	_, err := t.Places(ctx, Whole, slices.DeleteFunc(slices.Clone(bodies), func(body string) bool { return !mentions.WritesBare(body) })...)
	return err
}

func questionBlocks(codec Codec, ctx context.Context, pieces []Piece) ([][]pmdoc.QuestionBlock, error) {
	places, err := codec.Places(ctx, pieces)
	if err != nil {
		return nil, err
	}
	questions := make([][]pmdoc.QuestionBlock, len(places))
	for index, found := range places {
		questions[index] = found.Questions
	}
	return questions, nil
}

func divisions('''),
('\t"fmt"\n\n','\t"fmt"\n\t"slices"\n\n'),
('\t"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n','\t"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n\t"github.com/sjawhar/envoy/internal/dispatch/text"\n\t"github.com/sjawhar/envoy/internal/dispatch/text/mentions"\n'))
# resolver
ed('refs/resolver.go',
('\tasked     bool\n','\tasked     bool\n\ttexts     *doctext.Texts\n'),
('func (r *Reader) writtenBy(','''// ReadingWith is r for a source whose text texts reads (Reader.Read).
func (r *Reader) ReadingWith(texts *doctext.Texts) *Reader {
	r.source.texts = texts
	return r
}

func (r *Reader) writtenBy('''),
('// DocumentIndexed is the mentions of','''// Read is the references that the index of a comment or a question holds of its text body, or of a part
// of it. Its error is that of the code that reads the text, so the caller stores nothing. The text of a
// document it reads as Mentions does.
func (r *Reader) Read(body string) ([]text.Located, error) {
	if r.kind == "artifact" {
		return r.Mentions(body), nil
	}
	located, err := mentions.MentionsByCode(body, r.origins, r, r.source.texts.Code(r.ctx, body))
	if err != nil {
		return nil, fmt.Errorf("read the references of %s %s: %w", r.kind, r.id, err)
	}
	return text.Indexed(located), nil
}

// DocumentIndexed is the mentions of'''),
('''	questions, err := questionMap(r.ctx, r.q, document, defaultQuestionBlocksCache)
	if err != nil {
''','''	questions, err := questionMap(r.ctx, r.q, document, defaultQuestionBlocksCache.ReadingWith(source.texts))
	if errors.Is(err, doctext.ErrNoAnswer) {
		source.asked = false
		return mentions.Questions{}, err
	}
	if err != nil {
'''),
('\t"encoding/json"\n','\t"encoding/json"\n\t"errors"\n'),
('\t"github.com/sjawhar/envoy/internal/dispatch/model"\n','\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n\t"github.com/sjawhar/envoy/internal/dispatch/model"\n'))
# question cache
p='refs/question_blocks_cache.go'
ed(p,
('type QuestionBlocksCache struct {\n','''// QuestionBlocksCache reads the question blocks of stored versions and keeps them.
type QuestionBlocksCache struct {
	*keptQuestionBlocks
	texts *doctext.Texts
}

type keptQuestionBlocks struct {
'''),
('''	return &QuestionBlocksCache{
		docs: map[string]map[int32]cachedVersionBlocks{}, recency: list.New(), bound: questionBlocksCacheBytes,
	}
}
''','''	return &QuestionBlocksCache{keptQuestionBlocks: &keptQuestionBlocks{
		docs: map[string]map[int32]cachedVersionBlocks{}, recency: list.New(), bound: questionBlocksCacheBytes,
	}}
}

// ReadingWith is a view of c, over what c keeps, that reads a version with texts.
func (c *QuestionBlocksCache) ReadingWith(texts *doctext.Texts) *QuestionBlocksCache {
	return &QuestionBlocksCache{keptQuestionBlocks: c.keptQuestionBlocks, texts: texts}
}

func (c *QuestionBlocksCache) questionsOf(ctx context.Context, markdown string) ([]pmdoc.QuestionBlock, error) {
	c.testHooks.beforeParse()
	read, err := c.texts.Questions(ctx, markdown)
	if err != nil {
		return nil, err
	}
	return read[0], nil
}
'''),
('versionBlocks(doc string, number','versionBlocks(ctx context.Context, doc string, number'),
('''		c.testHooks.beforeParse()
		schema := pmdoc.ServedSchema()
		blocks := pmdoc.QuestionBlocks(*markdown)
''','''		schema := pmdoc.ServedSchema()
		blocks, err := c.questionsOf(ctx, *markdown)
		if err != nil {
			return nil, fmt.Errorf("read the questions of version %d of document %s: %w", number, doc, err)
		}
'''),
('import (\n\t"container/list"\n','import (\n\t"container/list"\n\t"context"\n'),
('\t"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n','\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n\t"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n'))
ed('refs/question_map.go',
('''	read, send := documentQuestionsStatement(ctx, q, &who, doc, cache, credential)
	if !send {
		return QuestionMapMeta{}, model.Viewer{}, nil
	}
''','''	read, send, err := documentQuestionsStatement(ctx, q, &who, doc, cache, credential)
	if err != nil || !send {
		return QuestionMapMeta{}, model.Viewer{}, err
	}
'''),
('''cache *QuestionBlocksCache, meta *QuestionMapMeta) {
	read, send := documentQuestionsStatement(ctx, nil, &who, doc, cache, nil)
	if !send {
		*meta = QuestionMapMeta{}
		return
	}
''','''cache *QuestionBlocksCache, meta *QuestionMapMeta) error {
	read, send, err := documentQuestionsStatement(ctx, nil, &who, doc, cache, nil)
	if err != nil || !send {
		*meta = QuestionMapMeta{}
		return err
	}
'''),
('''		*meta, err = read.scan(row)
		return err
	})
}

// QueueQuestionMapCopies''','''		*meta, err = read.scan(row)
		return err
	})
	return nil
}

// QueueQuestionMapCopies'''),
('''	read, send := documentQuestionsStatement(ctx, q, who, doc, cache, nil)
	if !send {
		return QuestionMapMeta{}, nil
	}
''','''	read, send, err := documentQuestionsStatement(ctx, q, who, doc, cache, nil)
	if err != nil || !send {
		return QuestionMapMeta{}, err
	}
'''),
('type documentQuestionsRead struct {\n','type documentQuestionsRead struct {\n\tctx           context.Context\n'),
('credential []byte) (documentQuestionsRead, bool) {','credential []byte) (documentQuestionsRead, bool, error) {'),
('\tcache = cache.testHooks.aroundRead(cache)\n\tread := documentQuestionsRead{who:','\tcache = cache.testHooks.aroundRead(cache).ReadingWith(cache.texts)\n\tread := documentQuestionsRead{ctx: ctx, who:'),
('''		cache.testHooks.beforeParse()
		if read.blocks = pmdoc.QuestionBlocks(markdown); len(read.blocks) == 0 {
			return documentQuestionsRead{}, false
		}
''','''		var err error
		if read.blocks, err = cache.questionsOf(ctx, markdown); err != nil || len(read.blocks) == 0 {
			return documentQuestionsRead{}, false, err
		}
'''),
('\t\t) cp`, args.values)\n\treturn read, true\n','\t\t) cp`, args.values)\n\treturn read, true, nil\n'),
('r.cache.versionBlocks(r.cacheKey,','r.cache.versionBlocks(r.ctx, r.cacheKey,'))
s=open(D+'refs/question_map.go').read()
ed('api/graph/references.go',('''		refs.QueueQuestionMap(ctx, first, who, scope.Document, s.QuestionBlocksCache, &mapMeta)
''','''		if err := refs.QueueQuestionMap(ctx, first, who, scope.Document, s.QuestionBlocksCache, &mapMeta); err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
'''))
ed('api/graph/server_questions_state.go',('refs.DefaultQuestionBlocksCache()','refs.DefaultQuestionBlocksCache().ReadingWith(s.Deps.Texts)'))
# scope
ed('refs/scope_questions.go',
('func ReadScopeChange(ctx context.Context, q store.Queryer, doc string)','func ReadScopeChange(ctx context.Context, q store.Queryer, texts *doctext.Texts, doc string)'),
('questionMap(ctx, q, doc, defaultQuestionBlocksCache)','questionMap(ctx, q, doc, defaultQuestionBlocksCache.ReadingWith(texts))'),
('noteDifferencesBetween(ctx, q, changed,','noteDifferencesBetween(ctx, q, texts, changed,'),
('func noteDifferencesBetween(ctx context.Context, q store.Queryer, changed','func noteDifferencesBetween(ctx context.Context, q store.Queryer, texts *doctext.Texts, changed'),
('''	var before map[string]string
	for _, number := range numbers {
		if stored[number].File {
			continue
		}
		declared := map[string]string{}
		for _, block := range pmdoc.QuestionBlocks(stored[number].Text) {
''','''	var documents []string
	for _, number := range numbers {
		if !stored[number].File {
			documents = append(documents, stored[number].Text)
		}
	}
	questions, err := texts.Questions(ctx, documents...)
	if err != nil {
		return "", fmt.Errorf("read the questions of versions %d to %d of document %s: %w", first, last, doc, err)
	}
	var before map[string]string
	for _, blocks := range questions {
		declared := map[string]string{}
		for _, block := range blocks {
'''),
('Reaches(ctx context.Context, q store.Queryer, kind,','Reaches(ctx context.Context, q store.Queryer, texts *doctext.Texts, kind,'),
('''		texts, err := askLinkTexts(ctx, q, id)
		return c.reachesAny(texts, origins), err
	}
	body, _, _, err := sourceText(ctx, q, kind, id)
	return c.reachesAny([]string{body}, origins), err
''','''		linked, err := askLinkTexts(ctx, q, id)
		if err != nil {
			return false, err
		}
		return c.reachesAny(ctx, texts, linked, origins)
	}
	body, _, _, err := sourceText(ctx, q, kind, id)
	if err != nil {
		return false, err
	}
	return c.reachesAny(ctx, texts, []string{body}, origins)
'''),
('''func (c ScopeChange) reachesAny(texts []string, origins text.Origins) bool {
	return slices.ContainsFunc(texts, func(body string) bool {
		if c.WholeBecause != "" {
			return holdsQuestionCandidate(body, origins)
		}
		return mentions.CitesQuestion(body, origins, c.changed)
	})
}
''','''func (c ScopeChange) reachesAny(ctx context.Context, texts *doctext.Texts, bodies []string, origins text.Origins) (bool, error) {
	if c.WholeBecause != "" {
		return slices.ContainsFunc(bodies, func(body string) bool { return holdsQuestionCandidate(body, origins) }), nil
	}
	for _, body := range bodies {
		if cites, err := mentions.CitesQuestionByCode(body, origins, c.changed, texts.Code(ctx, body)); err != nil || cites {
			return cites, err
		}
	}
	return false, nil
}
'''))
s=open(D+'refs/scope_questions.go').read()
if 'pmdoc.' not in s.replace('dispatch/pmdoc"',''): s=s.replace('\t"github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n','')
i=s.index('\t"github.com/sjawhar/envoy/internal/dispatch/'); s=s[:i]+'\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n'+s[i:]
open(D+'refs/scope_questions.go','w').write(s)
ed('docs/scope.go',('refs.ReadScopeChange(ctx, s.store.Pool, source.ID)','refs.ReadScopeChange(ctx, s.store.Pool, s.texts, source.ID)'),('change.Reaches(ctx, s.store.Pool, source.Kind','change.Reaches(ctx, s.store.Pool, s.texts, source.Kind'))
# rebuild
ed('refs/rebuild.go',
('\tresolve := NewReader(ctx, tx, writer, kind, id, origins)\n\tlocated := resolve.Mentions(body)\n','''	resolve := NewReader(ctx, tx, writer, kind, id, origins).ReadingWith(texts)
	located, err := resolve.Read(body)
	if err != nil {
		return reindexPlan{}, err
	}
'''),
('change.Reaches(ctx, pool, kind','change.Reaches(ctx, pool, texts, kind'),
('''	if !change.reachesAny(linked, origins) {
		return false, nil
	}
''','''	if reached, err := change.reachesAny(ctx, texts, linked, origins); err != nil || !reached {
		return false, err
	}
'''))
ed('refs/reply_blocks.go',
('planAskIfOwed(ctx, q, itemID, origins)','planAskIfOwed(ctx, q, texts, itemID, origins)'),
('\t\tlocated = NewReader(ctx, q, writer, string(kind), itemID, origins).Mentions(body)\n','''		if located, err = NewReader(ctx, q, writer, string(kind), itemID, origins).ReadingWith(texts).Read(body); err != nil {
			return ItemRepair{}, err
		}
'''))
ed('refs/ask_blocks.go',
('indexed AskText, r, answered *Reader) []blockPair {','indexed AskText, r, answered *Reader) ([]blockPair, error) {'),
('''		located := reader.Mentions(texts[index])
		if len(located) == 0 {
''','''		located, err := reader.Read(texts[index])
		if err != nil {
			return nil, err
		}
		if len(located) == 0 {
'''),
('''		pairs = append(pairs, blockPairs(everyBlock(node), located, nil)...)
	}
	return pairs
}''','''		pairs = append(pairs, blockPairs(everyBlock(node), located, nil)...)
	}
	return pairs, nil
}'''),
('pairs: func(next []itemblocks.Block, ids []string) []blockPair {','pairs: func(next []itemblocks.Block, ids []string) ([]blockPair, error) {'),
('func planAskIfOwed(ctx context.Context, q store.Queryer, askID','func planAskIfOwed(ctx context.Context, q store.Queryer, texts *doctext.Texts, askID'),
('resolve := NewReader(ctx, q, writer, string(ItemAsk), askID, origins)','resolve := NewReader(ctx, q, writer, string(ItemAsk), askID, origins).ReadingWith(texts)'),
('''	found := text.Refs(resolve.Mentions(indexed.Question))
''','''	located, err := resolve.Read(indexed.Question)
	if err != nil {
		return ItemRepair{}, err
	}
	found := text.Refs(located)
'''))
s=open(D+'refs/ask_blocks.go').read(); i=s.index('\t"github.com/sjawhar/envoy/internal/dispatch/'); s=s[:i]+'\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n'+s[i:]; open(D+'refs/ask_blocks.go','w').write(s)
ed('refs/item_blocks.go',
('pairs   func(next []itemblocks.Block, ids []string) []blockPair','pairs   func(next []itemblocks.Block, ids []string) ([]blockPair, error)'),
('''		pairs: func(next []itemblocks.Block, ids []string) []blockPair {
			return itemBlockPairs(next, ids, located)
''','''		pairs: func(next []itemblocks.Block, ids []string) ([]blockPair, error) {
			return itemBlockPairs(next, ids, located), nil
'''),
('\tindexing.pairs = source.pairs(next, ids)\n','\tif indexing.pairs, err = source.pairs(next, ids); err != nil {\n\t\treturn ItemIndexing{}, err\n\t}\n'))
# asks
ed('asks/unsent.go',('func (u *Unsent) held() bool {','''// ReadingWith is u, whose asks' texts texts reads.
func (u *Unsent) ReadingWith(texts *doctext.Texts) *Unsent {
	u.texts = texts
	return u
}

func (u *Unsent) held() bool {'''))
ed('asks/links.go',
('reader := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, u.origins, pending)','reader := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, u.origins, pending).ReadingWith(u.texts)'),
('\tfound := text.Refs(reader.Mentions(indexed.Question))\n','''	located, err := reader.Read(indexed.Question)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	found := text.Refs(located)
'''),
('reader := refs.NewReader(ctx, u.writes.Tx(), ask.Author, "ask", ask.ID, u.origins)','reader := refs.NewReader(ctx, u.writes.Tx(), ask.Author, "ask", ask.ID, u.origins).ReadingWith(u.texts)'),
('''	question, fromIndex, err := u.planReferences(ctx, ask.ID, text.Refs(reader.Mentions(indexed.Question)), &at, stored, read)
''','''	located, err := reader.Read(indexed.Question)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	question, fromIndex, err := u.planReferences(ctx, ask.ID, text.Refs(located), &at, stored, read)
'''))
ed('docs/ledger.go',
('\tvar origins text.Origins\n\tif l.service != nil {\n\t\torigins = l.service.origins\n\t}\n\tl.writes, l.Asks = writes, asks.NewUnsent(writes, origins)\n',
 '\tvar origins text.Origins\n\tvar texts *doctext.Texts\n\tif l.service != nil {\n\t\torigins, texts = l.service.origins, l.service.texts\n\t}\n\tl.writes, l.Asks = writes, asks.NewUnsent(writes, origins).ReadingWith(texts)\n'))
ed('usecases/asking/asks.go',('asks.NewUnsent(writes, a.Origins)','asks.NewUnsent(writes, a.Origins).ReadingWith(a.Texts)'),('\tOrigins   text.Origins\n','\tOrigins   text.Origins\n\tTexts     *doctext.Texts\n'))
ed('usecases/asking/run.go',('asks.NewUnsent(writequeue.New(tx, writequeue.Hooks{}), a.Origins)','asks.NewUnsent(writequeue.New(tx, writequeue.Hooks{}), a.Origins).ReadingWith(a.Texts)'))
ed('api/conversations/comment_delivery_reply.go',('asks.NewUnsent(writes, s.Deps.Origins)','asks.NewUnsent(writes, s.Deps.Origins).ReadingWith(s.Deps.Texts)'))
ed('api/core/write_queue.go',('''		located = refs.NewReaderInScope(ctx, tx, writer, string(kind), itemID, s.Deps.Origins, document).Mentions(body)
''','''		reader := refs.NewReaderInScope(ctx, tx, writer, string(kind), itemID, s.Deps.Origins, document).ReadingWith(s.Deps.Texts)
		if located, err = reader.Read(body); err != nil {
			return model.ReferenceChanges{}, nil, err
		}
'''))
ed('api/core/server.go',('''		return Errorf(apicode.CapExceeded, "%s", err)
	}
	return err
}
''','''		return Errorf(apicode.CapExceeded, "%s", err)
	case err != nil:
		return err
	}
	return s.Deps.Texts.ReadAhead(ctx, body)
}
'''))
