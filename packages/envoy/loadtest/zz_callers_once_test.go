package main

import (
	"os"
	"testing"
)

func TestZZApplyCallersOnce(t *testing.T) {
	ratesPath := os.Getenv("ZZ_RATES")
	if ratesPath == "" {
		t.Skip("ZZ_RATES unset")
	}
	var w issueReadsWorkload
	if err := readJSONFile("issue-reads-workload.json", &w); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("ZZ_ROUNDTRIP") != "" {
		if err := writeJSONOut(os.Getenv("ZZ_ROUNDTRIP"), w, false); err != nil {
			t.Fatal(err)
		}
		return
	}
	var rates ratesFile
	if err := readJSONFile(ratesPath, &rates); err != nil {
		t.Fatal(err)
	}
	for index := range w.Variants {
		if w.Variants[index].Name == "v1-issue-read" {
			withCallers(&w.Variants[index], rates.Entries)
		}
	}
	if err := writeJSONOut("issue-reads-workload.json", w, false); err != nil {
		t.Fatal(err)
	}
}
