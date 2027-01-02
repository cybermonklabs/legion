package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	drawEventAfter mixQueryDraw = "{event_after}"
	drawEventLimit mixQueryDraw = "{event_limit}"
)

const mixIssueEventPage = "after=" + string(drawEventAfter) + "&limit=" + string(drawEventLimit)

const (
	mixEventPageLimit   = 200
	mixEventPagesOf     = 600
	mixEventPageSamples = 48
	mixAnswerGzipFrom   = 1024
)

const (
	mixEventBytesSQL = `(octet_length(e.payload::text) + octet_length(e.actor::text) + 200)`
	mixEventTextSQL  = `json_build_object('id', e.id, 'issue_key', e.issue_key, 'artifact_id', e.artifact_id, 'project', e.project_key, 'seq', e.seq,
		'type', e.type, 'actor', e.actor, 'notify', e.notify, 'created_at', e.created_at, 'payload', e.payload)::text`
)

type mixEventWant struct {
	key   string
	bytes int64
	plain float64
}

func (w mixEventWant) text(fit mixGzipFit) float64 {
	return max(1, fit.readPlain(w.plain).text(float64(w.bytes)))
}

type mixEventPage struct {
	after int64
	limit int
	bytes int64
}

const mixEventPageApart = ","

func (p mixEventPage) extra() string {
	return strconv.FormatInt(p.after, 10) + mixEventPageApart + strconv.Itoa(p.limit)
}

type mixGzipFit struct{ factor, power float64 }

func fitMixGzip(text, sent []float64) mixGzipFit {
	fit := mixGzipFit{factor: 1, power: 1}
	if len(text) == 0 {
		return fit
	}
	var x, y, xx, xy float64
	n := float64(len(text))
	for i := range text {
		lx, ly := math.Log(text[i]), math.Log(sent[i])
		x, y, xx, xy = x+lx/n, y+ly/n, xx+lx*lx/n, xy+lx*ly/n
	}
	if spread, slope := xx-x*x, xy-x*y; spread > 1e-6 && slope > 0 {
		fit.power = slope / spread
	}
	fit.factor = math.Exp(y - fit.power*x)
	return fit
}

func (f mixGzipFit) readPlain(share float64) mixGzipFit {
	return mixGzipFit{factor: math.Pow(f.factor, 1-share), power: share + f.power*(1-share)}
}

func (f mixGzipFit) sent(text float64) float64 {
	if text < mixAnswerGzipFrom {
		return text
	}
	return f.factor * math.Pow(text, f.power)
}

func (f mixGzipFit) text(sent float64) float64 {
	if text := math.Pow(sent/f.factor, 1/f.power); text >= mixAnswerGzipFrom {
		return text
	}
	return sent
}

