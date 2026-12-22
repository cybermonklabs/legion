package main

import "time"

// d7RepairUserAgent is the User-Agent of real Dispatch's CI repair client (cmd/dispatch's
// ciRepairUserAgent), every request of which the stand-in logs.
const d7RepairUserAgent = "envoy-dispatch-ci-repair"

// d7DispatchPass is one pass of real Dispatch's repair step, as its scratch candidate path writes
// it to ci_repair_bench_passes: when it started, and how many needs it found due.
type d7DispatchPass struct {
	Started     time.Time `json:"started"`
	RefreshedAt time.Time `json:"refreshed_at"`
	DueAt       time.Time `json:"due_read_at"`
	Due         int       `json:"due"`
	Stats       string    `json:"refresh"`
}

// d7Send is one pass's first GitHub send: the first request of the repair's client after the pass
// started and before the next did (a token mint counts), and its first read of a CI object.
type d7Send struct {
	Started     time.Time `json:"pass_started"`
	Due         int       `json:"due"`
	Sent        bool      `json:"sent"`
	FirstSendMs float64   `json:"pass_start_to_first_send_ms"`
	FirstReadMs float64   `json:"pass_start_to_first_object_read_ms"`
	FirstKind   string    `json:"first_send_kind,omitempty"`
}

func d7FirstSends(passes []d7DispatchPass, requests []RequestLine) []d7Send {
	return nil
}

func d7SendVerdict(sends []d7Send) d7Verdict {
	return d7Verdict{}
}
