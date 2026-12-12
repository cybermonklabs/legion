//go:build engineparity

package judge

// The broker extract dump: specExtract at one revision for each text input. The baseline reads
// Markdown itself; the head receives the outline Dispatch's own documentOutline gave the same
// text (callers/api), as the spec text route serves it. A head input without that outline is
// refused, as an older server's answer is handed to a person.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"syscall"
	"testing"
)

var paritySpecCheckOutline func(string, json.RawMessage) error

type paritySpecInput struct {
	ID      string          `json:"id"`
	Source  string          `json:"source"`
	MD      *string         `json:"md"`
	Outline json.RawMessage `json:"outline,omitempty"`
}

type paritySpecRefusal struct {
	Types   []string `json:"types,omitempty"`
	Message string   `json:"message"`
	Panic   bool     `json:"panic,omitempty"`
}

type paritySpecFact struct {
	Value   *string            `json:"value,omitempty"`
	Refusal *paritySpecRefusal `json:"refusal,omitempty"`
}

type paritySpecRecord struct {
	ID     string                    `json:"id"`
	Source string                    `json:"source"`
	Facts  map[string]paritySpecFact `json:"facts,omitempty"`
}

// Reflection lets one instrument call the baseline's specExtract(markdown) and the head's
// specExtract(markdown, outline) without reimplementing either section rule.
func paritySpecOf(input paritySpecInput) (fact paritySpecFact) {
	defer func() {
		if recover() != nil {
			fact = paritySpecFact{Refusal: &paritySpecRefusal{Message: "panic", Panic: true}}
		}
	}()
	extract := reflect.ValueOf(specExtract)
	args := []reflect.Value{reflect.ValueOf(*input.MD)}
	if extract.Type().NumIn() == 2 {
		if input.Outline == nil {
			return paritySpecFact{Refusal: &paritySpecRefusal{Message: "no outline"}}
		}
		outline := reflect.New(extract.Type().In(1))
		if json.Unmarshal(input.Outline, outline.Interface()) != nil {
			return paritySpecFact{Refusal: &paritySpecRefusal{Message: "outline does not decode"}}
		}
		if paritySpecCheckOutline == nil {
			return paritySpecFact{Refusal: &paritySpecRefusal{Message: "no outline validator"}}
		}
		if err := paritySpecCheckOutline(*input.MD, input.Outline); err != nil {
			return paritySpecFact{Refusal: &paritySpecRefusal{Message: "outline refused", Types: []string{fmt.Sprintf("%T", err)}}}
		}
		args = append(args, outline.Elem())
	}
	value := extract.Call(args)[0].String()
	return paritySpecFact{Value: &value}
}

func paritySpecDump(inPath, outPath string) error {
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
		var input paritySpecInput
		if json.Unmarshal(scanner.Bytes(), &input) != nil {
			return fmt.Errorf("input line %d is no JSON object", line)
		}
		record := paritySpecRecord{ID: input.ID, Source: input.Source}
		if input.MD != nil {
			record.Facts = map[string]paritySpecFact{"spec_extract": paritySpecOf(input)}
		}
		if encoder.Encode(record) != nil {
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

func paritySpecUsage() string {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return fmt.Sprintf(`{"cpu":%d,"rss":%d}`, (usage.Utime.Nano()+usage.Stime.Nano())/1000, int64(usage.Maxrss)*1024)
}

func TestEngineParitySpecExtract(t *testing.T) {
	if os.Getenv("ENGINE_PARITY_SERVE") == "1" {
		fmt.Printf("engine-parity-ready %s\n", paritySpecUsage())
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			var request struct{ In, Out string }
			if json.Unmarshal(scanner.Bytes(), &request) != nil {
				t.Fatal("request is no JSON object")
			}
			if err := paritySpecDump(request.In, request.Out); err != nil {
				t.Fatal(err)
			}
			fmt.Printf("engine-parity-done %s\n", paritySpecUsage())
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
	if err := paritySpecDump(in, out); err != nil {
		t.Fatal(err)
	}
}
