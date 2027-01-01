package refs

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

func TestTextAgesCarriedForwardEqualTheReadFromTheNewest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	words := []string{"One.", "Two.", "Three.", "Four.", "Five.", "Six."}
	const newest = 14
	for seed := range uint64(12) {
		random := rand.New(rand.NewPCG(seed, 7364))
		artifact, _ := createReferenceArtifact(t, tx, "", "WIND", fmt.Sprintf("ages-%d", seed))
		for number := 1; number <= newest; number++ {
			parts := make([]part, 1+random.IntN(4))
			for position := range parts {
				parts[position] = part{fmt.Sprintf("b%d", position), "paragraph", words[random.IntN(len(words))]}
			}
			markdown, _ := documentOf(parts)
			writeStoredVersion(t, tx, artifact, number, markdown)
			if number == 6 || random.IntN(8) == 0 {
				if _, err := tx.Exec(ctx, `
					insert into artifact_version_forms (version_id, schema_version)
					select id, $3::integer from artifact_versions where artifact_id = $1::uuid and number = $2
					on conflict (version_id) do update set schema_version = excluded.schema_version
				`, artifact, number, pmdoc.SchemaVersion()+1); err != nil {
					t.Fatalf("make version %d one that this build does not read: %v", number, err)
				}
			}
		}
		bodies := make([]*string, len(words))
		for index := range words {
			bodies[index] = &words[index]
		}
		for _, before := range []int{0, 3} {
			var carried TextAges
			for version := before + 1; version <= newest; version += 1 + random.IntN(3) {
				var versionAt time.Time
				if err := tx.QueryRow(ctx, `select created_at from artifact_versions where artifact_id = $1::uuid and number = $2`,
					artifact, version).Scan(&versionAt); err != nil {
					t.Fatalf("read version %d: %v", version, err)
				}
				wantSince, wantAt, err := textSince(ctx, tx, versions.HeadForm, artifact, version, versionAt, before, bodies)
				if err != nil {
					t.Fatalf("read the ages at version %d from the newest: %v", version, err)
				}
				given := maps.Clone(carried.since)
				next, err := ReadTextAges(ctx, tx, versions.HeadForm, artifact, before, version, carried)
				if err != nil {
					t.Fatalf("carry the ages to version %d: %v", version, err)
				}
				if !maps.Equal(given, carried.since) {
					t.Fatalf("seed %d: the ages of version %d changed the ones they were carried from", seed, version)
				}
				whole, err := ReadTextAges(ctx, tx, versions.HeadForm, artifact, before, version, TextAges{Before: before, Version: newest + 1, Schema: next.Schema, since: next.since})
				if err != nil {
					t.Fatalf("read the ages at version %d in one step: %v", version, err)
				}
				respelled, err := ReadTextAges(ctx, tx, versions.HeadForm, artifact, before, version, TextAges{Before: before, Version: version})
				if err != nil {
					t.Fatalf("read the ages at version %d after those of another schema: %v", version, err)
				}
				for name, ages := range map[string]TextAges{"carried": next, "read in one step": whole, "read after those of another schema": respelled} {
					since, at := ages.textSince(version, versionAt, bodies)
					for index := range bodies {
						if since[index] != wantSince[index] || !at[index].Equal(wantAt[index]) {
							t.Errorf("seed %d, versions after %d: at version %d the ages %s date %q to version %d, %s, want version %d, %s",
								seed, before, version, name, words[index], since[index], at[index], wantSince[index], wantAt[index])
						}
					}
				}
				carried = next
			}
		}
	}
}
