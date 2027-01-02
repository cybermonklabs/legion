package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	mixKindComment     = "comment"
	mixKindReply       = "reply"
	mixKindAskReply    = "reply to a question"
	mixKindAnchored    = "anchored comment"
	mixKindSuggestion  = "suggestion"
	mixKindCommentEdit = "comment edit"
	mixNoSuggestion    = "the replay makes no replacement text for a suggestion"
	mixQuoteWords      = 8
	mixPlainLink       = "https://example.com/"
)

type mixDayComment struct {
	body     string
	targets  int
	delivery string
}

func (l *mixWeighedLoad) comments(ctx context.Context) (mixKindDraw, error) {
	kinds, texts, err := l.dayComments(ctx, evCommentCreated, `case when c.suggestion is not null then '`+mixKindSuggestion+`'
		when c.ask_id is not null then '`+mixKindAskReply+`' when c.reply_to is not null then '`+mixKindReply+`'
		when c.anchor is not null then '`+mixKindAnchored+`' else '`+mixKindComment+`' end`)
	if err != nil {
		return nil, err
	}
	l.weights.commentTexts = texts
	written := func(where string) string { return `made` + mixLookUp("comments", "c", `c.id = made.id and `+where) }
	for _, kind := range kinds {
		var named string
		switch kind.name {
		case mixKindReply:
			named = `select distinct root.issue_key as key, root.id::text as pick, root.created_at as at from ` + written(`c.ask_id is null`) +
				mixLookUp("comments", "root", `root.id = coalesce(c.reply_to, c.id) and root.issue_key = c.issue_key and root.ask_id is null and root.deleted_at is null`)
		case mixKindAskReply:
			named = `select distinct k.issue_key as key, k.id::text as pick, k.created_at as at from ` + written(`c.ask_id is not null`) +
				mixLookUp("asks", "k", `k.id = c.ask_id and k.issue_key = c.issue_key`)
		case mixKindAnchored:
			named = `select a.issue_key as key, a.id::text as pick, a.created_at as at
				from (select distinct c.issue_key, (c.anchor->>'artifact_id')::uuid as id from ` + written(`c.anchor is not null`) + `) anchored` +
				mixLookUp("artifacts", "a", `a.id = anchored.id and a.issue_key = anchored.issue_key and `+mixLiveDocument)
		case mixKindSuggestion:
			kind.notSent = mixNoSuggestion
			continue
		default:
			continue
		}
		if err := l.targets(ctx, kind, mixTargetSpec{hole: "key", decode: decodePicks, held: `with ` + l.dayIDs(evCommentCreated, "id", "") + `
			select q.key, '', '', q.picks from (select q.key, ` + mixPicksOf + ` as picks from (` + named + `) q group by q.key) q` +
			mixLookUp("issues", "i", `i.key = q.key and `+mixSharedTokenIssue)}); err != nil {
			return nil, err
		}
	}
	return kinds, nil
}

func (l *mixWeighedLoad) commentEdits(ctx context.Context) (mixKindDraw, error) {
	kinds, _, err := l.dayComments(ctx, evCommentEdited, `'`+mixKindCommentEdit+`'`)
	return kinds, err
}

