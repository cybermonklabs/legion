<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
package main

import "time"

// The bases of a run's bytes (Result.Basis).
const (
	// basisHeap is a run that read each server's heap profile: every rise is of the live Go heap
	// (inuse_space after a collection).
	basisHeap = "heap"
	// basisVarzMem is a run that read no heap profile: every rise is of /varz mem, the server
	// process's resident memory, and no holder's frames are read.
	basisVarzMem = "varz_mem"
)

// durableGroups is Raft.DurableGroups: where the formula finds each durable consumer's group.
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
	// ServerVersion is the nats-server version each server's /varz reported; the run refuses a
	// cluster whose servers report different ones.
	ServerVersion string `json:"server_version"`
	// MeasuredAt is when the run started, in UTC.
	MeasuredAt time.Time `json:"measured_at"`
	// Servers are the servers' names (/varz server_name), in the order of every per-server list.
	Servers []string `json:"servers"`
	// Basis is what each rise is of: basisHeap or basisVarzMem.
	Basis string `json:"basis"`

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
	// VarzMem is /varz mem: the server process's resident memory.
	VarzMem int64 `json:"varz_mem"`
	// Heap is the heap profile's inuse_space: the live Go heap.
	Heap int64 `json:"heap"`
	// Raft is the heap under the Raft frames (holderFrames[raftHolder]).
	Raft int64 `json:"raft"`
	// DuplicateMap is the heap under the duplicate map's frames (holderFrames[duplicateMapHolder]).
	DuplicateMap int64 `json:"duplicate_map"`
	// SubjectTree is the heap under the subject trees' frames (holderFrames[subjectTreeHolder]).
	SubjectTree int64 `json:"subject_tree"`
	// MsgBlock is the heap under the message blocks' frames (holderFrames[msgBlockHolder]), where
	// the block cache is.
	MsgBlock int64 `json:"msg_block"`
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
	Servers []ServerReading `json:"servers"`
	// VarzMem is the largest server's /varz mem, the idle memory the formula takes.
	VarzMem int64 `json:"varz_mem"`
	// Heap is the largest server's live heap.
	Heap int64 `json:"heap"`
	// GroupCount is the Raft groups /jsz?raft=true listed: the meta group alone.
	GroupCount int `json:"group_count"`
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
	// GroupCount is the most groups /jsz?raft=true listed during the Raft reads: the meta group
	// and every stream's and consumer's group that any server listed.
	GroupCount int `json:"group_count"`
	// Meta is the meta group's cost.
	Meta MetaGroup `json:"meta"`
	// StreamUnderWrite is the cost of one stream group while each stream takes the Raft rate.
	StreamUnderWrite RaftGroups `json:"stream_under_write"`
	// IdleBucket is the cost of one idle bucket's group.
	IdleBucket RaftGroups `json:"idle_bucket"`
	// DurableGroups says where each durable consumer's group is counted.
	DurableGroups string `json:"durable_groups"`
}

