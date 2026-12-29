package api

import "sync/atomic"

var zzForm atomic.Int32

const (
	zzHead = iota
	zzMain
	zzBefore
	zzListed
	zzPlain
)
