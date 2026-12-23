package main

import "time"

const (
	basisHeap    = "heap"
	basisVarzMem = "varz_mem"
)

const durableGroups = "in consumers: each durable consumer's three-copy Raft group is inside the per-consumer cost, so the formula counts it there and not as a group of its own"

// Result is one run's reading of every holder that the hub's memory formula counts (hubSizing in
// infra/gcp/clusteredhub.go): the idle server, the duplicate map (PerID), the Raft groups, the
// subject index, the durable consumers, the buckets, the block cache and a backup in progress,
// each with the server version it was read on. It is committed as
// infra/gcp/testdata/natsmem-<date>.json.
//
// Each cost is read on every server, before and after the step that adds it, and the result
// takes the largest server's rise, since the formula sizes every server for the most any one of
// them holds: a stream's leader holds more than its followers, and any server can lead.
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

// Reading is one server's memory at one moment. The heap fields are 0 in a run that reads no heap
// profile.
type Reading struct {
	VarzMem      int64 `json:"varz_mem"`
	Heap         int64 `json:"heap"`
	Raft         int64 `json:"raft"`
	DuplicateMap int64 `json:"duplicate_map"`
	SubjectTree  int64 `json:"subject_tree"`
	MsgBlock     int64 `json:"msg_block"`
}

// ServerReading is one server's Reading.
type ServerReading struct {
	Server string `json:"server"`
	Reading
}

// ServerDelta is one server's memory before and after a step.
type ServerDelta struct {
	Server string  `json:"server"`
	Before Reading `json:"before"`
	After  Reading `json:"after"`
}

// Cost is what a step added, Count of one unit, and what one unit costs: Bytes is the largest
// server's rise of its heap (of /varz mem in a run that reads no heap profile), FrameBytes the
// largest server's rise of the heap under Frames, and each ÷ Count is the cost of one unit.
type Cost struct {
	Count             int           `json:"count"`
	Frames            string        `json:"frames,omitempty"`
	Servers           []ServerDelta `json:"servers"`
	Bytes             int64         `json:"bytes"`
	BytesPerUnit      float64       `json:"bytes_per_unit"`
	FrameBytes        int64         `json:"frame_bytes"`
	FrameBytesPerUnit float64       `json:"frame_bytes_per_unit"`
}

// Idle is each server's memory before the rig made any store, on a cluster that held none.
type Idle struct {
	Servers    []ServerReading `json:"servers"`
	VarzMem    int64           `json:"varz_mem"`
	Heap       int64           `json:"heap"`
	GroupCount int             `json:"group_count"`
}

// PerID is one fill of the duplicate map: Count messages, each with a Nats-Msg-Id of its own and
// all under one subject, so the subject index holds one entry, in a stream whose age and
// duplicate window are Window. BytesPerUnit is the cost of one id the formula takes; FrameBytes
// is the part under the duplicate map's own frames, which leaves out the id's string, allocated
// where the server reads the header.
type PerID struct {
	Stream       string `json:"stream"`
	Subject      string `json:"subject"`
	MessageBytes int    `json:"message_bytes"`
	IDBytes      int    `json:"id_bytes"`
	Window       string `json:"window"`
	Cost
}

// Raft is the Raft groups as a holder of their own: JetStream runs one meta group for the cluster,
// one group for each stream and bucket, and one for each durable consumer.
type Raft struct {
	GroupCount       int        `json:"group_count"`
	Meta             MetaGroup  `json:"meta"`
	StreamUnderWrite RaftGroups `json:"stream_under_write"`
	IdleBucket       RaftGroups `json:"idle_bucket"`
	DurableGroups    string     `json:"durable_groups"`
}

// MetaGroup is the meta group's cost: each server's heap under the Raft frames at idle, when the
// meta group is the cluster's only Raft group. It is 0 in a run that reads no heap profile, which
// has no reading without the meta group to rise from.
type MetaGroup struct {
	GroupCount int            `json:"group_count"`
	Frames     string         `json:"frames"`
	Servers    []ServerFrames `json:"servers"`
	Bytes      int64          `json:"bytes"`
}

// ServerFrames is one server's heap under a holder's frames.
type ServerFrames struct {
	Server string `json:"server"`
	Bytes  int64  `json:"bytes"`
}

// RaftGroups is the cost of Count groups of one kind, made by one step: FrameBytesPerUnit is the
// cost of one group, its heap under the Raft frames, which the formula takes; BytesPerUnit is
// the whole rise, the group's store with it.
type RaftGroups struct {
	GroupCountBefore int     `json:"group_count_before"`
	GroupCountAfter  int     `json:"group_count_after"`
	RatePerSecond    float64 `json:"rate_per_second,omitempty"`
	Cost
}

// SubjectIndex is one fill of the subject index, which nats-server keeps apart from the duplicate
// map, one entry for each subject a stored message holds, at a cost that grows with the subject's
// length: Count messages each under a subject of its own, and Count under one subject, each in a
// stream of limits retention whose messages carry no Nats-Msg-Id, so that neither a consumer nor
// the duplicate map is in the reading. Every subject of the two fills is as long as Example. The
// cost of one entry is the difference of the two fills' rises ÷ Count, on the server where it is
// largest.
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

// Consumers is the cost of one durable consumer of Replicas copies at Count consumers, all on one
// stream. Each one's Raft group is inside it (FrameBytes is that part).
type Consumers struct {
	Stream   string `json:"stream"`
	Replicas int    `json:"replicas"`
	Cost
}

// Buckets is the cost of one idle key-value bucket of Replicas copies, its Raft group with it.
type Buckets struct {
	Replicas int `json:"replicas"`
	Cost
}

// Peak is a server's highest memory while a step reads a whole stream: the block cache's peak in a
// read of every message, or the leader's during a backup's snapshot. Bytes is the largest server's
// rise from before the step to its highest heap (to its highest /varz mem in a run that reads no
// heap profile), VarzMemBytes the largest rise of /varz mem, and FrameBytes the largest rise of the
// heap under Frames. The formula scales it for each declared stream by its byte limit against
// StreamBytes.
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

// PeakServer is one server's memory before a step and its highest during it, each field its own
// highest of every sample.
type PeakServer struct {
	Server string  `json:"server"`
	Before Reading `json:"before"`
	Peak   Reading `json:"peak"`
}
