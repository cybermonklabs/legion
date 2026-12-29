package topology

import (
	"slices"

	"github.com/sjawhar/envoy/cievidence"
)

// RetiredStream is a stream the table declared once, which no build reads or writes any more. A hub
// can still hold it, so each server's file store keeps room for it, while no apply and no check
// touches it. A change of the table takes the name off once every stack that held it has deleted it.
type RetiredStream struct {
	Name string
	// MaxBytes and Replicas are the last that its row declared.
	MaxBytes int64
	Replicas int
	// Consumers are the durables its row declared.
	Consumers []string
	Source    string
}

var retired = []RetiredStream{{
	Name:      cievidence.RevisionsStream,
	MaxBytes:  48_424 << 20,
	Replicas:  Replicas,
	Consumers: []string{cievidence.DispatchDurable},
	Source:    "cybermonklabs/legion#12616 took its row off the table; dispatch://INFRA-7052/spec, \"s-revisions\", keeps the name here until its held delete is recorded on every stack that held it",
}}

// Retired are the streams off the table that a hub can still hold.
func Retired() []RetiredStream { return slices.Clone(retired) }
