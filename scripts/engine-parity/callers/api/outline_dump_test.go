//go:build engineparity

package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"syscall"
	"testing"
)

func parityOutlineDump(inPath, outPath string) error {
	in, err := os.Open(inPath)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(outPath)
	if err != nil {
		return err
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
			Outline        json.RawMessage `json:"outline,omitempty"`
			OutlineRefusal string          `json:"outline_refusal,omitempty"`
		}
		if json.Unmarshal(scanner.Bytes(), &input) != nil {
			return fmt.Errorf("input line %d is no JSON object", line)
		}
		if input.MD != nil {
			outline, err := documentOutline(*input.MD)
			if err != nil {
				input.OutlineRefusal = fmt.Sprintf("%T", err)
			} else if input.Outline, err = json.Marshal(outline); err != nil {
				return fmt.Errorf("outline line %d does not encode", line)
			}
		}
		if encoder.Encode(input) != nil {
			return fmt.Errorf("record line %d does not encode", line)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if err := writer.Flush(); err != nil {
		return err
	}
	return out.Close()
}

func parityOutlineUsage() string {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return fmt.Sprintf(`{"cpu":%d,"rss":%d}`, (usage.Utime.Nano()+usage.Stime.Nano())/1000, int64(usage.Maxrss)*1024)
}

func TestEngineParitySpecOutlines(t *testing.T) {
	if os.Getenv("ENGINE_PARITY_SERVE") == "1" {
		fmt.Printf("engine-parity-ready %s\n", parityOutlineUsage())
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			var request struct{ In, Out string }
			if json.Unmarshal(scanner.Bytes(), &request) != nil {
				t.Fatal("request is no JSON object")
			}
			if err := parityOutlineDump(request.In, request.Out); err != nil {
				t.Fatal(err)
			}
			fmt.Printf("engine-parity-done %s\n", parityOutlineUsage())
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		return
	}
	in, out := os.Getenv("ENGINE_PARITY_INPUT"), os.Getenv("ENGINE_PARITY_OUT")
	if in == "" || out == "" {
		t.Skip("the parity driver supplies input and output paths")
	}
	if err := parityOutlineDump(in, out); err != nil {
		t.Fatal(err)
	}
}
