package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

func main() {}

func consume[P ~*[2]adapter.Opener](values P) {
	var opener contract.Opener
	for _, opener = range values {
		opener.Open("envoy_ranged")
	}
}