func (l *mixWeighedLoad) dayComments(ctx context.Context, event, kindOf string) (kinds mixKindDraw, held int, err error) {
	rows, err := l.conn.Query(ctx, `with `+l.dayIDs(event, "id", "")+`,
		day as materialized (select c.id, `+kindOf+` as kind from made`+mixLookUp("comments", "c", `c.id = made.id and c.deleted_at is null and c.issue_key is not null`)+`),
		drawn as (select id, kind, count(*) over (partition by kind) as n, row_number() over (partition by kind order by md5(id::text)) as o from day)
		select d.kind, d.n, c.body, coalesce((select jsonb_agg(m.target order by m.target) from public.comment_mentions m where m.comment_id = c.id), '[]')::text,
			coalesce((select min(m.delivery) from public.comment_mentions m where m.comment_id = c.id), '')
		from drawn d join public.comments c on c.id = d.id where d.o <= $1 order by d.o, d.kind`, mixKindRowLimit)
	if err != nil {
		return nil, 0, fmt.Errorf("the day's comments: %w", err)
	}
	texts := map[string][]mixDayComment{}
	days := map[string]int64{}
	size := 0
	var kind, body, mentions, delivery string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &n, &body, &mentions, &delivery}, func() error {
		days[kind] = n
		if size+len(body) > mixKindTextBytes {
			return nil
		}
		size += len(body)
		held++
		var targets []string
		if err := json.Unmarshal([]byte(mentions), &targets); err != nil {
			return fmt.Errorf("the targets %.200q of a comment: %w", mentions, err)
		}
		texts[kind] = append(texts[kind], mixDayComment{body: body, targets: mixTargetsBesideLinks(body, targets), delivery: delivery})
		return nil
	}); err != nil {
		return nil, 0, fmt.Errorf("the day's comments: %w", err)
	}
	for _, name := range sortedKeys(days) {
		drawn := texts[name]
		k := &mixWeighedKind{name: name, day: days[name], write: func(d *mixDrawer, r *rand.Rand, in mixBodyIn, t mixTarget) any {
			return d.commentOf(r, in, name, drawn[r.IntN(len(drawn))], t)
		}}
		if len(drawn) == 0 {
			k.notSent = mixNoDayText
		}
		kinds = append(kinds, k)
	}
	return kinds, held, nil
}

func mixTargetsBesideLinks(body string, targets []string) int {
	linked := map[string]bool{}
	for _, ref := range dispatchtext.ExtractAt(body, dispatchtext.Origins{}) {
		if ref.IsParty() && !ref.InCode {
			linked[ref.Kind+":"+ref.ID] = true
		}
	}
	beside := 0
	for _, target := range targets {
		if !linked[target] {
			beside++
		}
	}
	return beside
}

type mixStandIns struct {
	sessions, people []string
	at               int
	given            map[string]string
	named            []string
}

func (d *mixDrawer) standIns(r *rand.Rand, writer string) *mixStandIns {
	in := &mixStandIns{people: d.s.pools.weights.people, at: r.IntN(1 << 20), given: map[string]string{}}
	for _, id := range d.s.registeredIDs(d.ids) {
		if id != writer {
			in.sessions = append(in.sessions, id)
		}
	}
	return in
}

func (in *mixStandIns) session() string {
	if len(in.named) >= min(len(in.sessions), contracts.MaxCommentMentions) {
		return ""
	}
	id := in.sessions[(in.at+len(in.named))%len(in.sessions)]
	in.named = append(in.named, id)
	return id
}

func mixPartyLink(kind, id string) string {
	if kind == "session" {
		kind = "agent"
	}
	return "dispatch://" + kind + "/" + id
}

func (in *mixStandIns) link(ref dispatchtext.Ref) string {
	key := ref.Kind + ":" + ref.ID
	link, held := in.given[key]
	if held {
		return link
	}
	link = mixPlainLink
	if ref.Kind == "person" {
		if len(in.people) > 0 {
			link = mixPartyLink(ref.Kind, in.people[(in.at+len(in.given))%len(in.people)])
		}
	} else if id := in.session(); id != "" {
		link = mixPartyLink("session", id)
	}
	in.given[key] = link
	return link
}

func (in *mixStandIns) rewrite(body string) string {
	var b strings.Builder
	from := 0
	ends := map[int]int{}
	for _, span := range dispatchtext.ReferenceSpans(body) {
		ends[span[0]] = span[1]
	}
	for _, ref := range dispatchtext.ExtractAt(body, dispatchtext.Origins{}) {
		if !ref.IsParty() || ref.Offset < from {
			continue
		}
		end := ends[ref.Offset]
		if written := mixPartyLink(ref.Kind, ref.ID); strings.HasPrefix(body[ref.Offset:], written) {
			end = ref.Offset + len(written)
		}
		b.WriteString(body[from:ref.Offset])
		b.WriteString(in.link(ref.Ref))
		from = end
	}
	b.WriteString(body[from:])
	return b.String()
}

