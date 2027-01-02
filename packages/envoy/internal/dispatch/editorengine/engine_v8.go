//go:build editorengine && cgo && linux

package editorengine

import (
	"fmt"

	v8 "github.com/tommie/v8go"
)

// Started starts V8, runs one script in it and answers V8's version with the script's answer.
func Started() (string, error) {
	iso := v8.NewIsolate(v8.WithResourceConstraints(0, 128<<20))
	defer iso.Dispose()
	ctx := v8.NewContext(iso)
	defer ctx.Close()
	answer, err := ctx.RunScript(`[..."V8 runs"].map((letter) => letter.toUpperCase()).join("")`, "start.js")
	if err != nil {
		return "", fmt.Errorf("editorengine: starting V8: %w", err)
	}
	defer answer.Release()
	return v8.Version() + ": " + answer.String(), nil
}
