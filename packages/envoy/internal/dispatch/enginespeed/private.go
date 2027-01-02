package main

import (
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
)

// private holds while the command reads documents that someone wrote. It then prints words of this
// source, numbers, sizes and times, and no error's own words.
var private bool

type field struct {
	name  string
	value any
}

// tell prints one line of numbers and words of this source.
func tell(kind string, fields ...field) {
	var out strings.Builder
	out.WriteString(kind)
	for _, f := range fields {
		switch value := f.value.(type) {
		case int, bool:
			fmt.Fprintf(&out, " %s=%v", f.name, value)
		case float64:
			fmt.Fprintf(&out, " %s=%.3f", f.name, value)
		case word:
			fmt.Fprintf(&out, " %s=%s", f.name, value)
		default:
			panic("tell prints no such value")
		}
	}
	fmt.Println(out.String())
}

// word is a word of this source, never of a document.
type word string

var spaces = regexp.MustCompile(`[^a-z0-9]+`)

func wordOf(known string) word { return word(spaces.ReplaceAllString(strings.ToLower(known), "_")) }

// guarded ends the process without an error's own words if it reads documents.
func guarded() {
	failure := recover()
	if failure == nil {
		return
	}
	if !private {
		panic(failure)
	}
	callers := make([]uintptr, 12)
	frames := runtime.CallersFrames(callers[:runtime.Callers(3, callers)])
	for {
		frame, more := frames.Next()
		fmt.Printf("FAILED at=%s:%d\n", frame.File[strings.LastIndexByte(frame.File, '/')+1:], frame.Line)
		if !more {
			break
		}
	}
	os.Exit(3)
}
