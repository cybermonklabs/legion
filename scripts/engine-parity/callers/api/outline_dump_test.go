//go:build engineparity

package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

func TestEngineParitySpecOutlines(t *testing.T) {
	inPath, outPath := os.Getenv("ENGINE_PARITY_INPUT"), os.Getenv("ENGINE_PARITY_OUT")
	if inPath == "" || outPath == "" {
		t.Skip("the parity driver supplies input and output paths")
	}
	in, err := os.Open(inPath)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	writer := bufio.NewWriter(out)
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 1<<20), 1<<30)
	line := 0
	for scanner.Scan() {
		line++
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var input struct {
			ID             string          `json:"id"`
			Source         string          `json:"source"`
			MD             *string         `json:"md,omitempty"`
			Tree           json.RawMessage `json:"tree,omitempty"`
			Expect         json.RawMessage `json:"expect,omitempty"`
			Outline        json.RawMessage `json:"outline,omitempty"`
			OutlineRefusal string          `json:"outline_refusal,omitempty"`
		}
		if json.Unmarshal(scanner.Bytes(), &input) != nil {
			t.Fatalf("input line %d is no JSON object", line)
		}
		if input.MD != nil {
			outline, err := documentOutline(*input.MD)
			if err != nil {
				input.OutlineRefusal = fmt.Sprintf("%T", err)
			} else {
				input.Outline, err = json.Marshal(outline)
				if err != nil {
					t.Fatalf("outline line %d does not encode", line)
				}
			}
		}
		if encoder.Encode(input) != nil {
			t.Fatalf("record line %d does not encode", line)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
