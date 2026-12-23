// Command sqlfunctions regenerates the Dispatch store's SQL function inventory and the keyed-write
// rule's list of writing SQL functions, from the directory of the store.
package main

import (
	"log"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/functionlist"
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
	analyzerSource, err := functionlist.AnalyzerSource(classes)
	if err != nil {
		log.Fatal(err)
	}
	for path, content := range map[string][]byte{
		"sqlfunctions_generated.go":                            source,
		"../../lint/keyedwrite/writing_functions_generated.go": analyzerSource,
	} {
		if err := os.WriteFile(path, content, 0644); err != nil {
			log.Fatal(err)
		}
	}
}
