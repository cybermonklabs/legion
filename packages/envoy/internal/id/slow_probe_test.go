package id_test

import (
	"testing"
	"time"
)

// INFRA-9347 probe, never merged: each case sleeps past the 60 s case limit.
func TestSlowProbeUnlisted(t *testing.T) { time.Sleep(61 * time.Second) }

func TestSlowProbeListed(t *testing.T) { time.Sleep(61 * time.Second) }
