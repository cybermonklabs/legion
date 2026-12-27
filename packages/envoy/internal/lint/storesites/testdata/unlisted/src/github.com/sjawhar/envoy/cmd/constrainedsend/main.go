package main

import (
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
)

func main() {}

func consume[C ~chan contract.Opener | ~chan<- contract.Opener](values C, value adapter.Opener) {
	values <- value
}
