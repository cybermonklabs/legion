package api

import (
	"fmt"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func TestZZPages(t *testing.T) {
	zzNow = true
	w := newZZWorld(t)
	r := newZZReader(w)
	project := url.QueryEscape(w.project)
	parent := w.texts(`select parent_key from public.issues where parent_key is not null and project_key = $1 group by 1 order by count(*) desc offset 3 limit 1`, w.project)[0]
	most := w.texts(`select parent_key from public.issues where parent_key is not null group by 1 order by count(*) desc, 1 limit 1`)[0]
	for _, at := range w.times {
		fmt.Printf("ZZCORPUS %s: %s\n", at.name, w.texts(`select format('%s issues existed, %s of them changed after; of the largest project %s, %s changed', count(*), count(*) filter (where updated_at > $1), count(*) filter (where project_key = $2), count(*) filter (where project_key = $2 and updated_at > $1)) from public.issues where created_at <= $1`, at.at, w.project)[0])
	}
	lists := []zzRoute{
		{"every project, page of 250", "/api/v1/issues?limit=250"},
		{"that, at offset 10,000", "/api/v1/issues?limit=250&offset=10000"},
		{"the project, page of 250", "/api/v1/issues?limit=250&project=" + project},
		{"that, at offset 5,000", "/api/v1/issues?limit=250&offset=5000&project=" + project},
		{"the project, page of 50", "/api/v1/issues?limit=50&project=" + project},
		{"open issues by a label", "/api/v1/issues?label=person-request&open=true&project=" + project},
		{"children of one issue", "/api/v1/issues?parent=" + parent + "&project=" + project},
		{"in progress, every row", "/api/v1/issues?status=in_progress&project=" + project},
		{"open, every row", "/api/v1/issues?open=true&project=" + project},
		{"the project, every row", "/api/v1/issues?project=" + project},
		{"the parent of most", "/api/v1/issues/" + most},
		{"the project's open asks", "/api/v1/asks/open?project=" + project},
	}
	projects := w.texts(`select key from public.projects order by key`)
	parents := w.texts(`select parent_key from public.issues where parent_key is not null group by 1 order by md5(parent_key) limit 12`)
	keys := w.texts(`select key from public.issues order by md5(key) limit 60`)
	others := slices.Concat(zzEach("/api/v1/issues?label=legion&project=", projects, ""), zzEach("/api/v1/issues?parent=", parents, ""), zzEach("/api/v1/issues?limit=50&offset=20&project=", projects, ""), zzEach("/api/v1/issues/", append(keys, parents...), ""))
	asof.ZZSet(0)
	r.compare("today", true, lists, others)
	asof.ZZSet(asof.ZZListKeyed)
	r.compare("each parent by its key", false, lists[:10], nil)
	asof.ZZSet(asof.ZZIssueRow)
	r.compare("the row where unchanged", false, lists, others)
	asof.ZZSet(asof.ZZIssueRow | asof.ZZListKeyed)
	r.compare("both", false, lists[:10], others)
}
