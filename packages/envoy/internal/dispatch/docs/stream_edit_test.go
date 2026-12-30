package docs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestTransactionMarkQuotePreservesWholeRangesAndRefusals(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, markdown, quote string }{
		{"unicode positions", "😀 **去吧**.\n", "**去吧**"},
		{"heading selector", "## Heading\n\nHeading\n", "# Heading"},
		{"normalized whitespace", "A  B\n", "A B"},
		{"missing quote", "去吧\n", "absent"},
		{"ambiguous quote", "same same\n", "same"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, err := pmdoc.ParseRendering(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			doc := crdt.New()
			fragment := doc.GetXmlFragment(fragmentName)
			if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
				t.Fatal(err)
			}
			valid, err := pmdoc.ReadUnshared(fragment)
			if err != nil {
				t.Fatal(err)
			}
			want, wantErr := valid.QuoteFinder().Find(row.quote, nil, nil)
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				got, gotErr := markQuoteInTxn(txn, fragment, row.quote, nil, nil, MarkSpec{Kind: MarkComment, ID: "streamed-comment", By: model.Actor{Kind: "user", ID: "reader"}})
				if got != want || !sameTransactionQuoteError(gotErr, wantErr) {
					t.Fatalf("streamed %+v, %v; whole %+v, %v", got, gotErr, want, wantErr)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if wantErr == nil {
				written, err := pmdoc.ReadUnshared(fragment)
				if err != nil {
					t.Fatal(err)
				}
				got, _, found := pmdoc.FindMark(written.Node(), string(MarkComment), "streamed-comment")
				if !found || got != want {
					t.Fatalf("written mark %+v, found=%v; want %+v", got, found, want)
				}
			}
		})
	}
}

func sameTransactionQuoteError(got, want error) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return reflect.TypeOf(got) == reflect.TypeOf(want) && got.Error() == want.Error()
}

func batchPreconditionToken(txn *crdt.Transaction, fragment *crdt.YXmlFragment, precondition model.EditPrecondition) (string, error) {
	batch, err := (&Service{}).newSparseBatch(nil, txn, fragment, pmdoc.ServedSchema(), nil, "", true)
	if err != nil {
		return "", err
	}
	marks, _ := anchorMarkSum()
	document, err := batch.tokenWithMarks(marks)
	if err != nil {
		return "", err
	}
	return batch.checkPrecondition(document, precondition)
}

func TestTransactionPreconditionsEqualWholeEncoding(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("# Heading\n\n[去吧](https://example.com/one)\n\n- first\n- second\n")
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatal(err)
	}
	valid, err := pmdoc.ReadUnshared(fragment)
	if err != nil {
		t.Fatal(err)
	}
	before, blocks, err := encodedTokens(valid.Node())
	if err != nil {
		t.Fatal(err)
	}
	var guarded []model.EditBlockPrecondition
	for id, token := range blocks {
		guarded = append(guarded, model.EditBlockPrecondition{ID: id, Token: token})
	}
	for _, precondition := range []model.EditPrecondition{
		{Document: before},
		{Blocks: guarded},
		{Document: "sha256:" + strings.Repeat("0", 64)},
		{Blocks: []model.EditBlockPrecondition{{ID: "absent", Token: before}}},
	} {
		want, wantErr := checkEditPrecondition(valid.Node(), precondition)
		if err := doc.TransactE(func(txn *crdt.Transaction) error {
			got, gotErr := batchPreconditionToken(txn, fragment, precondition)
			if got != want || !sameTransactionQuoteError(gotErr, wantErr) {
				t.Fatalf("precondition %+v: token %q, %v; want %q, %v", precondition, got, gotErr, want, wantErr)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTransactionReviewedTokenRefusesChangedContent(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("Before.\n")
	if err != nil {
		t.Fatal(err)
	}
	token, err := nodeToken(tree)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatal(err)
	}
	ctx := WithReviewedDocument(context.Background(), token)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return checkReviewedTransaction(ctx, txn, fragment) }); err != nil {
		t.Fatal(err)
	}
	tree.Children[0].Children[0].Text = "After."
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			return err
		}
		err := checkReviewedTransaction(ctx, txn, fragment)
		if _, ok := err.(*ErrPreconditionFailed); !ok {
			t.Fatalf("review error %v; want content precondition refusal", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStreamedApplyOpsPreconditionsStoreTheWholeToken(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "😀 **去吧**.\n\nKeep [link](https://example.com).\n")
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for _, guarded := range []bool{true, false} {
		before, err := service.currentToken(context.Background(), artifactID)
		if err != nil {
			t.Fatal(err)
		}
		find, with := "**去吧**", "**来吧**"
		var precondition *model.EditPrecondition
		if guarded {
			precondition = &model.EditPrecondition{Document: before}
		} else {
			find, with = "**来吧**", "**完成**"
		}
		outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, actor, precondition)
		if err != nil {
			t.Fatalf("guarded=%v: %v", guarded, err)
		}
		after, err := service.currentToken(context.Background(), artifactID)
		if err != nil {
			t.Fatal(err)
		}
		if !outcome.Changed || outcome.Token == before || outcome.Token != after {
			t.Fatalf("guarded=%v: outcome %+v; before=%s after=%s", guarded, outcome, before, after)
		}
	}
	token, err := service.currentToken(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "完成", With: "refused"}}, actor, &model.EditPrecondition{Document: "sha256:" + strings.Repeat("0", 64)})
	var stale *ErrPreconditionFailed
	if !errors.As(err, &stale) {
		t.Fatalf("stale token: %v; want precondition refusal", err)
	}
	after, err := service.currentToken(context.Background(), artifactID)
	if err != nil || after != token {
		t.Fatalf("refused edit left token %s, %v; want %s", after, err, token)
	}
}

func BenchmarkTransactionEditFindAndToken(b *testing.B) {
	for _, size := range []int{100 << 10, 1 << 20} {
		tree, err := pmdoc.Parse(strings.Repeat("kept text words ", size/16) + "unique target\n")
		if err != nil {
			b.Fatal(err)
		}
		doc := crdt.New()
		fragment := doc.GetXmlFragment(fragmentName)
		if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
			b.Fatal(err)
		}
		valid, err := pmdoc.ReadUnshared(fragment)
		if err != nil {
			b.Fatal(err)
		}
		token, err := validToken(valid)
		if err != nil {
			b.Fatal(err)
		}
		precondition := model.EditPrecondition{Document: token}
		for _, streamed := range []bool{false, true} {
			b.Run(fmt.Sprintf("%dKiB/streamed=%v", size>>10, streamed), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if err := doc.TransactE(func(txn *crdt.Transaction) error {
						if streamed {
							if _, err := pmdoc.NewLiveFinder(txn, fragment).Quote("unique target", nil, nil); err != nil {
								return err
							}
							_, err := batchPreconditionToken(txn, fragment, precondition)
							return err
						}
						if _, err := valid.QuoteFinder().Find("unique target", nil, nil); err != nil {
							return err
						}
						_, err := checkEditPrecondition(valid.Node(), precondition)
						return err
					}); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
