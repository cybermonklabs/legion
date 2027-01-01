package main

import (
	"math"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestZZScaleCost(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	row := func() ([]int, pgtype.TSVector) {
		tokens := make([]int, 600)
		at := map[int][]pgtype.TSVectorPosition{}
		for i := range tokens {
			tokens[i] = int(math.Exp(r.Float64() * math.Log(30000)))
			at[tokens[i]] = append(at[tokens[i]], pgtype.TSVectorPosition{Position: uint16(i + 1)})
		}
		var v pgtype.TSVector
		for w, p := range at {
			v.Lexemes = append(v.Lexemes, pgtype.TSVectorLexeme{Word: strconv.Itoa(w), Positions: p})
		}
		return tokens, v
	}
	s := &searchPhraseScale{lexemes: map[string]int{}}
	count := map[int]int{}
	var vectors []pgtype.TSVector
	for range 20000 {
		tokens, v := row()
		if len(vectors) < 1000 {
			vectors = append(vectors, v)
		}
		for _, w := range tokens {
			count[w]++
			if _, ok := s.lexemes[strconv.Itoa(w)]; !ok {
				s.lexemes[strconv.Itoa(w)] = len(s.lexemes)
			}
		}
		for l := 2; l <= 8; l++ {
			f := r.IntN(590)
			var words []searchPhraseWord
			best := 0
			for i := range l {
				words = append(words, searchPhraseWord{tokens[f+i], i + 1})
				if count[tokens[f+i]] < count[words[best].lexeme] {
					best = i
				}
			}
			words[0], words[best] = words[best], words[0]
			for i := range words {
				words[i].lexeme = s.lexemes[strconv.Itoa(words[i].lexeme)]
			}
			s.phrases = append(s.phrases, searchCutPhrase{words: words})
		}
	}
	n := len(s.lexemes)
	s.byRarest, s.here, s.places = make([][]int, n), make([]bool, n), make([][]pgtype.TSVectorPosition, n)
	for i, p := range s.phrases {
		s.byRarest[p.words[0].lexeme] = append(s.byRarest[p.words[0].lexeme], i)
	}
	began := time.Now()
	for _, v := range vectors {
		s.weigh(v)
	}
	var all, phrase int64
	for _, p := range s.phrases {
		all, phrase = all+p.all, phrase+p.phrase
	}
	t.Errorf("%d phrases, %d rows in %s: %s a row, %d pairs hold all words, %d the phrase", len(s.phrases), len(vectors), time.Since(began), time.Since(began)/time.Duration(len(vectors)), all, phrase)
}
