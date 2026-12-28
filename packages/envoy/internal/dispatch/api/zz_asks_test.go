package api

import (
	"fmt"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const zzDocumentAsks = `do $$
declare
  document uuid; other uuid; issue text; one record; block text; body text := 'A specification with questions.'; held jsonb;
begin
  select a.id, a.issue_key into document, issue from public.artifacts a
    where a.kind = 'doc' and a.created_at < (select created_at from public.events order by id offset (select count(*) / 5 from public.events) limit 1)
      and exists (select from public.artifacts b where b.issue_key = a.issue_key and b.kind = 'doc' and b.id <> a.id)
      and (select count(*) from public.asks k where k.issue_key = a.issue_key
        and k.created_at < (select created_at from public.events order by id offset (select count(*) / 5 from public.events) limit 1)) >= 3
    order by (select count(*) from public.asks k where k.issue_key = a.issue_key) desc, a.id limit 1;
  select b.id into other from public.artifacts b where b.issue_key = issue and b.kind = 'doc' and b.id <> document order by b.id limit 1;
  for one in select id, row_number() over (order by created_at, id) as n, question from public.asks where issue_key = issue order by created_at, id limit 8 loop
    block := 'q' || one.n;
    held := jsonb_build_object('block_id', block, 'block_artifact', jsonb_build_object('id', case when one.n = 3 then other else document end, 'slug', 'spec', 'name', 'spec.md', 'primary', true));
    update public.events set payload = payload || held where type like 'ask.%' and payload->>'id' = one.id::text;
    update public.asks set block_id = block, block_artifact_id = case when one.n = 2 then other else document end where id = one.id;
    body := body || E'\n\n:::ask{#' || block || ' urgency="med" multiple="false"}\n' || one.question || E'\n\n- Yes: Do it.\n- No: Leave it.\n:::';
  end loop;
  update public.artifact_versions set markdown = body || E'\n' where artifact_id = document;
  create table corpus.document as select document as id, issue as issue_key;
end $$`

func TestZZAsksNow(t *testing.T) {
	zzNow = true
	w := newZZWorld(t)
	w.exec(zzDocumentAsks)
	w.exec("analyze public.asks")
	r := newZZReader(w)
	project := url.QueryEscape(w.project)
	fmt.Printf("ZZCORPUS shape: %s\n", w.texts(`select format('%s events; %s issues; %s asks, %s in the largest project %s, %s of them open', (select count(*) from public.events),
		(select count(*) from public.issues), (select count(*) from public.asks),
		(select count(*) from public.asks a join public.issues i on i.key = a.issue_key where i.project_key = $1), $1::text,
		(select count(*) from public.asks a join public.issues i on i.key = a.issue_key where i.project_key = $1 and a.state = 'open'))`, w.project)[0])
	document := w.texts(`select id::text from corpus.document`)[0]
	texts := []zzRoute{{"a text with ask blocks", "/api/v1/artifacts/" + document + "/text"}, {"that text with its blocks", "/api/v1/artifacts/" + document + "/text?blocks=true"}}
	asks := []zzRoute{{"open asks of one project", "/api/v1/asks/open?project=" + project}}
	sessions := w.texts(`select author->>'id' from public.asks where author->>'kind' = 'session' group by 1 order by count(*) desc, 1 limit 12`)
	projects := w.texts(`select key from public.projects order by key`)
	otherTexts := zzEach("/api/v1/artifacts/", w.texts(`select a.id::text from public.artifacts a join corpus.document d on d.issue_key = a.issue_key where a.kind = 'doc' and a.id <> d.id limit 20`), "/text")
	otherAsks := slices.Concat(zzEach("/api/v1/asks/open?project=", projects, ""), zzEach("/api/v1/asks/open?author_session=", sessions, ""),
		zzEach("/api/v1/asks/open?project=", projects, "&since="+url.QueryEscape(w.times[1].at.UTC().Format(time.RFC3339))))
	asof.ZZSet(0)
	r.compare("today", true, slices.Concat(asks, texts), slices.Concat(otherAsks, otherTexts))
	for _, at := range w.times {
		_, answer := r.serve(texts[0].target, at.at)
		fmt.Printf("ZZTEXT %s %.900s\n", at.name, answer[max(0, len(answer)-900):])
	}
	asof.ZZSet(asof.ZZAsks)
	r.compare("open, or an event since", false, asks, otherAsks)
	asof.ZZSet(asof.ZZAsksRow)
	r.compare("open, or closed since", false, asks, otherAsks)
	asof.ZZSet(asof.ZZAskDocument)
	r.compare("the issue's asks", false, texts, otherTexts)
}
