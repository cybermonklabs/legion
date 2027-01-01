package main

import (
	"math/rand/v2"
	"time"
)

const (
	searchPhraseControl      = 50
	searchPhraseControlClass = 3
)

type searchPhraseCell struct {
	Words  int `json:"words"`
	All    int `json:"all_words_class"`
	Phrase int `json:"phrase_class"`
}

type searchPhrase struct {
	Text string
	Rows int64
}

type searchPhrasePool struct {
	searchPhraseCell
	Phrases []searchPhrase
}

type searchPhraseReading struct {
	Rows, RowBytes, TextBytes int64
	Control, ControlSame      int
}

type searchQuotedRow struct {
	Scope, Kinds    string
	Parts, Searches int
}

type searchQuotes struct{ Limits []float64 }

type searchPhraseUse struct{}

type searchPhraseCount struct {
	searchPhraseCell
	Held                 int
	Sent, Again, Nearest int64
}

type searchHits struct {
	Searches            int64
	At                  []float64
	WithoutHit, Widened float64
}

type searchQuotesRecord struct {
	Phrases []searchPhraseCount
	Hits    *searchHits
}

type searchTimes struct {
	Searches         string
	Failed, TimedOut int
	LatencyMs        stat
}

type takenPhrase struct {
	searchPhraseCell
	searchPhrase
}

func newSearchPhraseUse(*searchPools) *searchPhraseUse                         { return nil }
func takePhraseControl([]searchPhrasePool) []takenPhrase                       { return nil }
func searchHitsOf([]byte) (hits int64, widened, ok bool)                       { return 0, false, false }
func (s *searchSampler) drawQuoted(*rand.Rand, searchQuotedRow) searchDraw     { return searchDraw{} }

var _ = time.Second