// MetaGroup is the meta group's cost: each server's heap under the Raft frames at idle, when the
// meta group is the cluster's only Raft group. It is 0 in a run that reads no heap profile, which
// has no reading without the meta group to rise from.
type MetaGroup struct {
	GroupCount int            `json:"group_count"`
	Frames     string         `json:"frames"`
	Servers    []ServerFrames `json:"servers"`
	// Bytes is the largest server's.
	Bytes int64 `json:"bytes"`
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
	// GroupCountBefore and GroupCountAfter are the groups /jsz?raft=true listed before and after
	// the step.
	GroupCountBefore int `json:"group_count_before"`
	GroupCountAfter  int `json:"group_count_after"`
	// RatePerSecond is each stream's publishes a second during the read under write.
	RatePerSecond float64 `json:"rate_per_second,omitempty"`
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
	Name    string `json:"name"`
	Shape   string `json:"shape"`
	Example string `json:"example"`
	Count   int    `json:"count"`
	// MeanSubjectLength is the mean length in bytes of the distinct fill's subjects.
	MeanSubjectLength float64 `json:"mean_subject_length"`
	// LengthFrom is the declared store whose longest subject set the length, where one did.
	LengthFrom   string `json:"length_from,omitempty"`
	PayloadBytes int    `json:"payload_bytes"`
	// Distinct is the fill whose messages each have a subject of their own; One the fill whose
	// messages share one.
	Distinct Cost `json:"distinct"`
	One      Cost `json:"one"`
	// DeltaBytes is the largest server's distinct rise less its one-subject rise, and
	// BytesPerEntry that ÷ Count: the cost of one entry the formula takes.
	DeltaBytes    int64   `json:"delta_bytes"`
	BytesPerEntry float64 `json:"bytes_per_entry"`
	// FrameDeltaBytes and FrameBytesPerEntry are the same of the heap under the subject trees'
	// frames.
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
	Stream      string `json:"stream"`
	Messages    uint64 `json:"messages"`
	StreamBytes uint64 `json:"stream_bytes"`
	// Leader is the stream's leader when the step began.
	Leader string `json:"leader"`
	// Samples is how many times every server was read during the step, its end among them.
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
package main

import "time"

// The bases of a run's bytes (Result.Basis).
const (
	// basisHeap is a run that read each server's heap profile: every rise is of the live Go heap
	// (inuse_space after a collection).
	basisHeap = "heap"
	// basisVarzMem is a run that read no heap profile: every rise is of /varz mem, the server
	// process's resident memory, and no holder's frames are read.
	basisVarzMem = "varz_mem"
)

// durableGroups is Raft.DurableGroups: where the formula finds each durable consumer's group.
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
	// Mode distinguishes the holder rig from a notification-only mixture; unmeasured holders
	// in mixture mode must not be interpreted as zero-cost capacity inputs.
	Mode string `json:"mode"`
	// ServerVersion is the nats-server version each server's /varz reported; the run refuses a
	// cluster whose servers report different ones.
	ServerVersion string `json:"server_version"`
	// MeasuredAt is when the run started, in UTC.
	MeasuredAt time.Time `json:"measured_at"`
	// Servers are the servers' names (/varz server_name), in the order of every per-server list.
	Servers []string `json:"servers"`
	// Basis is what each rise is of: basisHeap or basisVarzMem.
	Basis string `json:"basis"`
	// RigRevision identifies the actual build, separately from the producer-classification base.
	RigRevision string         `json:"rig_revision"`
	Gates       GateReadings   `json:"gates"`
	Mixture     *MixtureResult `json:"mixture,omitempty"`

	Idle         Idle           `json:"idle"`
	PerID        []PerID        `json:"per_id"`
	Raft         Raft           `json:"raft"`
	SubjectIndex []SubjectIndex `json:"subject_index"`
	Consumers    []Consumers    `json:"consumers"`
	Buckets      Buckets        `json:"buckets"`
	BlockCache   Peak           `json:"block_cache"`
	Backup       Peak           `json:"backup"`
	NullWindow   Peak           `json:"null_window"`
	Preflight    CommandRun     `json:"backup_preflight"`
	Controls     Controls       `json:"controls"`
}

// Reading is one server's memory at one moment. The heap fields are 0 in a run that reads no heap
// profile.
type Reading struct {
	// VarzMem is /varz mem: the server process's resident memory.
	VarzMem int64 `json:"varz_mem"`
	// Heap is the heap profile's inuse_space: the live Go heap.
	Heap int64 `json:"heap"`
	// MemStats are from the text heap profile's runtime.MemStats trailer, not sampled estimates.
	NumGC      uint64 `json:"num_gc"`
	TotalAlloc uint64 `json:"total_alloc"`
	HeapAlloc  uint64 `json:"heap_alloc"`
	NextGC     uint64 `json:"next_gc"`
	// Raft is the heap under the Raft frames (holderFrames[raftHolder]).
	Raft int64 `json:"raft"`
	// DuplicateMap is the heap under the duplicate map's frames (holderFrames[duplicateMapHolder]).
	DuplicateMap int64 `json:"duplicate_map"`
	// SubjectTree is the heap under the subject trees' frames (holderFrames[subjectTreeHolder]).
	SubjectTree int64 `json:"subject_tree"`
	// MsgBlock is the heap under the message blocks' frames (holderFrames[msgBlockHolder]), where
	// the block cache is.
	MsgBlock int64 `json:"msg_block"`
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
	// Baseline records both the before-read and the post-delete negative control against idle.
	Baseline Baseline `json:"baseline"`
}

// Idle is each server's memory before the rig made any store, on a cluster that held none.
type Idle struct {
	Servers []ServerReading `json:"servers"`
	// VarzMem is the largest server's /varz mem, the idle memory the formula takes.
	VarzMem int64 `json:"varz_mem"`
	// Heap is the largest server's live heap.
	Heap int64 `json:"heap"`
	// GroupCount is the Raft groups /jsz?raft=true listed: the meta group alone.
	GroupCount int `json:"group_count"`
}

