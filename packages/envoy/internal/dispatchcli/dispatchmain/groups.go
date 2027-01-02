package main

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/artifactcmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/commentcmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/corecmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/processcmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/projectcmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/resultcmd"
)

var groups = []dispatchcli.AddGroup{
	commentcmd.Add,
	corecmd.Add,
	artifactcmd.Add,
	processcmd.Add,
	projectcmd.Add,
	resultcmd.Add,
}
