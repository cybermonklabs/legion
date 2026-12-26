package main

import (
	"github.com/sjawhar/envoy/internal/contract"
	"github.com/sjawhar/envoy/internal/privateconsumer"
)

type opener interface {
	Open(bucket string) error
}

var (
	_ contract.Opener
	_ opener
)

func main() {
	var unregistered contract.LocalOpener
	privateconsumer.Run(unregistered)
}
