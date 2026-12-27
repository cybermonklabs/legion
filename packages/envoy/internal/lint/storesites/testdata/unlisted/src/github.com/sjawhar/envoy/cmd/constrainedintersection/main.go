package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

type choices interface {
	~[]adapter.LocalOpener | ~[]adapter.Opener
}

type selected interface {
	choices
	~[]adapter.Opener
}

func main() {}

func consume[S selected](values S) {
	var opener contract.Opener
	for _, opener = range values {
		opener.Open("envoy_ranged")
	}
}
