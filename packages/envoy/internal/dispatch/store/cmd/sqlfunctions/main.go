package main

import (
	"log"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/functionlist"
)

func main() {
	log.SetFlags(0)
	classes, err := functionlist.Read(os.DirFS("."), "migrations")
	if err != nil {
		log.Fatal(err)
	}
	source, err := functionlist.Source(classes)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("sqlfunctions_generated.go", source, 0o644); err != nil {
		log.Fatal(err)
	}
}