func (d *mixDrawer) commentOf(r *rand.Rand, in mixBodyIn, kind string, c mixDayComment, t mixTarget) any {
	stand := d.standIns(r, in.session)
	body := map[string]any{"body": in.marker + "\n\n" + stand.rewrite(c.body)}
	if kind == mixKindCommentEdit {
		return mixActor(body, in.session)
	}
	var mentions []map[string]any
	for range c.targets {
		if id := stand.session(); id != "" {
			mentions = append(mentions, map[string]any{"target": "session:" + id})
		}
	}
	if len(mentions) > 0 {
		body["mentions"] = mentions
	}
	if c.delivery != "" && len(stand.named) > 0 {
		body["delivery"] = c.delivery
	}
	switch kind {
	case mixKindReply:
		body["reply_to"] = t.picked(r)
	case mixKindAskReply:
		body["ask_id"] = t.picked(r)
	case mixKindAnchored:
		if d.s.edits == nil {
			return nil
		}
		return &mixAnchoredComment{walks: d.s.edits, document: t.picked(r), at: r.Uint64(), body: mixActor(body, in.session),
			unsent: func() { d.s.unsentKind(mixCommentRoute, mixKindAnchored) }}
	}
	return mixActor(body, in.session)
}

func (s *mixSetup) unsentKind(mount, name string) {
	for _, kind := range s.pools.weights.of(mount) {
		if kind.name == name {
			kind.unsent.Add(1)
		}
	}
}

type mixAnchoredComment struct {
	walks    *mixEditWalks
	document string
	at       uint64
	body     map[string]any
	unsent   func()
}

func (c *mixAnchoredComment) write(ctx context.Context, call func(body any) callResult) (callResult, bool) {
	slot := c.walks.slot(c.document)
	slot.mu.Lock()
	defer slot.mu.Unlock()
	quote, err := c.walks.quote(ctx, c.document, c.at)
	if err != nil || quote == "" {
		c.unsent()
		return callResult{err: err}, false
	}
	body := maps.Clone(c.body)
	body["anchor"] = map[string]any{"artifact": c.document, "quote": quote, "occurrence": 0}
	return call(body), true
}

func (ws *mixEditWalks) quote(ctx context.Context, id string, at uint64) (string, error) {
	if err := ws.connect(ctx); err != nil {
		return "", err
	}
	var text *string
	if err := ws.pool.QueryRow(ctx, `select `+ws.form.TextOf("v")+` from public.artifact_versions v
		where v.artifact_id = $1::uuid order by v.number desc limit 1`, id).Scan(&text); err != nil {
		return "", err
	}
	if text == nil {
		return "", nil
	}
	return mixQuoteOf(*text, at)
}

func mixQuoteOf(text string, at uint64) (string, error) {
	tree, err := pmdoc.ParseRendering(text)
	if err != nil {
		return "", err
	}
	blocks := slices.Sorted(maps.Values(pmdoc.BlockText(tree)))
	r := rand.New(rand.NewPCG(at, at))
	r.Shuffle(len(blocks), func(i, j int) { blocks[i], blocks[j] = blocks[j], blocks[i] })
	first := 0
	for _, block := range blocks {
		words := strings.Fields(block)
		if len(words) == 0 {
			continue
		}
		start := r.IntN(max(1, len(words)-mixQuoteWords+1))
		quote := mixWordRun(block, words[start:min(len(words), start+mixQuoteWords)])
		if quote == "" {
			continue
		}
		if _, err := pmdoc.FindQuote(tree, quote, &first, nil); err == nil {
			return quote, nil
		}
	}
	return "", nil
}

func mixWordRun(block string, words []string) string {
	run := strings.Join(words, " ")
	if strings.Contains(block, run) {
		return run
	}
	return slices.MaxFunc(words, func(a, b string) int { return len(a) - len(b) })
}
