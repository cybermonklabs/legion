package main

import "time"

const (
	basisHeap    = "heap"
	basisVarzMem = "varz_mem"
)

const durableGroups = "in consumers: each durable consumer's three-copy Raft group is inside the per-consumer cost, so the formula counts it there and not as a group of its own"

type Result struct {
	ServerVersion string    `json:"server_version"`
	MeasuredAt    time.Time `json:"measured_at"`
	Servers       []string  `json:"servers"`
	Basis         string    `json:"basis"`

	Idle         Idle           `json:"idle"`
	PerID        []PerID        `json:"per_id"`
	Raft         Raft           `json:"raft"`
	SubjectIndex []SubjectIndex `json:"subject_index"`
	Consumers    []Consumers    `json:"consumers"`
	Buckets      Buckets        `json:"buckets"`
	BlockCache   Peak           `json:"block_cache"`
	Backup       Peak           `json:"backup"`
}

type Reading struct {
	VarzMem      int64 `json:"varz_mem"`
	Heap         int64 `json:"heap"`
	Raft         int64 `json:"raft"`
	DuplicateMap int64 `json:"duplicate_map"`
	SubjectTree  int64 `json:"subject_tree"`
	MsgBlock     int64 `json:"msg_block"`
}

type ServerReading struct {
	Server string `json:"server"`
	Reading
}

type ServerDelta struct {
	Server string  `json:"server"`
	Before Reading `json:"before"`
	After  Reading `json:"after"`
}

type Cost struct {
	Count             int           `json:"count"`
	Frames            string        `json:"frames,omitempty"`
	Servers           []ServerDelta `json:"servers"`
	Bytes             int64         `json:"bytes"`
	BytesPerUnit      float64       `json:"bytes_per_unit"`
	FrameBytes        int64         `json:"frame_bytes"`
	FrameBytesPerUnit float64       `json:"frame_bytes_per_unit"`
}

type Idle struct {
	Servers    []ServerReading `json:"servers"`
	VarzMem    int64           `json:"varz_mem"`
	Heap       int64           `json:"heap"`
	GroupCount int             `json:"group_count"`
}

type PerID struct {
	Stream       string `json:"stream"`
	Subject      string `json:"subject"`
	MessageBytes int    `json:"message_bytes"`
	IDBytes      int    `json:"id_bytes"`
	Window       string `json:"window"`
	Cost
}

type Raft struct {
	GroupCount       int        `json:"group_count"`
	Meta             MetaGroup  `json:"meta"`
	StreamUnderWrite RaftGroups `json:"stream_under_write"`
	IdleBucket       RaftGroups `json:"idle_bucket"`
	DurableGroups    string     `json:"durable_groups"`
}

type MetaGroup struct {
	GroupCount int            `json:"group_count"`
	Frames     string         `json:"frames"`
	Servers    []ServerFrames `json:"servers"`
	Bytes      int64          `json:"bytes"`
}

type ServerFrames struct {
	Server string `json:"server"`
	Bytes  int64  `json:"bytes"`
}

type RaftGroups struct {
	GroupCountBefore int     `json:"group_count_before"`
	GroupCountAfter  int     `json:"group_count_after"`
	RatePerSecond    float64 `json:"rate_per_second,omitempty"`
	Cost
}

type SubjectIndex struct {
	Name               string  `json:"name"`
	Shape              string  `json:"shape"`
	Example            string  `json:"example"`
	Count              int     `json:"count"`
	MeanSubjectLength  float64 `json:"mean_subject_length"`
	LengthFrom         string  `json:"length_from,omitempty"`
	PayloadBytes       int     `json:"payload_bytes"`
	Distinct           Cost    `json:"distinct"`
	One                Cost    `json:"one"`
	DeltaBytes         int64   `json:"delta_bytes"`
	BytesPerEntry      float64 `json:"bytes_per_entry"`
	FrameDeltaBytes    int64   `json:"frame_delta_bytes"`
	FrameBytesPerEntry float64 `json:"frame_bytes_per_entry"`
}

type Consumers struct {
	Stream   string `json:"stream"`
	Replicas int    `json:"replicas"`
	Cost
}

type Buckets struct {
	Replicas int `json:"replicas"`
	Cost
}

type Peak struct {
	Stream       string       `json:"stream"`
	Messages     uint64       `json:"messages"`
	StreamBytes  uint64       `json:"stream_bytes"`
	Leader       string       `json:"leader"`
	Samples      int          `json:"samples"`
	Seconds      float64      `json:"seconds"`
	Frames       string       `json:"frames,omitempty"`
	Servers      []PeakServer `json:"servers"`
	Bytes        int64        `json:"bytes"`
	VarzMemBytes int64        `json:"varz_mem_bytes"`
	FrameBytes   int64        `json:"frame_bytes"`
}

type PeakServer struct {
	Server string  `json:"server"`
	Before Reading `json:"before"`
	Peak   Reading `json:"peak"`
}
