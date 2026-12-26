package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

func main() {
	var opener contract.LocalOpener = adapter.LocalOpener{}
	opener.Open("not_a_store")
}
