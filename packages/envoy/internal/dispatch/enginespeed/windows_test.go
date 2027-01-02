package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

func TestTwoChangesAtTheEndOfACellThatMeetGiveWhatTheWholeTableGives(t *testing.T) {
	engine := newEngine(mdengine.Config{Instances: 1})
	defer engine.Close()
	words := make([]string, 90)
	for at := range words {
		words[at] = fmt.Sprintf("road%d", at)
	}
	text := "| a | b |\n| --- | --- |\n| " + strings.Join(words, " ") + " | two three four |"
	table := engineReader{engine}.read(text, newClock()).blocks[0]
	at := strings.Index(text, "four")
	changes := changedBlock{Changes: []oneChange{{at, at + 4, ""}, {at + 4, at + 5, "five "}}}
	got, err := changeBlock(engine, "upload blocks", table, text, changes, newClock())
	if err != nil {
		t.Fatal(err)
	}
	changes.uncut = true
	whole, err := changeBlock(engine, "upload blocks", table, text, changes, newClock())
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(text, "four", "five", 1); got.text != want || whole.text != want {
		t.Errorf("the table is %q, as a whole %q, want %q", got.text, whole.text, want)
	}
}
