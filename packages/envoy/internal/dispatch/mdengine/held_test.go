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
