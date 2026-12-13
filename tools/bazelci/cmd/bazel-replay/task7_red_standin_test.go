package main

import (
	"context"
	"errors"
	"io"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

type failedTarget struct { Label, Status string; Inputs, FailedInputKeys []string }
type executedSpawn struct { Key string; CacheHit bool }
type executedTarget struct { Label, Status string; Spawns []executedSpawn }
type eventMetadata struct { unposted, deleted []string; optionsErr error }

func failedTargets(*bep.Stream, []string, func([]string) (*Graph, error)) ([]failedTarget, string) { return nil, "" }
func failedInputKeys(*bep.Stream, *execlog.Log, string) []string { return nil }
func executedTargets(*bep.Stream, *execlog.Log) ([]executedTarget, bool) { return nil, false }
func readEventMetadata(string) (eventMetadata, error) { return eventMetadata{}, nil }
func workspacePackages(string, []string) ([]string, error) { return nil, nil }
func resolveInputs(string, []string) ([]string, error) { return nil, nil }
func queryGraph(context.Context, string, []string, []string, string, []string, io.Writer) (*Graph, error) { return nil, errors.New("writer not implemented") }
func (*Graph) repositoryInputs(string) (map[string]int32, bool, error) { return nil, false, nil }
func (*Graph) files(string, map[string]int32) ([]string, error) { return nil, nil }
