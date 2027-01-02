package main

import (
	"context"
	"crypto/sha256"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func storeVersionAsDelta(t *testing.T, ctx context.Context, pool *store.Pool, artifactID string, number int) string {
	t.Helper()
	texts, err := versions.Texts(ctx, pool, artifactID, []int{number, number + 1})
	if err != nil {
		t.Fatalf("read versions %d and %d of %s: %v", number, number+1, artifactID, err)
	}
	version, held := texts[number]
	base, baseHeld := texts[number+1]
	if !held || !baseHeld || version.File || base.File {
		t.Fatalf("versions %d and %d of %s are %+v and %+v, want two document versions", number, number+1, artifactID, version, base)
	}
	sum := sha256.Sum256([]byte(version.Text))
	tag, err := pool.Exec(ctx, `
		with form as (
		  insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
		  select v.id, 2, v.number + 1, $3::jsonb, $4, $5
		    from artifact_versions v
		   where v.artifact_id = $1::uuid and v.number = $2 and v.markdown is not null
		  on conflict (version_id) do update
		     set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
		         text_sha256 = excluded.text_sha256, text_length = excluded.text_length
		  returning f.version_id
		)
		update artifact_versions v set markdown = null, content = null from form where v.id = form.version_id`,
		artifactID, number, string(versions.Encode(base.Text, version.Text)), sum[:], len(version.Text))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store version %d of %s as a delta: %v (%d rows)", number, artifactID, err, tag.RowsAffected())
	}
	stored, err := versions.Text(ctx, pool, artifactID, number)
	if err != nil || stored.File || stored.Text != version.Text {
		t.Fatalf("version %d of %s reads %+v, %v as a delta, want its text %q", number, artifactID, stored, err, version.Text)
	}
	return version.Text
}