// PerID is one fill of the duplicate map: Count messages, each with a Nats-Msg-Id of its own and
// all under one subject, so the subject index holds one entry, in a stream whose age and
// duplicate window are Window. BytesPerUnit is the cost of one id the formula takes; FrameBytes
// is the part under the duplicate map's own frames, which leaves out the id's string, allocated
// where the server reads the header.
type PerID struct {
	Stream       string     `json:"-"`
	Subject      string     `json:"-"`
	MessageBytes int        `json:"message_bytes"`
	IDBytes      int        `json:"id_bytes"`
	Window       string     `json:"window"`
	StreamGate   StreamGate `json:"stream_gate"`
	Cost
}

// Raft is the Raft groups as a holder of their own: JetStream runs one meta group for the cluster,
// one group for each stream and bucket, and one for each durable consumer.
type Raft struct {
	// GroupCount is the most groups /jsz?raft=true listed during the Raft reads: the meta group
	// and every stream's and consumer's group that any server listed.
	GroupCount int `json:"group_count"`
	// Meta is the meta group's cost.
	Meta MetaGroup `json:"meta"`
	// StreamUnderWrite is the cost of one stream group while each stream takes the Raft rate.
	StreamUnderWrite RaftGroups `json:"stream_under_write"`
	// IdleBucket is the cost of one idle bucket's group.
	IdleBucket RaftGroups `json:"idle_bucket"`
	// DurableGroups says where each durable consumer's group is counted.
	DurableGroups string `json:"durable_groups"`
}

// MetaGroup is the meta group's cost: each server's heap under the Raft frames at idle, when the
// meta group is the cluster's only Raft group. It is 0 in a run that reads no heap profile, which
// has no reading without the meta group to rise from.
type MetaGroup struct {
	GroupCount int            `json:"group_count"`
	Frames     string         `json:"frames"`
	Servers    []ServerFrames `json:"servers"`
	// Bytes is the largest server's.
	Bytes int64 `json:"bytes"`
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
	// GroupCountBefore and GroupCountAfter are the groups /jsz?raft=true listed before and after
	// the step.
	GroupCountBefore int `json:"group_count_before"`
	GroupCountAfter  int `json:"group_count_after"`
	// RatePerSecond is each stream's publishes a second during the read under write.
	RatePerSecond float64 `json:"rate_per_second,omitempty"`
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
	Name    string `json:"name"`
	Shape   string `json:"shape"`
	Example string `json:"example"`
	Count   int    `json:"count"`
	// MeanSubjectLength is the mean length in bytes of the distinct fill's subjects.
	MeanSubjectLength float64 `json:"mean_subject_length"`
	// LengthFrom is the declared store whose longest subject set the length, where one did.
	LengthFrom   string `json:"length_from,omitempty"`
	PayloadBytes int    `json:"payload_bytes"`
	// Distinct is the fill whose messages each have a subject of their own; One the fill whose
	// messages share one.
	Distinct Cost `json:"distinct"`
	One      Cost `json:"one"`
	// DeltaBytes is the largest server's distinct rise less its one-subject rise, and
	// BytesPerEntry that ÷ Count: the cost of one entry the formula takes.
	DeltaBytes    int64   `json:"delta_bytes"`
	BytesPerEntry float64 `json:"bytes_per_entry"`
	// FrameDeltaBytes and FrameBytesPerEntry are the same of the heap under the subject trees'
	// frames.
	FrameDeltaBytes    int64   `json:"frame_delta_bytes"`
	FrameBytesPerEntry float64 `json:"frame_bytes_per_entry"`
}

// Consumers is the cost of one durable consumer of Replicas copies at Count consumers, all on one
// stream. Each one's Raft group is inside it (FrameBytes is that part).
type Consumers struct {
	Stream   string `json:"-"`
	Replicas int    `json:"replicas"`
	Cost
}

// Buckets is the cost of one idle key-value bucket of Replicas copies, its Raft group with it.
type Buckets struct {
	Replicas int `json:"replicas"`
	Cost
}

