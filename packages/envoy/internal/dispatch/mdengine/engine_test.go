//go:build cgo

package mdengine

import "testing"

func TestEvalRunsAScriptInV8(t *testing.T) {
	got, err := Eval("1+1")
	if err != nil {
		t.Fatal(err)
	}
	if got != "2" {
		t.Fatalf("Eval(1+1) = %q, want 2", got)
	}
}
