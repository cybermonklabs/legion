package doctext_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
)

func TestTextsAsksOnceForAText(t *testing.T) {
	var read, placed []string
	codec := doctexttest.Codec{
		ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			for _, piece := range pieces {
				read = append(read, piece.Markdown)
			}
			return doctext.Go().Read(ctx, pieces)
		},
		PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
			for _, piece := range pieces {
				placed = append(placed, piece.Markdown)
			}
			return doctext.Go().Places(ctx, pieces)
		},
	}
	texts := doctext.NewTexts(codec)
	const first, second, refused = "One.\n\n- `CORE-1`", "| a |\n|---|\n| 1 |", "One.\n\n<div>x</div>"
	want := []doctext.Division{
		{Blocks: []doctext.TopBlock{{Type: "paragraph", Start: 0}, {Type: "bullet_list", Start: 6}}},
		{Blocks: []doctext.TopBlock{{Type: "table", Start: 0}}},
		{Refused: true},
	}
	if _, err := texts.Divide(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		divided, err := texts.Divide(t.Context(), first, second, refused)
		if err != nil || !reflect.DeepEqual(divided, want) {
			t.Fatalf("Divide = %+v, %v; want %+v", divided, err, want)
		}
	}
	if want := []string{first, second, refused}; !reflect.DeepEqual(read, want) {
		t.Errorf("the codec read %q, want %q", read, want)
	}
	unkept, err := doctext.Go().Places(t.Context(), []doctext.Piece{{Markdown: first, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		places, err := texts.Places(t.Context(), doctext.Whole, first)
		if err != nil || !reflect.DeepEqual(places, unkept) {
			t.Fatalf("Places = %+v, %v; want %+v", places, err, unkept)
		}
	}
	if _, err := texts.Places(t.Context(), doctext.Opening, first); err != nil {
		t.Fatal(err)
	}
	if want := []string{first, first}; !reflect.DeepEqual(placed, want) {
		t.Errorf("the codec placed %q, want %q: once for each place", placed, want)
	}
}

func TestTextsKeepsNothingWithoutAnAnswer(t *testing.T) {
	failure := doctext.ErrUnavailable
	texts := doctext.NewTexts(doctexttest.Codec{
		ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			if failure != nil {
				return nil, failure
			}
			return doctext.Go().Read(ctx, pieces)
		},
	})
	if divided, err := texts.Divide(t.Context(), "One."); !errors.Is(err, doctext.ErrNoAnswer) || divided != nil {
		t.Fatalf("Divide = %+v, %v; want ErrNoAnswer and no answer", divided, err)
	}
	failure = nil
	divided, err := texts.Divide(t.Context(), "One.")
	if want := []doctext.Division{{Blocks: []doctext.TopBlock{{Type: "paragraph"}}}}; err != nil || !reflect.DeepEqual(divided, want) {
		t.Fatalf("Divide = %+v, %v; want %+v", divided, err, want)
	}
}

func TestANilTextsReadsWithTheGoCode(t *testing.T) {
	var texts *doctext.Texts
	divided, err := texts.Divide(t.Context(), "# One")
	if want := []doctext.Division{{Blocks: []doctext.TopBlock{{Type: "heading"}}}}; err != nil || !reflect.DeepEqual(divided, want) {
		t.Fatalf("Divide = %+v, %v; want %+v", divided, err, want)
	}
}
