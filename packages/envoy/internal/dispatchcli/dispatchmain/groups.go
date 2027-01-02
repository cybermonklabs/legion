package main

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/corecmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/processcmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/projectcmd"
)

var groups = []dispatchcli.AddGroup{
	corecmd.Add,
	processcmd.Add,
	projectcmd.Add,
}
