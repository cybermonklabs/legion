//go:build cgo

package mdengine

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

const aFewWords = "The quiet river **carries** seven lanterns past the gate."

func TestManyCallsLeaveNothingInAnInstance(t *testing.T) {
	table := "| a | b |\\n| --- | --- |\\n| " + aFewWords + " | %[1]d |"
	for name, request := range map[string]string{
		"write":              `{"op":"write","doc":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"as ever %[1]d"}]}]}}`,
		"upload a paragraph": `{"op":"upload","parts":[{"markdown":"` + aFewWords + ` %[1]d","whole":true}]}`,
		"upload a table":     strings.ReplaceAll(`{"op":"upload","parts":[{"markdown":"`+table+`","whole":true}]}`, `\\n`, `\n`),
	} {
		for _, clock := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a clock %v", name, clock), func(t *testing.T) {
				engine := limited(t, Config{Instances: 1, Clock: clock})
				used := func(calls int) int {
					for index := range calls {
						if got, err := engine.Call(context.Background(), fmt.Appendf(nil, request, index)); err != nil || strings.Contains(got, `"error":{`) {
							t.Fatalf("the call answers %q, %v", got, err)
						}
					}
					inst, err := engine.acquire(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					defer engine.release(inst, false)
					inst.iso.LowMemoryNotification()
					return int(inst.iso.GetHeapStatistics().UsedHeapSize)
				}
				const calls = 10_000
				first := used(2_000)
				grown := used(calls) - first
				t.Logf("%d calls left %d bytes, %.1f for each", calls, grown, float64(grown)/calls)
				if grown > 4*calls {
					t.Errorf("%d calls left %d bytes", calls, grown)
				}
			})
		}
	}
}

func TestARefusedDocumentLeavesNothingInTheNextAnswer(t *testing.T) {
	engine := limited(t, Config{Instances: 1})
	ask := func(request string) (answer string, refused bool) {
		got, err := engine.Call(context.Background(), []byte(request))
		if err != nil {
			t.Fatal(err)
		}
		return got, strings.Contains(got, `"error":{`)
	}
	other := `{"type":"paragraph","content":[{"type":"text","text":"of another document"}]}`
	own := `{"type":"paragraph","content":[{"type":"text","text":"as ever"}]}`
	item := `{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false,"checked":null},"content":[` + own + `]}`
	next := []string{
		`{"op":"write","doc":{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[` + item + `]},` + own + `]}}`,
		`{"op":"upload","parts":[{"markdown":"- as ever\n\n> **as** ever","whole":true}]}`,
		`{"op":"edit blocks","blocks":[{"block":` + own + `,"changes":[{"from":3,"to":3,"with":" new"}]}]}`,
	}
	before := make([]string, len(next))
	for index, request := range next {
		answer, refused := ask(request)
		if refused {
			t.Fatalf("a right request answers %.300s", answer)
		}
		before[index] = answer
	}
	for name, request := range map[string]string{
		"write a typed block without an id":     `{"op":"write","doc":{"type":"doc","content":[` + other + `,{"type":"blockquote","content":[` + other + `,{"type":"callout","attrs":{"kind":"note","blockId":null},"content":[` + other + `]}]}]}}`,
		"read a typed block of an unknown kind": `{"op":"upload","parts":[{"markdown":"> of another document\n>\n> :::nothing{#c1}\n> of another document\n> :::","whole":true}]}`,
		"read a typed block without an id":      `{"op":"read","markdown":"> of another document\n>\n> :::callout{kind=\"note\"}\n> of another document\n> :::"}`,
	} {
		for index, right := range next {
			if answer, refused := ask(request); !refused {
				t.Errorf("%s is not refused: %.300s", name, answer)
			}
			if answer, _ := ask(right); answer != before[index] {
				t.Errorf("after the refusal to %s the next answer is\n%s\nwant\n%s", name, answer, before[index])
			}
		}
	}
}
