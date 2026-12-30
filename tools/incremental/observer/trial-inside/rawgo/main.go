// rawgo looks at two files, one by the standard library and one by a call of its own.
package main

import (
	"os"
	"unsafe"
)

func raw(path *byte) int64

func main() {
	if _, err := os.Stat("/etc/hostname"); err != nil {
		panic(err)
	}
	path := []byte("/etc/hosts\x00")
	if fd := raw(unsafe.SliceData(path)); fd < 0 {
		os.Exit(1)
	}
}
