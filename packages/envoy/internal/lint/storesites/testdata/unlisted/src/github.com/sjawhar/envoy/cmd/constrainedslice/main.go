package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

func main() {}

func consume[S ~[]adapter.Opener](values S) {
	var opener contract.Opener
	for _, opener = range values {
		opener.Open("envoy_ranged")
	}
}
