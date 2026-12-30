package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestStreamedTokenEqualsTokenJSONOnEveryCorpusShape(t *testing.T) {
	t.Parallel()
	shapes := corpusMarkdown(t)
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			tree, err := Parse(shape.markdown)
			if err != nil {
				t.Fatal(err)
			}
			markTokenTestTree(tree)
			doc, fragment := writeTree(t, tree)
			whole, err := ReadUnshared(fragment)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := whole.TokenJSON(nil)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(encoded)
			want := "sha256:" + hex.EncodeToString(sum[:])
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				got, err := StreamDocumentToken(txn, fragment, nil, nil)
				if err != nil || got != want {
					t.Fatalf("token %q, %v; want %q", got, err, want)
				}
				var spans []TokenSpan
				bytes, err := whole.TokenJSON(&spans)
				if err != nil {
					return err
				}
				for _, span := range spans {
					got, found, err := StreamBlockToken(txn, fragment, span.ID)
					last := span
					for _, candidate := range spans {
						if candidate.ID == span.ID {
							last = candidate
						}
					}
					sum := sha256.Sum256(bytes[last.Start:last.End])
					want := "sha256:" + hex.EncodeToString(sum[:])
					if err != nil || !found || got != want {
						t.Fatalf("block %s: token %q, found %v, %v; want %q", span.ID, got, found, err, want)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Logf("corpus shapes=%d", len(shapes))
}

func TestStreamedEditFinderPreservesRangesAndSpelling(t *testing.T) {
	t.Parallel()
	zero, one, past := 0, 1, 7
	for _, row := range []struct {
		name, markdown, quote, method string
		occurrence                    *int
	}{
		{"normalized inside beats exact span", "A\n\nB\n\nA  B\n", "A B", "written", &zero},
		{"span ignores occurrence", "A\n\nB\n", "A B", "written", &past},
		{"trailing whitespace", "word  \n", "word \t", "written", nil},
		{"heading markdown", "## **Ready**\n\nAfter.\n", "# **Ready**", "spelling", nil},
		{"list markdown", "- ship **now**\n\nAfter.\n", "- ship **now**", "list", nil},
		{"task markdown", "- [x] ship **now**\n", "- [x] ship **now**", "list", nil},
		{"selected repeated markdown", "**word word word**\n", "**word**", "spelling", &one},
		{"unicode positions", "😀 **去吧**.\n", "**去吧**", "spelling", nil},
		{"link source spelling", "Send [this](https://example.com/one \"First\") now.\n", "[this](https://example.com/two \"Second\")", "spelling", nil},
		{"literal markdown", "`**word**`\n", "**word**", "spelling", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := ParseRendering(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree)
			whole, err := ReadUnshared(fragment)
			if err != nil {
				t.Fatal(err)
			}
			finder := whole.EditQuoteFinder()
			var want Range
			var spelling Spelling
			switch row.method {
			case "written":
				want, err = finder.FindWritten(row.quote, row.occurrence)
			case "list":
				want, spelling, err = finder.FindListItem(row.quote, row.occurrence)
			default:
				want, spelling, err = finder.FindSpelling(row.quote, row.occurrence, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				live := NewLiveFinder(txn, fragment)
				var got Range
				var needle string
				var err error
				switch row.method {
				case "written":
					got, err = live.FindWritten(row.quote, row.occurrence)
				case "list":
					got, needle, err = live.FindListItem(row.quote, row.occurrence)
				default:
					got, needle, err = live.FindSpelling(row.quote, row.occurrence, nil)
				}
				if err != nil {
					return err
				}
				if got != want || live.WholeReads() != 0 {
					t.Fatalf("range %+v, reads %d; want %+v, no whole read", got, live.WholeReads(), want)
				}
				var actual Spelling
				if needle != "" {
					at, ok := ContainingTextblock(whole.Node(), got.From)
					if !ok {
						t.Fatal("missing selected textblock")
					}
					actual, ok = at.SpellingOf(got, needle)
					if !ok {
						t.Fatal("missing local spelling")
					}
				}
				if !reflect.DeepEqual(actual, spelling) {
					t.Fatalf("spelling %+v; want %+v", actual, spelling)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStreamedFinderAnswersEveryCorpusQuoteLikeTheWholeFinder(t *testing.T) {
	t.Parallel()
	shapes := corpusMarkdown(t)
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			tree, err := Parse(shape.markdown)
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree)
			valid, err := ReadUnshared(fragment)
			if err != nil {
				t.Fatal(err)
			}
			quotes := []string{"no such phrase \U0001f680", ""}
			Walk(valid.Node(), func(node *Node) bool {
				if node.Type == "text" && node.Text != "" {
					quotes = append(quotes, node.Text, strings.Join(strings.Fields(node.Text), " "))
				}
				return true
			})
			whole := valid.EditQuoteFinder()
			for _, quote := range quotes {
				for _, occurrence := range []*int{nil, new(int)} {
					want, wantErr := whole.FindWritten(quote, occurrence)
					if err := doc.TransactE(func(txn *crdt.Transaction) error {
						got, gotErr := NewLiveFinder(txn, fragment).FindWritten(quote, occurrence)
						if got != want || !sameStreamedFindError(gotErr, wantErr) {
							t.Fatalf("quote %q: range %+v, error %v; want %+v, %v", quote, got, gotErr, want, wantErr)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
	t.Logf("matcher corpus shapes=%d", len(shapes))
}

func sameStreamedFindError(got, want error) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	var gotMissing, wantMissing *ErrQuoteNotFound
	if errors.As(got, &gotMissing) && errors.As(want, &wantMissing) {
		return gotMissing.Matches == wantMissing.Matches
	}
	return reflect.TypeOf(got) == reflect.TypeOf(want) && got.Error() == want.Error()
}

func TestStreamedTokenIncludesUntouchedAttributes(t *testing.T) {
	t.Parallel()
	tree, err := Parse("[before](https://example.com/one)\n\nkept\n")
	if err != nil {
		t.Fatal(err)
	}
	doc, fragment := writeTree(t, tree)
	var before, after string
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		var err error
		before, err = StreamDocumentToken(txn, fragment, nil, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tree.Children[0].Children[0].Marks[0].Attrs.Core = LinkAttrs{Href: Some("https://example.com/two")}
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		if err := Update(txn, fragment, tree); err != nil {
			return err
		}
		var err error
		after, err = StreamDocumentToken(txn, fragment, nil, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("changing the untouched link href did not change the token")
	}
}

func TestStreamedFinderExtendsNormalizedMatchThroughTrailingWhitespace(t *testing.T) {
	t.Parallel()
	tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "😀 去吧  \t"}}}}}
	doc, fragment := writeTree(t, tree)
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		got, err := NewLiveFinder(txn, fragment).FindWritten("去吧 \n", nil)
		if err != nil || got != (Range{From: 4, To: 9}) {
			t.Fatalf("range %+v, %v; want [4,9)", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStreamedFinderJoinsSplitUTF8OnlyWithinOneTextRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		items func() []*crdt.Item
		quote string
		want  Range
	}{
		{
			name:  "two byte rune",
			items: func() []*crdt.Item { return []*crdt.Item{stringItem("\xc3"), stringItem("\xa9!")} },
			quote: "é!",
			want:  Range{From: 1, To: 3},
		},
		{
			name: "three byte runes",
			items: func() []*crdt.Item {
				return []*crdt.Item{stringItem("\xe5"), stringItem("\x8e"), stringItem("\xbb\xe5\x90"), stringItem("\xa7!")}
			},
			quote: "去吧!",
			want:  Range{From: 1, To: 4},
		},
		{
			name: "four byte rune before later text",
			items: func() []*crdt.Item {
				return []*crdt.Item{stringItem("\xf0"), stringItem("\x9f"), stringItem("\x98"), stringItem("\x80 "), formatItem("strong", map[string]any{}), stringItem("去吧")}
			},
			quote: "去吧",
			want:  Range{From: 4, To: 6},
		},
		{
			name:  "invalid continuation after prefix",
			items: func() []*crdt.Item { return []*crdt.Item{stringItem("\xe2"), stringItem("\x82"), stringItem("X!")} },
			quote: "\uFFFD\uFFFDX!",
			want:  Range{From: 1, To: 5},
		},
		{
			name:  "incomplete final rune",
			items: func() []*crdt.Item { return []*crdt.Item{stringItem("A\xe2"), stringItem("\x82")} },
			quote: "A\uFFFD\uFFFD",
			want:  Range{From: 1, To: 4},
		},
		{
			name: "format boundary ends incomplete rune",
			items: func() []*crdt.Item {
				return []*crdt.Item{stringItem("\xe5"), formatItem("strong", map[string]any{}), stringItem("\x8e\xbb!")}
			},
			quote: "\uFFFD\uFFFD\uFFFD!",
			want:  Range{From: 1, To: 5},
		},
		{
			name:  "embed boundary ends incomplete rune",
			items: func() []*crdt.Item { return []*crdt.Item{stringItem("\xc3"), embedItem("\xa9"), stringItem("!")} },
			quote: "\uFFFD\uFFFD!",
			want:  Range{From: 1, To: 4},
		},
		{
			name: "normalized trailing space after split rune",
			items: func() []*crdt.Item {
				return []*crdt.Item{stringItem("\xf0\x9f"), stringItem("\x98\x80 去"), stringItem("吧 \t")}
			},
			quote: "去吧 \n",
			want:  Range{From: 4, To: 8},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := itemsDoc(row.items()...)
			fragment := doc.GetXmlFragment("prosemirror")
			whole, err := ReadUnshared(fragment)
			if err != nil {
				t.Fatal(err)
			}
			want, err := whole.EditQuoteFinder().FindWritten(row.quote, nil)
			if err != nil || want != row.want {
				t.Fatalf("whole range %+v, %v; want %+v", want, err, row.want)
			}
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				finder := NewLiveFinder(txn, fragment)
				got, err := finder.FindWritten(row.quote, nil)
				if err != nil || got != row.want || finder.WholeReads() != 0 {
					t.Fatalf("streamed range %+v, %v, whole reads %d; want %+v without a whole read", got, err, finder.WholeReads(), row.want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStreamedTokenRefusesMissingTransaction(t *testing.T) {
	t.Parallel()
	_, fragment := writeTree(t, &Node{Type: "doc", Children: []*Node{{Type: "paragraph"}}})
	if _, err := StreamDocumentToken(nil, fragment, nil, nil); !errors.Is(err, ErrSchema) {
		t.Fatalf("error %v; want schema refusal", err)
	}
}

func BenchmarkStreamedFindAndToken(b *testing.B) {
	for _, size := range []int{100 << 10, 1 << 20} {
		value := strings.Repeat("plain marked words ", size/19) + "unique target"
		tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: value, Marks: []Mark{{Type: "strong"}}}}}}}
		doc, fragment := writeTree(b, tree)
		b.Run(stringSize(size)+"/whole-token", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				valid, err := ReadUnshared(fragment)
				if err != nil {
					b.Fatal(err)
				}
				encoded, err := valid.TokenJSON(nil)
				if err != nil {
					b.Fatal(err)
				}
				_ = sha256.Sum256(encoded)
			}
		})
		b.Run(stringSize(size)+"/stream-token", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := doc.TransactE(func(txn *crdt.Transaction) error { _, err := StreamDocumentToken(txn, fragment, nil, nil); return err }); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(stringSize(size)+"/whole-find", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				valid, err := ReadUnshared(fragment)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := valid.EditQuoteFinder().FindWritten("unique target", nil); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(stringSize(size)+"/stream-find", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := doc.TransactE(func(txn *crdt.Transaction) error {
					_, err := NewLiveFinder(txn, fragment).FindWritten("unique target", nil)
					return err
				}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func stringSize(size int) string {
	if size == 100<<10 {
		return "100KiB"
	}
	return "1MiB"
}
