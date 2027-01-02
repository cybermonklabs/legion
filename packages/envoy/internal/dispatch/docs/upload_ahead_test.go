//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type readBytes struct{ before, inside int }

func (r *uploadRig) countReads() *readBytes {
	read := &readBytes{}
	editor := doctexttest.Renumbered(doctext.EditorWriter)
	editor.ReadFunc = func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		for _, piece := range pieces {
			if _, inside := txFromContext(ctx); inside {
				read.inside += len(piece.Markdown)
			} else {
				read.before += len(piece.Markdown)
			}
		}
		return doctext.Go().Read(ctx, pieces)
	}
	editor.EditFunc = func(context.Context, []byte) ([]byte, error) { return []byte(`{"paragraphs": []}`), nil }
	r.service.codec = editor
	return read
}

func (r *uploadRig) replace(t *testing.T, ctx context.Context, artifactID, markdown string) string {
	t.Helper()
	precondition, err := replacementPrecondition(t.Context(), r.service, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	var stored Stored
	if err := joinedWriteContext(ctx, r.service, func(ctx context.Context) (err error) {
		stored, err = r.service.ReplaceText(ctx, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}, precondition)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return stored.Markdown
}

func TestAnUploadIsReadBeforeItsTransaction(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{true, false} {
		rig := newUploadRig(t)
		const text, upload = "# Title\n\nOne.\n\nTwo.\n\nThree.\n", "# Title\n\nOne.\n\nTwo new.\n\nThree.\n"
		artifactID := rig.stored(t, text, open)
		for _, test := range []struct {
			name, meanwhile, upload, want string
			inside                        bool
		}{
			{"a document that stays", "", upload, upload, false},
			{"a document that another write changes first", strings.Replace(upload, "Three", "Three there", 1), text, text, true},
		} {
			read := rig.countReads()
			ctx, load := rig.service.LoadUploadBeforeLock(t.Context(), artifactID, test.upload, store.ArtifactOwner(artifactID))
			if err := load.Load(ctx); err != nil {
				t.Fatal(err)
			}
			if read.before == 0 {
				t.Errorf("open %t, %s: the load does not read the upload", open, test.name)
			}
			if test.meanwhile != "" {
				codec := rig.service.codec
				rig.service.codec = doctext.Go()
				rig.replace(t, t.Context(), artifactID, test.meanwhile)
				rig.service.codec = codec
			}
			if got := rig.replace(t, ctx, artifactID, test.upload); got != test.want {
				t.Errorf("open %t, %s: it stores %q, want %q", open, test.name, got, test.want)
			}
			if (read.inside > 0) != test.inside {
				t.Errorf("open %t, %s: %d bytes are read in the transaction, want some: %t", open, test.name, read.inside, test.inside)
			}
		}
	}
}

func TestAnUploadDoesNotReadTheBlocksAgainThatAnEarlierOneSpelledAlike(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	list := strings.Repeat("- An item of the list has a few words in it.\n", blockcut.Large/40)
	text := "# Title\n\nOne.\n\n" + list + "\nTwo.\n"
	sent := strings.ReplaceAll(text, "- An", "* An")
	artifactID := rig.stored(t, text, true)
	for index, test := range []struct {
		name, old, new string
		again          bool
	}{
		{"the first upload, which changes nothing", "", "", true},
		{"the next one, with a change beside the list", "Two", "Three", false},
		{"one with a change in the list", "An item", "The item", true},
	} {
		read := rig.countReads()
		want := strings.Replace(text, test.old, test.new, 1)
		if got := rig.replace(t, t.Context(), artifactID, strings.Replace(sent, test.old, test.new, 1)); got != want {
			t.Errorf("%s: it stores %.300q, want %.300q", test.name, got, want)
		}
		if bytes := read.before + read.inside; (bytes > len(list)) != test.again {
			t.Errorf("%s: %d bytes are read, want the list again: %t", test.name, bytes, test.again)
		}
		var kept int
		if err := rig.database.Pool.QueryRow(t.Context(), `select cardinality(alike) from document_editor_texts where artifact_id = $1`, artifactID).Scan(&kept); err != nil || kept != 1+index/2 {
			t.Errorf("after upload %d, %d blocks are kept (%v), want the list alone, and then as it is now", index, kept, err)
		}
	}
}

func TestANewTextIsReadBeforeItsTransaction(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	read := rig.countReads()
	const text = "# Title\n\nOne.\n"
	artifactID := createIssueDocument(t, rig.database, 1, text)
	ctx, err := rig.service.ReadNewTextAhead(t.Context(), text)
	if err != nil || read.before == 0 {
		t.Fatalf("it reads %d bytes of the text ahead (%v)", read.before, err)
	}
	var stored Stored
	if err := joinedWriteContext(ctx, rig.service, func(ctx context.Context) (err error) {
		stored, err = rig.service.SeedText(ctx, artifactID, text, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if stored.Markdown != text || read.inside > 0 {
		t.Errorf("%d bytes are read in the transaction, want none, and it stores %q", read.inside, stored.Markdown)
	}
}
