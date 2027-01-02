package main

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/corecmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/issuecmd"
	"github.com/sjawhar/envoy/internal/dispatchcli/processcmd"
)

var groups = []dispatchcli.AddGroup{
	corecmd.Add,
	issuecmd.Add,
	processcmd.Add,
}
