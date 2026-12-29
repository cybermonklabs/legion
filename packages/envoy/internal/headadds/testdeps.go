package main

import (
	"errors"
	"io"
	"reflect"
	"regexp"
	"time"
)

type testDeps struct{}

var errNotTestBinary = errors.New("headadds writes no profile or test log and runs no fuzzing")

type corpusEntry = struct {
	Parent     string
	Path       string
	Data       []byte
	Values     []any
	Generation int
	IsSeed     bool
}

func (testDeps) ImportPath() string { return "" }

func (testDeps) ModulePath() string { return "" }

func (testDeps) MatchString(pattern, name string) (bool, error) {
	return regexp.MatchString(pattern, name)
}

func (testDeps) SetPanicOnExit0(bool) {}

func (testDeps) StartCPUProfile(io.Writer) error { return errNotTestBinary }

func (testDeps) StopCPUProfile() {}

func (testDeps) StartTestLog(io.Writer) {}

func (testDeps) StopTestLog() error { return errNotTestBinary }

func (testDeps) WriteProfileTo(string, io.Writer, int) error { return errNotTestBinary }

func (testDeps) CoordinateFuzzing(time.Duration, int64, time.Duration, int64, int, []corpusEntry, []reflect.Type, string, string) error {
	return errNotTestBinary
}

func (testDeps) RunFuzzWorker(func(corpusEntry) error) error { return errNotTestBinary }

func (testDeps) ReadCorpus(string, []reflect.Type) ([]corpusEntry, error) {
	return nil, errNotTestBinary
}

func (testDeps) CheckCorpus([]any, []reflect.Type) error { return nil }

func (testDeps) ResetCoverage() {}

func (testDeps) SnapshotCoverage() {}

func (testDeps) InitRuntimeCoverage() (string, func(string, string) (string, error), func() float64) {
	return "", nil, nil
}
