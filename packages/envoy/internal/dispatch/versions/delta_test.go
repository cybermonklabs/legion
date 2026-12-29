package versions_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func writeChainIn(t *testing.T, db *store.Store, artifactID string, chain []versions.ChainVersion, texts map[int]string, insert func(string) string) error {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := versions.WriteChain(ctx, tx, artifactID, chain, texts, insert); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return nil
}

func readChain(t *testing.T, db *store.Store, artifactID string) []versions.ChainVersion {
	t.Helper()
	chain, err := versions.ReadChain(context.Background(), db.Pool, artifactID)
	if err != nil {
		t.Fatalf("ReadChain: %v", err)
	}
	return chain
}

func elementStrings(t *testing.T, delta string) []string {
	t.Helper()
	var elements []json.RawMessage
	if err := json.Unmarshal([]byte(delta), &elements); err != nil {
		t.Fatalf("decode the delta %s: %v", delta, err)
	}
	var out []string
	for _, element := range elements {
		out = append(out, string(element))
	}
	return out
}

func versionIDOf(t *testing.T, db *store.Store, artifactID string, number int) (string, bool) {
	t.Helper()
	var id string
	var whole bool
	if err := db.Pool.QueryRow(context.Background(), `select id::text, markdown is not null from artifact_versions where artifact_id = $1::uuid and number = $2`,
		artifactID, number).Scan(&id, &whole); err != nil {
		t.Fatalf("read version %d of %s: %v", number, artifactID, err)
	}
	return id, whole
}

func TestWriteChainEncodesEachDeltaOnItsBasesNewText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	const (
		third  = "# Plan\n\nThe opening secret.\n\nThe closing line.\n"
		second = "# Plan\n\nThe secret line.\n\nThe closing line.\n"
		first  = "# Plan\n\nThe secret line.\n\nAnother secret line.\n\nThe closing line.\n"
	)
	artifactID := seedDocument(t, db, "MAP", "MAP-1", 1, "plan")
	other := seedDocument(t, db, "MAP", "MAP-1", 1, "other")
	for _, document := range []string{artifactID, other} {
		for index, text := range []string{first, second, third} {
			insertWholeVersion(t, db, document, index+1, text, 1)
		}
		convertToDelta(t, db, document, 2, third, second)
		convertToDelta(t, db, document, 1, second, first)
	}
	ids := map[int]string{}
	for number := 1; number <= 3; number++ {
		ids[number], _ = versionIDOf(t, db, artifactID, number)
	}
	chain := readChain(t, db, artifactID)
	texts := map[int]string{}
	for _, version := range chain {
		if version.Err != nil || version.File {
			t.Fatalf("version %d reads (%+v, %v) before the rewrite, want its text", version.Number, version.Stored, version.Err)
		}
		if want := map[int]bool{1: true, 2: true, 3: false}[version.Number]; version.Delta != want || want && version.Base != version.Number+1 {
			t.Errorf("version %d is read as delta %t on %d, want delta %t on %d", version.Number, version.Delta, version.Base, want, version.Number+1)
		}
		texts[version.Number] = strings.ReplaceAll(version.Text, "secret", "longer public")
	}

	if err := writeChainIn(t, db, artifactID, chain, texts, nil); err != nil {
		t.Fatalf("WriteChain: %v", err)
	}

	for number, want := range texts {
		stored, err := versions.Text(ctx, db.Pool, artifactID, number)
		if err != nil || stored.Text != want {
			t.Errorf("version %d reads (%q, %v) after WriteChain, want %q", number, stored.Text, err, want)
		}
		id, whole := versionIDOf(t, db, artifactID, number)
		if id != ids[number] || whole != (number == 3) {
			t.Errorf("version %d is row %s, whole %t after WriteChain, want row %s, whole %t", number, id, whole, ids[number], number == 3)
		}
		if number == 3 {
			continue
		}
		form := formRowsOf(t, db, artifactID, number)[0]
		sum := sha256.Sum256([]byte(want))
		if form.deltaBase == nil || *form.deltaBase != number+1 || form.textLength == nil || *form.textLength != len(want) || !bytes.Equal(form.textSHA256, sum[:]) {
			t.Errorf("version %d's form row records base %s, length %s and SHA-256 %x, want %d, %d and %x", number, pointed(form.deltaBase), pointed(form.textLength), form.textSHA256, number+1, len(want), sum)
		}
	}
	if matched, _, err := versions.Match(ctx, db.Pool, artifactID, texts[1]); err != nil || matched == nil || *matched != 1 {
		t.Errorf("Match of version 1's new text = (%s, %v), want version 1", pointed(matched), err)
	}
	for number, want := range map[int]string{1: first, 2: second, 3: third} {
		if stored, err := versions.Text(ctx, db.Pool, other, number); err != nil || stored.Text != want {
			t.Errorf("version %d of the other document reads (%q, %v), want %q", number, stored.Text, err, want)
		}
	}
}

