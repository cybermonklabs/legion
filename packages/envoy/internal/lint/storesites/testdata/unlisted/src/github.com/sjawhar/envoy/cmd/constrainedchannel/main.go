package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

func main() {}

func consume[C ~chan adapter.Opener | ~<-chan adapter.Opener](values C) {
	var opener contract.Opener
	for opener = range values {
		opener.Open("envoy_ranged")
	}
}
