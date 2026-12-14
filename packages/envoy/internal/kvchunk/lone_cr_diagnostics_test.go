package kvchunk

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lonecr"
)

func TestLayoutDiagnosticSeparatesIdentityAndChecksum(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, value, identity, checksum string
	}{
		{"ordinary", "layout-alpha-beta", "layout-alpha-beta", "layout-alpha-beta"},
		{"lf", "layout-alpha\nbeta", "layout-alpha\nbeta", "layout-alpha\nbeta"},
		{"crlf", "layout-alpha\r\nbeta", "layout-alpha\r\nbeta", "layout-alpha\r\nbeta"},
		{"literal backslash r", `layout-alpha\rbeta`, `layout-alpha\rbeta`, `layout-alpha\rbeta`},
		{"leading", "\rlayout-alpha-beta", lonecr.LoneCRWords, "\nlayout-alpha-beta"},
		{"interior", "layout-alpha\rbeta", lonecr.LoneCRWords, "layout-alpha\nbeta"},
		{"trailing", "layout-alpha-beta\r", lonecr.LoneCRWords, "layout-alpha-beta\n"},
		{"mixed", "layout-alpha\r\nbeta\rgamma", lonecr.LoneCRWords, "layout-alpha\r\nbeta\ngamma"},
	} {
		for _, field := range []string{"generation", "checksum", "both"} {
			t.Run(form.name+"/"+field, func(t *testing.T) {
				layout := Layout{Generation: strings.Repeat("A", generationLength), Chunks: 1, Bytes: 1, SHA256: strings.Repeat("0", 64)}
				shown := layout
				if field != "checksum" {
					layout.Generation, shown.Generation = form.value, form.identity
				}
				if field != "generation" {
					layout.SHA256, shown.SHA256 = form.value, form.checksum
				}
				raw, err := json.Marshal(struct {
					Chunked Layout `json:"chunked"`
				}{Chunked: layout})
				if err != nil {
					t.Fatal(err)
				}
				before := bytes.Clone(raw)
				got, err := ReadLayout(raw)
				if !errors.Is(err, ErrDamaged) {
					t.Fatal("an invalid layout lost ErrDamaged")
				}
				want := fmt.Sprintf("%s: its manifest is no write's: %+v", ErrDamaged, shown)
				if err.Error() != want {
					t.Fatal("layout diagnostic did not protect only the generation and prepare only the checksum text")
				}
				if got != (Layout{}) {
					t.Fatal("a damaged layout was returned as usable")
				}
				if !bytes.Equal(raw, before) {
					t.Fatal("diagnostic rendering changed the manifest")
				}
			})
		}
	}
	t.Run("valid layout", func(t *testing.T) {
		layout := Layout{Generation: strings.Repeat("A", generationLength), Chunks: 1, Bytes: 1, SHA256: strings.Repeat("0", 64)}
		raw, err := json.Marshal(struct {
			Chunked Layout `json:"chunked"`
		}{Chunked: layout})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := ReadLayout(raw); err != nil || got != layout {
			t.Fatal("a valid layout no longer reads unchanged")
		}
	})
}