func gzippedAnswerBytes(text string) (int64, error) {
	if len(text) < mixAnswerGzipFrom {
		return int64(len(text)), nil
	}
	var packed bytes.Buffer
	zw, err := gzip.NewWriterLevel(&packed, gzip.BestSpeed)
	if err != nil {
		return 0, err
	}
	if _, err := zw.Write([]byte(text)); err != nil {
		return 0, err
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	return int64(packed.Len()), nil
}

func readsEventPage(e *mixEntry) bool {
	return mixReadQueries[e.Method+" "+e.Route].uses(drawEventAfter)
}

func (s *mixSetup) eventWantOf(e *mixEntry, item *mixItem) mixEventWant {
	return mixEventWant{key: item.values[0], bytes: *item.bytes, plain: s.plainShare(e, item)}
}

func (s *mixSetup) eventWants() []mixEventWant {
	wanted := map[mixEventWant]bool{}
	for _, e := range s.itemEntries() {
		route := s.itemRoute(e)
		if route == nil || !readsEventPage(e) {
			continue
		}
		for i := range route.Items {
			if item := &route.Items[i]; item.bytes != nil && s.withinSpan(item.values[0]) {
				wanted[s.eventWantOf(e, item)] = true
			}
		}
	}
	return slices.SortedFunc(maps.Keys(wanted), func(a, b mixEventWant) int {
		return cmp.Or(cmp.Compare(a.bytes, b.bytes), strings.Compare(a.key, b.key), cmp.Compare(a.plain, b.plain))
	})
}

func sampleMixGzip(ctx context.Context, conn *pgx.Conn, wants []mixEventWant) (mixGzipFit, error) {
	lengths := []int{200, 100, 50, 20, 8, 3}
	keys, limits := make([]string, mixEventPageSamples), make([]int, mixEventPageSamples)
	for i := range keys {
		keys[i], limits[i] = wants[i*len(wants)/len(keys)].key, lengths[i%len(lengths)]
	}
	rows, err := conn.Query(ctx, `select page.bytes::float8, page.text from unnest($1::text[], $2::int[]) s(key, events)
		cross join lateral (select sum(e.bytes) as bytes, string_agg(e.text, ',') as text from (
			select `+mixEventBytesSQL+` as bytes, `+mixEventTextSQL+` as text from public.events e where e.issue_key = s.key order by e.seq desc limit s.events) e) page
		where page.bytes >= $3`, keys, limits, mixAnswerGzipFrom)
	if err != nil {
		return mixGzipFit{}, err
	}
	var texts, sents []float64
	var size float64
	var text string
	_, err = pgx.ForEachRow(rows, []any{&size, &text}, func() error {
		sent, err := gzippedAnswerBytes(text)
		texts, sents = append(texts, size), append(sents, float64(sent))
		return err
	})
	return fitMixGzip(texts, sents), err
}

func loadMixEventPages(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	wants := s.eventWants()
	if len(wants) == 0 {
		return nil
	}
	done := s.listing("the bytes of the issues' events")
	fit, err := sampleMixGzip(ctx, conn, wants)
	if err != nil {
		return fmt.Errorf("a sample of the issues' events: %w", err)
	}
	keys, texts := make([]string, len(wants)), make([]float64, len(wants))
	for i, want := range wants {
		keys[i], texts[i] = want.key, want.text(fit)
	}
	rows, err := conn.Query(ctx, `select distinct on (w.place) w.place, p.seq - 1, p.events, p.bytes::float8, p.newest
		from unnest($1::text[], $2::float8[]) with ordinality w(key, bytes, place)
		join (select e.issue_key, e.seq, count(*) over page as events, sum(e.bytes) over page as bytes, max(e.seq) over (partition by e.issue_key) as newest
			from (select e.issue_key, e.seq, `+mixEventBytesSQL+` as bytes
				from public.issues i join public.events e on e.issue_key = i.key and e.seq > i.last_seq - $3::int where i.key = any($1)) e
			window page as (partition by e.issue_key order by e.seq desc rows between $4::int - 1 preceding and current row)) p on p.issue_key = w.key
		order by w.place, abs(ln(p.bytes::float8) - ln(w.bytes)), p.seq desc`, keys, texts, mixEventPagesOf, mixEventPageLimit)
	if err != nil {
		return fmt.Errorf("the bytes of the issues' events: %w", err)
	}
	p.eventPages = make(map[mixEventWant]mixEventPage, len(wants))
	var place, after, newest int64
	var events int
	var size float64
	if _, err := pgx.ForEachRow(rows, []any{&place, &after, &events, &size, &newest}, func() error {
		want := wants[place-1]
		page := mixEventPage{after: after, limit: events, bytes: int64(fit.readPlain(want.plain).sent(size))}
		if want.bytes <= mixEmptyPollBytes {
			page = mixEventPage{after: newest, limit: mixEventPageLimit, bytes: want.bytes}
		}
		p.eventPages[want] = page
		return nil
	}); err != nil {
		return fmt.Errorf("the bytes of the issues' events: %w", err)
	}
	done(len(p.eventPages))
	return nil
}

func (s *mixSetup) eventPageOf(e *mixEntry, item mixItem) (mixEventPage, bool) {
	if item.bytes == nil || !readsEventPage(e) {
		return mixEventPage{}, false
	}
	page, ok := s.pools.eventPages[s.eventWantOf(e, &item)]
	return page, ok
}
