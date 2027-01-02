package refs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestABlockInAnotherSpellingKeepsItsDate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "", "WIND", "spelled")
	const now = "**Strong** words.\n\nNew words.\n"
	for number, markdown := range map[int]string{
		1: "Old words.\n",
		2: "__Strong__ words.\n\nOld words.\n",
		3: "**Strong** words.\n\nOld words.\n",
		4: now,
	} {
		writeStoredVersion(t, tx, artifact, number, markdown)
	}
	places := []blockPlace{placeOf("paragraph", 0, len("**Strong** words.")), placeOf("paragraph", len("**Strong** words.\n\n"), len(now)-1)}
	want := []int32{2, 4}
	since, _, err := textSince(ctx, tx, doctext.Go(), versions.HeadForm, artifact, 4, time.Now(), 0, now, places)
	if err != nil || !slices.Equal(since, want) {
		t.Errorf("read from the newest, the blocks stand since versions %v (%v), want %v", since, err, want)
	}
	ages, err := ReadTextAges(ctx, tx, doctext.Go(), versions.HeadForm, artifact, 0, 4, now, TextAges{})
	if err != nil {
		t.Fatal(err)
	}
	if since, _ := ages.textSince(4, time.Now(), places); !slices.Equal(since, want) {
		t.Errorf("read from the oldest, the blocks stand since versions %v, want %v", since, want)
	}
	silent := doctexttest.Failing(doctext.ErrLimit)
	if _, _, err := textSince(ctx, tx, silent, versions.HeadForm, artifact, 4, time.Now(), 0, now, places); !errors.Is(err, doctext.ErrLimit) {
		t.Errorf("the dates without an answer ended in %v, want ErrLimit", err)
	}
	if _, err := ReadTextAges(ctx, tx, silent, versions.HeadForm, artifact, 0, 4, now, ages); !errors.Is(err, doctext.ErrLimit) {
		t.Errorf("the ages of another codec were carried on: a read without an answer ended in %v, want ErrLimit", err)
	}
}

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
		parts := make([]part, len(words))
		for index, word := range words {
			parts[index] = part{fmt.Sprintf("b%d", index), "paragraph", word}
		}
		every, blocks := documentOf(parts)
		places := make([]blockPlace, len(blocks))
		for index, block := range blocks {
			places[index] = placeOf(block.Type, block.From, block.To)
		}
		for _, before := range []int{0, 3} {
			var carried TextAges
			for version := before + 1; version <= newest; version += 1 + random.IntN(3) {
				var versionAt time.Time
				if err := tx.QueryRow(ctx, `select created_at from artifact_versions where artifact_id = $1::uuid and number = $2`,
					artifact, version).Scan(&versionAt); err != nil {
					t.Fatalf("read version %d: %v", version, err)
				}
				wantSince, wantAt, err := textSince(ctx, tx, doctext.Go(), versions.HeadForm, artifact, version, versionAt, before, every, places)
				if err != nil {
					t.Fatalf("read the ages at version %d from the newest: %v", version, err)
				}
				given := maps.Clone(carried.since)
				next, err := ReadTextAges(ctx, tx, doctext.Go(), versions.HeadForm, artifact, before, version, every, carried)
				if err != nil {
					t.Fatalf("carry the ages to version %d: %v", version, err)
				}
				if !maps.Equal(given, carried.since) {
					t.Fatalf("seed %d: the ages of version %d changed the ones they were carried from", seed, version)
				}
				whole, err := ReadTextAges(ctx, tx, doctext.Go(), versions.HeadForm, artifact, before, version, every, TextAges{Before: before, Version: newest + 1, Schema: next.Schema, writer: next.writer, since: next.since})
				if err != nil {
					t.Fatalf("read the ages at version %d in one step: %v", version, err)
				}
				respelled, err := ReadTextAges(ctx, tx, doctext.Go(), versions.HeadForm, artifact, before, version, every, TextAges{Before: before, Version: version})
				if err != nil {
					t.Fatalf("read the ages at version %d after those of another schema: %v", version, err)
				}
				for name, ages := range map[string]TextAges{"carried": next, "read in one step": whole, "read after those of another schema": respelled} {
					since, at := ages.textSince(version, versionAt, places)
					for index := range words {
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