// Peak records a whole-stream read or a real backup command. Bytes uses the largest server's
// live-heap rise for a read, and the notification leader's for a backup (RSS when profiling is off).
// PrimaryBasis identifies the run used for Bytes; stale unforced profiles require a forced-GC run.
// VarzMemBytes and HeapAllocBytes always keep the unforced run's high-water rises. Runs retains
// both passes and their endpoint readings. The formula scales the peak by each store's limit against
// StreamBytes.
type Peak struct {
	Stream      string `json:"-"`
	Messages    uint64 `json:"messages"`
	StreamBytes uint64 `json:"stream_bytes"`
	// Leader is the stream's leader when the step began.
	Leader string `json:"leader"`
	// Samples is how many times every server was read during the step, its end among them.
	Samples        int          `json:"samples"`
	Seconds        float64      `json:"seconds"`
	Frames         string       `json:"frames,omitempty"`
	Servers        []PeakServer `json:"servers"`
	Bytes          int64        `json:"bytes"`
	VarzMemBytes   int64        `json:"varz_mem_bytes"`
	FrameBytes     int64        `json:"frame_bytes"`
	HeapAllocBytes int64        `json:"heap_alloc_bytes"`
	ProfileStale   bool         `json:"profile_stale"`
	ForcedGCUsed   bool         `json:"forced_gc_used"`
	PrimaryBasis   string       `json:"primary_basis"`
	Runs           []PeakRun    `json:"runs"`
}

// PeakServer keeps one server's before, final and per-field highest readings. The maxima need not
// have occurred together.
type PeakServer struct {
	Server string  `json:"server"`
	Before Reading `json:"before"`
	Peak   Reading `json:"peak"`
	After  Reading `json:"after"`
}

// Controls are the bounds applied on every server, retained with the measurement.
type Controls struct {
	Settle             string `json:"settle"`
	QuiesceTimeout     string `json:"quiesce_timeout"`
	EpsilonBytes       int64  `json:"epsilon_bytes"`
	ResidualBytes      int64  `json:"residual_bytes"`
	RaftToleranceBytes int64  `json:"raft_tolerance_bytes"`
	SampleEvery        string `json:"sample_every"`
	ForcedSampleEvery  string `json:"forced_sample_every"`
	NullFor            string `json:"null_for"`
	// FreshServers is whether each post-delete negative control replaced the servers with fresh
	// ones (-reset-file) rather than requiring the same servers to return to idle.
	FreshServers bool `json:"fresh_servers"`
}

// Baseline keeps signed residuals against idle for every server. Before may include one new,
// empty stream's own Raft group; AfterDelete must have no stream or consumer group left. In a
// fresh-server run AfterDelete is the retention the delete left once the servers stopped
// changing, and AfterReset the fresh servers' reading, which is within the idle tolerances.
type Baseline struct {
	Before      []ServerResidual `json:"before"`
	AfterDelete []ServerResidual `json:"after_delete"`
	AfterReset  []ServerResidual `json:"after_reset,omitempty"`
}

type ServerResidual struct {
	Server    string  `json:"server"`
	Reading   Reading `json:"reading"`
	Bytes     int64   `json:"bytes"`
	RaftBytes int64   `json:"raft_bytes"`
}

// StreamState deliberately contains no configuration, store name or destination.
type StreamState struct {
	Streams   int    `json:"streams"`
	Messages  uint64 `json:"messages"`
	LastSeq   uint64 `json:"last_seq"`
	Bytes     uint64 `json:"bytes"`
	Subjects  uint64 `json:"subjects"`
	Consumers int    `json:"consumers"`
}

// CommandRun is all that is public about the backup command: never its argv, output or destination.
type CommandRun struct {
	ExitCode int         `json:"exit_code"`
	Seconds  float64     `json:"seconds"`
	Before   StreamState `json:"before"`
	After    StreamState `json:"after"`
}

// PeakRun is one sampling pass. NumGC and TotalAlloc in Before/After let a reader check freshness;
// Peak keeps each field's high-water, rather than claiming those maxima occurred together.
type PeakRun struct {
	Phase               string       `json:"phase"`
	StartedAt           time.Time    `json:"started_at"`
	EndedAt             time.Time    `json:"ended_at"`
	ForcedGC            bool         `json:"forced_gc"`
	SampleEvery         string       `json:"sample_every"`
	Samples             int          `json:"samples"`
	MaxSampleGapSeconds float64      `json:"max_sample_gap_seconds"`
	ProfileStale        bool         `json:"profile_stale"`
	Servers             []PeakServer `json:"servers"`
	StateBefore         StreamState  `json:"state_before"`
	StateAfter          StreamState  `json:"state_after"`
	Command             *CommandRun  `json:"command,omitempty"`
}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
