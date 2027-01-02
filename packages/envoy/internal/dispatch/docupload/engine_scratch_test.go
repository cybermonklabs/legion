package docupload_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	scratchengine "github.com/sjawhar/envoy/internal/dispatch/docupload/scratch_engine"
)

var theBun = sync.OnceValues(scratchengine.Open)

func bunOf(t testing.TB) doctext.Codec {
	codec, err := theBun()
	if err != nil {
		t.Skip(err)
	}
	return tallied{codec}
}

type tallied struct{ doctext.Codec }

type talliedEditor struct{ doctext.Editor }

func (c tallied) Editor() (doctext.Editor, bool) {
	editor, answers := c.Codec.Editor()
	return talliedEditor{editor}, answers
}

func (e talliedEditor) Edit(ctx context.Context, request []byte) ([]byte, error) {
	answered, err := e.Editor.Edit(ctx, request)
	var given, answer struct{ Paragraphs [][]json.RawMessage }
	if err != nil || json.Unmarshal(request, &given) != nil || json.Unmarshal(answered, &answer) != nil {
		return answered, err
	}
	tallying.Lock()
	defer tallying.Unlock()
	for index, one := range given.Paragraphs {
		kind := "refused"
		if index < len(answer.Paragraphs) && answer.Paragraphs[index] != nil {
			kind = "taken"
		} else if refusals++; refusals <= 40 {
			fmt.Printf("refused %s\n", one)
		}
		tally[kind]++
	}
	return answered, nil
}

var (
	tallying sync.Mutex
	refusals int
	tally    = map[string]int{}
)
