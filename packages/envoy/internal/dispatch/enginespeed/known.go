package main

import (
	"crypto/sha256"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// known are the texts of blocks that the engine reads and writes with the same bytes, by their
// checksum. Its writer escapes each sign that could pair, so a stretch of such a text reads alone as
// it reads in the block.
var known = struct {
	sync.Mutex
	texts map[[sha256.Size]byte]bool
}{texts: map[[sha256.Size]byte]bool{}}

func know(text string, is bool) {
	sum := sha256.Sum256([]byte(text))
	known.Lock()
	defer known.Unlock()
	known.texts[sum] = is
}

func isKnown(text string) (is, checked bool) {
	sum := sha256.Sum256([]byte(text))
	known.Lock()
	defer known.Unlock()
	is, checked = known.texts[sum]
	return is, checked
}

// learn has the engine check a text that no one checked. It stands for the check of all stored blocks
// before the switch, so its time does not count.
func learn(engine *mdengine.Engine, text string) {
	if _, checked := isKnown(text); !checked {
		know(text, writesBack(engine, text))
	}
}

func writesBack(engine *mdengine.Engine, text string) bool {
	var notes []string
	for _, found := range reference.FindAllStringSubmatch(text, -1) {
		notes = append(notes, found[1])
	}
	lists := []string{""}
	if strings.HasPrefix(text, "+ ") || strings.HasPrefix(text, "* ") || dotted.MatchString(strings.Replace(text, ")", ".", 1)) {
		lists = []string{"", "+ z", "1. z", "1) z"}
	}
	for _, before := range lists {
		if spell(engine, "", text, notes, before).Markdown == text {
			return true
		}
	}
	return false
}
