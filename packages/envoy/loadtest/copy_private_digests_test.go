package main

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestNoCopyHoldsTheDigestOfAPrivateText(t *testing.T) {
	var took [2][]float64
	for i, off := range []bool{false, true, true, false, false, true, true, false} {
		database := storetest.Open(t)
		ctx, pool := t.Context(), database.Pool
		source := writePinnedReviews(t, database, []pinnedReview{{name: "periwinkle", project: "PRV", named: true, version: 1, pin: "own", source: "insert"}})
		if _, err := pool.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
			select 'PRV-1', 1000 + g, 'artifact.digest', '{"kind":"user","id":"alice"}'::jsonb, jsonb_build_object('artifact_id', $1::text, 'version', 2,
				'approval_current', true, 'content_sha256', encode(sha256(g::text::bytea), 'hex'), 'approved_sha256', encode(sha256(g::text::bytea), 'hex')), false
			from generate_series(1, 2000) g`, source.document["periwinkle"]); err != nil {
			t.Fatal(err)
		}
		measuredRuleOff.Store(off)
		measuredDigests.Store(0)
		begun := time.Now()
		_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
			CopyID: "private-digests", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), StopAfterSteps: 1,
		})
		if !errors.Is(err, errCopyStopped) {
			t.Fatal(err)
		}
		seconds := time.Since(begun).Seconds()
		side := 0
		if off {
			side = 1
		}
		took[side] = append(took[side], seconds)
		t.Logf("MARK run %d rule off %t: %.3f s to the stop after the scrub, %d digests", i, off, seconds, measuredDigests.Load())
	}
	t.Logf("MARK with the rule %.3f, without it %.3f", took[0], took[1])
	measuredRuleOff.Store(false)
	payload := []byte(`{"artifact_id":"x","version":2,"content_sha256":"` + textSum("a") + `","approved_sha256":"` + textSum("b") + `"}`)
	for _, off := range []bool{false, true, true, false} {
		measuredRuleOff.Store(off)
		begun := time.Now()
		for row := range uint64(50000) {
			if _, err := replacePrivateJSON(payload, row, nil, copyKept{fields: copyRules["events"].KeptJSONFields, seed: 7}); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("MARK 50000 payloads of two digests, rule off %t: %.3f s", off, time.Since(begun).Seconds())
	}
	t.Errorf("MARK measured only")
}

// TestAPrivateDigestIsMadeUpFromItselfAlone gives the scrub payloads with digests in several fields.
// A digest of 64 hex digits in a field for a SHA-256 becomes another one, which the copy's seed and
// the digest alone decide: the same in each row, and so in a scrub that resumes. A value of another
// form there is replaced as a text is. The ids of Git's commits stay.
func TestAPrivateDigestIsMadeUpFromItselfAlone(t *testing.T) {
	t.Parallel()
	digest, commit := textSum("a private text"), textSum("a private text")[:40]
	scrub := func(field, value string, seed, row uint64) string {
		t.Helper()
		out, err := replacePrivateJSON([]byte(`{"artifact":{"`+field+`":"`+value+`"}}`), row, nil, copyKept{fields: copyRules["events"].KeptJSONFields, seed: seed})
		if err != nil {
			t.Fatal(err)
		}
		var held struct{ Artifact map[string]string }
		if err := json.Unmarshal(out, &held); err != nil {
			t.Fatal(err)
		}
		return held.Artifact[field]
	}
	made := scrub("content_sha256", digest, 7, 1)
	if made == digest || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(made) {
		t.Fatalf("the digest %s becomes %q, want another digest", digest, made)
	}
	for _, field := range []string{"content_sha256", "approved_sha256", "sha256"} {
		if again := scrub(field, digest, 7, 2); again != made {
			t.Errorf("the digest becomes %s in the field %s of another row, want %s as in the first", again, field, made)
		}
	}
	if other := scrub("content_sha256", digest, 8, 1); other == made {
		t.Errorf("the digest becomes %s in a copy with another seed too", other)
	}
	for _, value := range []string{"sha256:" + digest, digest[:40], digest[:63], strings.ToUpper(digest)} {
		if out := scrub("content_sha256", value, 7, 1); out == value || strings.Contains(out, digest[:40]) || len(out) == 64 && scrubDigestRE.MatchString(out) {
			t.Errorf("the value %s of a digest's field becomes %q, want made-up text", value, out)
		}
	}
	for field, value := range map[string]string{"head_sha": commit, "commit": digest, "content_sha256_source": "backfill"} {
		if out := scrub(field, value, 7, 1); out != value {
			t.Errorf("the scrub makes %q of the %s %s, want it kept", out, field, value)
		}
	}
}
