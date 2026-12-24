package pmdoc

import "sync/atomic"

var parseWork atomic.Uint64
var renderWork atomic.Uint64
var updateWork atomic.Uint64

var scanWork atomic.Uint64

func ParseWork() uint64 { return parseWork.Load() }

func RenderWork() uint64 { return renderWork.Load() }

func UpdateWork() uint64 { return updateWork.Load() }

func ScanWork() uint64 { return scanWork.Load() }

func indexByteWork(length, found int) uint64 {
	return indexWork(length, found, 1)
}

func indexWork(length, found, matchLength int) uint64 {
	if found < 0 {
		return uint64(length)
	}
	return uint64(found + matchLength)
}
