// Package labelfold compares issue labels without regard to case, one way for every reader: a
// label's key maps each rune to the least rune of its simple case folding, and a read keeps an
// issue whose labels hold every picked key.
package labelfold

import (
	"strings"
	"unicode"
)

// Key is the label folded to the least rune of each rune's simple case folding, which two labels
// that differ only by case share.
func Key(label string) string {
	return strings.Map(leastFold, label)
}

func leastFold(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return least
}

// Picks are the keys of picked labels, and the translate map (From to To) that folds every case
// of their runes in a stored label to the rune its key holds.
type Picks struct {
	Keys     []string
	From, To string
}

// Of folds picked labels to their keys and the translate map that folds stored labels the same way.
func Of(labels []string) Picks {
	picks := Picks{Keys: make([]string, len(labels))}
	var from, to strings.Builder
	seen := make(map[rune]struct{})
	for index, label := range labels {
		picks.Keys[index] = Key(label)
		for _, r := range picks.Keys[index] {
			if _, added := seen[r]; added {
				continue
			}
			least := leastFold(r)
			f := r
			for {
				seen[f] = struct{}{}
				from.WriteRune(f)
				to.WriteRune(least)
				if f = unicode.SimpleFold(f); f == r {
					break
				}
			}
		}
	}
	picks.From, picks.To = from.String(), to.String()
	return picks
}

// Picked reports whether any label is picked.
func (picks Picks) Picked() bool { return len(picks.Keys) > 0 }

// CarriesEvery is a condition that labels, a text[] column, holds every picked key: keys binds the
// keys as a text[], and from and to the translate map as text.
func CarriesEvery(labels, keys, from, to string) string {
	return `(cardinality(` + labels + `) > 0 and translate(` + labels + `::text, ` + from + `, ` + to + `)::text[] @> ` + keys + `)`
}