func TestWriteChainLeavesAnUnreadableDeltaCorruptWithoutItsInserts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "MAPC", "MAPC-1", 1, "plan")
	insertWholeVersion(t, db, artifactID, 1, "secret\n", 1)
	sum := sha256.Sum256([]byte("secret\n"))
	plantDelta(t, db, artifactID, 1, 2, `["secret\n"]`, sum[:], 7)
	chain := readChain(t, db, artifactID)
	if len(chain) != 1 || !errors.Is(chain[0].Err, versions.ErrCorruptVersion) || !chain[0].Delta {
		t.Fatalf("ReadChain = %+v, want version 1 refused as corrupt", chain)
	}
	if err := writeChainIn(t, db, artifactID, chain, nil, func(s string) string { return strings.Repeat("\xff", len(s)) }); err == nil || !strings.Contains(err.Error(), "version 1 of document "+artifactID) {
		t.Errorf("an insert that is not valid UTF-8: WriteChain = %v, want a refusal naming version 1 of document %s", err, artifactID)
	}
	if err := writeChainIn(t, db, artifactID, chain, nil, func(s string) string { return strings.ReplaceAll(s, "secret", "longer public") }); err != nil {
		t.Fatalf("WriteChain: %v", err)
	}

	form := formRowsOf(t, db, artifactID, 1)[0]
	if got := strings.Join(elementStrings(t, *form.delta), ","); got != `"longer public\n"` || !bytes.Equal(form.textSHA256, sum[:]) || form.textLength == nil || *form.textLength != 7 {
		t.Errorf("the delta is %s with SHA-256 %x and length %s after WriteChain, want its insert replaced and its SHA-256 %x and length 7 kept", got, form.textSHA256, pointed(form.textLength), sum)
	}
	if stored, err := versions.Text(ctx, db.Pool, artifactID, 1); !errors.Is(err, versions.ErrCorruptVersion) {
		t.Errorf("versions.Text = (%+v, %v) after WriteChain, want ErrCorruptVersion", stored, err)
	}
}

func TestWriteChainRefusesAReadableVersionWithoutANewText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	const (
		second = "# Plan\n\nThe closing line.\n"
		first  = "# Plan\n\nLine one.\n\nThe closing line.\n"
	)
	artifactID := seedDocument(t, db, "MAPR", "MAPR-1", 1, "plan")
	for number, text := range []string{first, second} {
		insertWholeVersion(t, db, artifactID, number+1, text, 1)
	}
	convertToDelta(t, db, artifactID, 1, second, first)
	err := writeChainIn(t, db, artifactID, readChain(t, db, artifactID), map[int]string{2: "# Plan\n"}, nil)
	if named := fmt.Sprintf("version 1 of document %s", artifactID); err == nil || !strings.Contains(err.Error(), named) {
		t.Errorf("WriteChain = %v, want a refusal naming %s", err, named)
	}
	for number, want := range map[int]string{1: first, 2: second} {
		if stored, err := versions.Text(ctx, db.Pool, artifactID, number); err != nil || stored.Text != want {
			t.Errorf("version %d reads (%q, %v) after the refusal, want %q", number, stored.Text, err, want)
		}
	}
}
