package main

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/artifactcmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/corecmd"
)

var groups = []dispatchcli.AddGroup{
	corecmd.Add,
	artifactcmd.Add,
}
