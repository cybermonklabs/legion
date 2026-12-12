//go:build cgo

// Package mdengine is a stand-in for the Markdown engine host: it links V8 through v8go and runs
// one script, so the build infrastructure can be checked before the real package exists.
package mdengine

import (
	v8 "github.com/tommie/v8go"
)

// Eval runs src in a fresh V8 isolate and returns the result as a string.
func Eval(src string) (string, error) {
	iso := v8.NewIsolate()
	defer iso.Dispose()
	ctx := v8.NewContext(iso)
	defer ctx.Close()
	val, err := ctx.RunScript(src, "stand-in.js")
	if err != nil {
		return "", err
	}
	return val.String(), nil
}
