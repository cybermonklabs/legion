//go:build !race && testhooks

package documents_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	routeRewrites         = 50
	rewrittenParagraphs   = 330
	rewrittenWords        = 72
	rewrittenHistoryBytes = 2_000_000
)

//nolint:paralleltest // it runs on request alone, in one process with the timed edits.
func TestFiftyRewritesThroughTheRoute(t *testing.T) {
	if os.Getenv(editTimeRunsEnv) == "" {
		t.Skipf("%s is not set; packages/envoy/scripts/edit-time.sh sets it", editTimeRunsEnv)
	}
	for _, kind := range []struct {
		name    string
		rewrite func(*rewrittenText) []model.EditOp
	}{
		{"words", (*rewrittenText).rewriteWords},
		{"paragraphs", (*rewrittenText).rewriteParagraphs},
	} {
		t.Run(kind.name, func(t *testing.T) {
			server := newEditServer(t, storetest.Open(t), nil)
			text := newRewrittenText()
			document := server.upload(t, "rewritten.md", text.markdown())
			for number := 1; number <= routeRewrites; number++ {
				if err := server.send(t, t.Context(), document, kind.rewrite(text), nil); err != nil {
					t.Fatalf("rewrite %d: %v", number, err)
				}
				if folded, err := docs.NewPgVersioned(server.database).Compact(t.Context(), document.id, 1); err != nil || folded == 0 {
					t.Fatalf("the compaction after rewrite %d folded %d rows (%v), want some", number, folded, err)
				}
			}
			stored := server.storedBytes(t, document)
			fmt.Printf("REWRITES by=%s rewrites=%d markdown=%d stored=%d limit=%d\n",
				kind.name, routeRewrites, len(text.markdown()), stored, rewrittenHistoryBytes)
			want, err := pmdoc.Parse(text.markdown())
			if err != nil {
				t.Fatalf("parse the last rewrite: %v", err)
			}
			if markdownOf(t, treeOf(t, decodedState(t, server.stored(t, document)))) != markdownOf(t, want) {
				t.Error("the stored document reads otherwise than the last rewrite")
			}
			if stored > rewrittenHistoryBytes {
				t.Errorf("%d rewrites left %d bytes, want at most %d", routeRewrites, stored, rewrittenHistoryBytes)
			}
		})
	}
}

type rewrittenText struct {
	random     *rand.Rand
	paragraphs [][]string
}

func newRewrittenText() *rewrittenText {
	text := &rewrittenText{random: rand.New(rand.NewPCG(7364, 13))}
	for range rewrittenParagraphs {
		text.paragraphs = append(text.paragraphs, text.words(rewrittenWords))
	}
	return text
}

func (r *rewrittenText) markdown() string {
	paragraphs := make([]string, len(r.paragraphs))
	for index, words := range r.paragraphs {
		paragraphs[index] = strings.Join(words, " ")
	}
	return strings.Join(paragraphs, "\n\n") + "\n"
}

func (r *rewrittenText) rewriteWords() []model.EditOp {
	ops := make([]model.EditOp, len(r.paragraphs))
	for index, words := range r.paragraphs {
		length := len(words) * 3 / 5
		from := r.random.IntN(len(words) - length + 1)
		ops[index] = r.replace(words[from : from+length])
	}
	return ops
}

func (r *rewrittenText) rewriteParagraphs() []model.EditOp {
	var ops []model.EditOp
	for _, words := range r.paragraphs {
		if r.random.IntN(5) < 3 {
			ops = append(ops, r.replace(words))
		}
	}
	return ops
}

func (r *rewrittenText) replace(words []string) model.EditOp {
	find := asRendered(words)
	copy(words, r.words(len(words)))
	return model.EditOp{Op: "replace", Find: find, With: strings.Join(words, " ")}
}

var letters = regexp.MustCompile(`[a-z]+`)

func asRendered(words []string) string {
	rendered := make([]string, len(words))
	for index, word := range words {
		rendered[index] = letters.FindString(word)
	}
	return strings.Join(rendered, " ")
}

func (r *rewrittenText) words(count int) []string {
	words := make([]string, count)
	for index := range words {
		word := make([]byte, 3+r.random.IntN(7))
		for letter := range word {
			word[letter] = byte('a' + r.random.IntN(26))
		}
		switch form := r.random.IntN(24); {
		case form < 3:
			words[index] = fmt.Sprintf("`%s`", word)
		case form == 3:
			words[index] = fmt.Sprintf("[%s](https://example.test/%s)", word, word)
		case form == 4:
			words[index] = fmt.Sprintf("**%s**", word)
		default:
			words[index] = string(word)
		}
	}
	return words
}
