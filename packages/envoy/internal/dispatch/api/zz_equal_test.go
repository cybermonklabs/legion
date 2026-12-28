package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func TestZZEqual(t *testing.T) {
	w := newZZWorld(t)
	r := newZZReader(w)
	r.turns = 0
	sessions := w.texts(`select distinct corpus.session(n) from generate_series(1, 12) n`)
	asks := w.texts(`select a.id::text from public.asks a where a.issue_key = $1 limit 5`, w.key)
	posts := w.texts(`select id::text from public.messages where target is not null order by md5(id::text) limit 40`)
	busy := w.texts(`select issue_key from public.comments where issue_key is not null group by 1 order by count(*) desc limit 12`)
	w.index(`create index events_comment_receipts on public.events ((payload->>'comment_id'), id desc) where type = 'comment.delivery'`)
	w.index(`create index events_message_receipts on public.events ((payload->>'message_id'), id desc) where type = 'message.delivery'`)
	targets := slices.Concat([]string{"/api/v1/issues/" + w.key + "/messages", "/api/v1/agents/" + w.session + "/answers"},
		zzEach("/api/v1/issues/", busy, "/comments"), zzEach("/api/v1/issues/", busy, ""), zzEach("/api/v1/agents/", sessions, "/answers"),
		zzEach("/api/v1/asks/", asks, ""), zzEach("/api/v1/messages/", posts, ""))
	base, answered := map[string]string{}, 0
	asof.ZZSet(0)
	for _, at := range w.times {
		for _, target := range targets {
			took, answer := r.serve(target, at.at)
			base[at.name+target] = answer
			if len(answer) > 100 {
				answered++
			}
			if took.Seconds() > 60 {
				fmt.Printf("ZZSLOW %s %s %.0f s\n", at.name, target, took.Seconds())
			}
		}
		w.stage("today's answers at " + at.name)
	}
	fmt.Printf("ZZEQUAL %d answers of today, %d longer than 100 bytes\n", len(base), answered)
	for _, trial := range []struct {
		name string
		mask int64
	}{
		{"receipts", asof.ZZReceipts | asof.ZZMessages},
		{"receipts, one session's", asof.ZZReceipts | asof.ZZMessages | asof.ZZSession},
		{"edit lookup in the column", asof.ZZRewrite},
		{"a count of its own", asof.ZZCount},
		{"all of them", asof.ZZReceipts | asof.ZZMessages | asof.ZZSession | asof.ZZRewrite | asof.ZZCount},
	} {
		asof.ZZSet(trial.mask)
		different := 0
		for _, at := range w.times {
			for _, target := range targets {
				if _, answer := r.serve(target, at.at); answer != base[at.name+target] {
					different++
					fmt.Printf("ZZDIFFERENT %s %s %s: %d bytes, today %d\n", trial.name, at.name, target, len(answer), len(base[at.name+target]))
				}
			}
		}
		fmt.Printf("ZZEQUAL %-28s %d of %d differ\n", trial.name, different, len(base))
	}
}
