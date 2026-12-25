package main

import (
	_ "github.com/sjawhar/envoy/cicase"
	_ "github.com/sjawhar/envoy/fixtureenv" // want "cannot import github.com/sjawhar/envoy/fixtureenv"
	_ "github.com/sjawhar/envoy/githubtest"
	_ "github.com/sjawhar/envoy/logtest"
	_ "github.com/sjawhar/envoy/testnkeys"
	_ "github.com/sjawhar/envoy/testport" // want "cannot import github.com/sjawhar/envoy/testport"
	_ "github.com/sjawhar/envoy/testskip"
	_ "github.com/sjawhar/envoy/testtmp" // want "cannot import github.com/sjawhar/envoy/testtmp"
)

func main() {}
