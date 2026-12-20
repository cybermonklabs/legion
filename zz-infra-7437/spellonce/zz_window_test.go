package pmdoc

// Throwaway for INFRA-7437: the lengths of the window row's render, base bytes and fitted
// spelling, for a few stepped-title blocks. Never committed.

import (
	"fmt"
	"strings"
	"testing"
)

func TestZZWindowLengths(t *testing.T) {
	for _, stepped := range []string{
		"see [x](https://u.test \"a\n&#10;b\")\n\n" + strings.Repeat("` &\n`` ` [x](https://u.test \"a\nb\")\n\n", 10),
		"` &\n`` ` [x](https://u.test \"a\nb\")\n\n",
		"` &\n`` ` [x](https://u.test 'a\nb')\n\n",
		"`` ` `` [x](https://u.test \"a\nb\")\n\n",
		"` &\n` [x](https://u.test \"a\nb\")\n\n",
		"`&\n`` ` [x](https://u.test \"a\nb\")\n\n",
	} {
		parsed, err := ParseForWrite(stepped, nil)
		if err != nil {
			fmt.Printf("ZZW %q parse: %v\n", stepped, err)
			continue
		}
		tree := cloneNode(parsed)
		EnsureBlockIDs(tree)
		render, _, err := RenderWithBlockOffsets(tree)
		if err != nil {
			fmt.Printf("ZZW %q render: %v\n", stepped, err)
			continue
		}
		base, err := BaseBytes(tree)
		if err != nil {
			fmt.Printf("ZZW %q base: %v\n", stepped, err)
		}
		for _, room := range []int{len(render) - 1, len(render) - 3, len(render) - 4, len(base)} {
			spelling, err := Form{}.Within(room).Spell(tree)
			fmt.Printf("ZZW %q render=%d base=%d room=%d fitted=%v fits=%v spelled=%d losses=%d err=%v\n", stepped, len(render), len(base), room, spelling.Fitted, spelling.Fits, len(spelling.Markdown), len(spelling.Losses), err)
		}
	}
}
