package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestAListOfAddressesNamesAtLeastOne(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (PACE_WORD).
	t.Setenv(wordVariable, "word")
	if got, want := addresses(" n1:1, n2:2,,n3:3 ,"), []string{"n1:1", "n2:2", "n3:3"}; !slices.Equal(got, want) {
		t.Errorf("the list names %q, want %q", got, want)
	}
	for _, list := range []string{"-servers", "-log-servers", "-clocks"} {
		args := []string{"-listen=127.0.0.1:0", "-out=" + t.TempDir(), "-servers=nats://n1:4222", list + "= , "}
		var words bytes.Buffer
		if code := run(t.Context(), args, &words); code != 2 || !strings.Contains(words.String(), list+` is " , ", which names no address`) {
			t.Errorf("%s with no address ends with %d and %q", list, code, words.String())
		}
	}
}
