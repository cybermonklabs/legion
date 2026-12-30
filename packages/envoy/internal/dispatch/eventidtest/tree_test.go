package eventidtest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestReadTreeHoldsEachValueOnce(t *testing.T) {
	const text = ` {"a\"}": [ "x,]}\\", {"k":-1.5e3 , "l" :true}, [ ] ],"e":{},"n" : null,"s":"\u0041"} `
	var shown []string
	var show func(at string, value treeValue)
	show = func(at string, value treeValue) {
		shown = append(shown, at+" "+string(value.raw))
		for index, held := range value.values {
			name := fmt.Sprint(index)
			if value.names != nil {
				name = value.names[index]
			}
			show(at+"/"+name, held)
		}
	}
	show("", readTree(json.RawMessage(text)))
	want := []string{
		" " + strings.TrimSpace(text),
		`/a"} [ "x,]}\\", {"k":-1.5e3 , "l" :true}, [ ] ]`, `/a"}/0 "x,]}\\"`, `/a"}/1 {"k":-1.5e3 , "l" :true}`, `/a"}/1/k -1.5e3`,
		`/a"}/1/l true`, `/a"}/2 [ ]`, `/e {}`, `/n null`, `/s "\u0041"`,
	}
	if !slices.Equal(shown, want) {
		t.Errorf("read\n%s\nwant\n%s", strings.Join(shown, "\n"), strings.Join(want, "\n"))
	}
}
