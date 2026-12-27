package main

import (
	"fmt"
	"os"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 5 && os.Args[1] == "native":
		err = generateNative(os.Args[2], os.Args[3], os.Args[4])
	case len(os.Args) == 5 && os.Args[1] == "generate":
		err = generate(os.Args[2], os.Args[3], os.Args[4])
	case len(os.Args) == 5 && os.Args[1] == "manifest":
		err = finishManifest(os.Args[2], os.Args[3], os.Args[4])
	default:
		fmt.Fprintln(os.Stderr, "indexgen: expected native OUTPUT CONFIG EXECROOT, generate OUTPUT CONFIG EXECROOT or manifest OUTPUT CONFIG EXECROOT")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "indexgen:", err)
		os.Exit(1)
	}
}
