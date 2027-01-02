package versions

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
)

const (
	sectionVersions = 20
	lastPlace       = 1<<14 - 1
	placesAimed     = 120
	placesLeast     = placesAimed / 4
	placesMost      = placesAimed * 4
	cutOdds         = placesAimed - placesLeast
	packedRowBytes  = 1800
)

var errWordWithoutPlace = errors.New("a word of the list has no place, which a section cannot hold")

func sectionOf(number int) int { return (number-1)/sectionVersions*sectionVersions + 1 }

type listedWord struct {
	lexeme string
	places []uint16
}

func parseWords(sent []byte) ([]listedWord, error) {
	broken := errors.New("tsvectorsend sent a list that ends early")
	if len(sent) < 4 {
		return nil, broken
	}
	words := make([]listedWord, binary.BigEndian.Uint32(sent))
	sent = sent[4:]
	for i := range words {
		lexeme, rest, found := bytes.Cut(sent, []byte{0})
		if !found || len(rest) < 2 {
			return nil, broken
		}
		count := int(binary.BigEndian.Uint16(rest))
		rest = rest[2:]
		if len(rest) < 2*count {
			return nil, broken
		}
		words[i] = listedWord{lexeme: string(lexeme), places: make([]uint16, count)}
		for at := range count {
			words[i].places[at] = binary.BigEndian.Uint16(rest[2*at:])
		}
		sent = rest[2*count:]
	}
	return words, nil
}

type placedWord struct {
	lexeme string
	weight uint16
}

type wordPlace struct {
	at    uint16
	words []placedWord
}

func placesOf(words []listedWord) ([]wordPlace, error) {
	held := map[uint16][]placedWord{}
	for _, word := range words {
		if len(word.places) == 0 {
			return nil, errWordWithoutPlace
		}
		for _, place := range word.places {
			at := place & lastPlace
			held[at] = append(held[at], placedWord{word.lexeme, place &^ lastPlace})
		}
	}
	places := make([]wordPlace, 0, len(held))
	for at, words := range held {
		places = append(places, wordPlace{at, words})
	}
	slices.SortFunc(places, func(a, b wordPlace) int { return cmp.Compare(a.at, b.at) })
	return places, nil
}

type wordMarks map[string]uint64

func (m wordMarks) of(lexeme string) uint64 {
	mark, known := m[lexeme]
	if !known {
		sum := sha256.Sum256([]byte(lexeme))
		mark = binary.BigEndian.Uint64(sum[:])
		m[lexeme] = mark
	}
	return mark
}

func cutPlaces(places []wordPlace, marks wordMarks) [][]wordPlace {
	var pieces [][]wordPlace
	start, size, before := 0, 0, uint64(0)
	for i, place := range places {
		if place.at == lastPlace {
			if i > start {
				pieces = append(pieces, places[start:i])
			}
			return append(pieces, cutLastPlace(place.words, marks)...)
		}
		mark := marks.of(place.words[0].lexeme)
		if size >= placesLeast && ((mark^before*31)%cutOdds == 0 || size >= placesMost) {
			pieces = append(pieces, places[start:i])
			start, size = i, 0
		}
		size += len(place.words)
		before = mark
	}
	if start < len(places) {
		pieces = append(pieces, places[start:])
	}
	return pieces
}

func cutLastPlace(words []placedWord, marks wordMarks) [][]wordPlace {
	var pieces [][]wordPlace
	start := 0
	for i, word := range words {
		if i-start >= placesLeast && (marks.of(word.lexeme)%cutOdds == 0 || i-start >= placesMost) {
			pieces = append(pieces, []wordPlace{{lastPlace, words[start:i]}})
			start = i
		}
	}
	return append(pieces, []wordPlace{{lastPlace, words[start:]}})
}

type pieceKey [sha256.Size]byte

func keyOfPiece(piece []wordPlace) pieceKey {
	var held []byte
	for _, place := range piece {
		for _, word := range place.words {
			held = binary.BigEndian.AppendUint16(held, word.weight|(place.at-piece[0].at))
			held = append(append(held, word.lexeme...), 0)
		}
	}
	return sha256.Sum256(held)
}

type sectionWord struct {
	first, last int
	places      []int32
}

type wordSection struct {
	first  int
	marks  wordMarks
	words  map[string]*sectionWord
	before map[pieceKey]int16
	made   int16
}

func newWordSection(first int) *wordSection {
	return &wordSection{first: first, marks: wordMarks{}, words: map[string]*sectionWord{}}
}

func (s *wordSection) add(number int, words []listedWord) (pieces, starts []int16, err error) {
	places, err := placesOf(words)
	if err != nil {
		return nil, nil, err
	}
	for _, word := range words {
		if held := s.words[word.lexeme]; held != nil {
			held.last = number - s.first
		} else {
			s.words[word.lexeme] = &sectionWord{first: number - s.first, last: number - s.first}
		}
	}
	pieces, starts = []int16{}, []int16{}
	here := map[pieceKey]int16{}
	for _, piece := range cutPlaces(places, s.marks) {
		key := keyOfPiece(piece)
		made, known := here[key]
		if !known {
			made, known = s.before[key]
		}
		if !known {
			if s.made == math.MaxInt16 {
				return nil, nil, fmt.Errorf("the section has more than %d pieces", math.MaxInt16)
			}
			s.made++
			made = s.made
			for _, place := range piece {
				for _, word := range place.words {
					held := s.words[word.lexeme]
					held.places = append(held.places, int32(made)<<16|int32(word.weight|(place.at-piece[0].at+1)))
				}
			}
		}
		here[key] = made
		pieces, starts = append(pieces, made), append(starts, int16(piece[0].at-1))
	}
	s.before = here
	return pieces, starts, nil
}

type sectionRow struct {
	words         []string
	spans, starts []int16
	places        []int32
}

func (s *wordSection) rows() []sectionRow {
	var rows []sectionRow
	var row sectionRow
	size := 0
	for _, lexeme := range slices.Sorted(maps.Keys(s.words)) {
		word := s.words[lexeme]
		row.words = append(row.words, lexeme)
		row.spans = append(row.spans, int16(word.first<<7|word.last))
		row.starts = append(row.starts, int16(len(row.places)))
		row.places = append(row.places, word.places...)
		if size += len(lexeme) + 8 + 4*len(word.places); size >= packedRowBytes {
			rows = append(rows, row)
			row, size = sectionRow{}, 0
		}
	}
	if len(row.words) > 0 {
		rows = append(rows, row)
	}
	return rows
}
