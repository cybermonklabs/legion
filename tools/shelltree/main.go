package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"mvdan.cc/sh/v3/syntax"
)

func main() {
	if err := printTrees(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "shelltree:", err)
		os.Exit(1)
	}
}

func printTrees(scripts io.Reader, answers io.Writer) error {
	var texts []string
	if err := json.NewDecoder(scripts).Decode(&texts); err != nil {
		return fmt.Errorf("read the JSON array of scripts: %w", err)
	}
	lines := make([][]byte, len(texts))
	var taken atomic.Int64
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for at := taken.Add(1) - 1; at < int64(len(texts)); at = taken.Add(1) - 1 {
				lines[at] = answer(texts[at])
			}
		})
	}
	workers.Wait()
	out := bufio.NewWriter(answers)
	for _, line := range lines {
		_, _ = out.Write(line)
	}
	return out.Flush()
}

func answer(text string) []byte {
	var line bytes.Buffer
	node, err := syntax.NewParser(syntax.KeepComments(true), syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(text), "")
	if err != nil {
		line.WriteString(`{"error":`)
		writeString(&line, err.Error())
	} else {
		line.WriteString(`{"tree":`)
		writeValue(&line, reflect.ValueOf(node), true)
	}
	line.WriteString("}\n")
	return line.Bytes()
}

var positionType = reflect.TypeFor[syntax.Pos]()

// writeValue writes what typedjson.Encode writes, without the positions that no reader of the scan
// uses: typedjson makes a new struct type for each node, which took most of the scan's time.
func writeValue(line *bytes.Buffer, value reflect.Value, typed bool) {
	switch value.Kind() {
	case reflect.Interface:
		writeValue(line, value.Elem(), true)
	case reflect.Pointer:
		writeValue(line, value.Elem(), typed)
	case reflect.Struct:
		writeStruct(line, value, typed)
	case reflect.Slice:
		for i := range value.Len() {
			line.WriteByte("[,"[min(i, 1)])
			writeValue(line, value.Index(i), false)
		}
		line.WriteByte(']')
	case reflect.Bool:
		line.WriteString(strconv.FormatBool(value.Bool()))
	case reflect.String:
		writeString(line, value.String())
	case reflect.Uint8, reflect.Uint32:
		if operator, ok := reflect.TypeAssert[fmt.Stringer](value); ok {
			writeString(line, operator.String())
			return
		}
		line.WriteString(strconv.FormatUint(value.Uint(), 10))
	default:
		panic("a syntax tree holds a " + value.Kind().String())
	}
}

func writeStruct(line *bytes.Buffer, value reflect.Value, typed bool) {
	separator := byte('{')
	key := func(name string) {
		line.WriteByte(separator)
		separator = ','
		line.WriteString(`"` + name + `":`)
	}
	if typed {
		key("Type")
		writeString(line, value.Type().Name())
	}
	if node, ok := reflect.TypeAssert[syntax.Node](value.Addr()); ok {
		if at := node.Pos(); at.IsValid() {
			key("Pos")
			fmt.Fprintf(line, `{"Offset":%d,"Line":%d}`, at.Offset(), at.Line())
		}
		if at := node.End(); at.IsValid() {
			key("End")
			fmt.Fprintf(line, `{"Offset":%d}`, at.Offset())
		}
	}
	for field, held := range value.Fields() {
		if field.Type == positionType || held.IsZero() || held.Kind() == reflect.Slice && held.Len() == 0 {
			continue
		}
		key(field.Name)
		writeValue(line, held, false)
	}
	if separator == '{' {
		line.WriteByte('{')
	}
	line.WriteByte('}')
}

func writeString(line *bytes.Buffer, text string) {
	quoted, err := json.Marshal(text)
	if err != nil {
		panic(err)
	}
	line.Write(quoted)
}
