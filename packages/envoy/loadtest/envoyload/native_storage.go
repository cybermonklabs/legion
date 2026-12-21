package envoyload

import "fmt"

// Headroom of a native run's disk beside its NATS stores: the driver's builds and caches on the
// pod's work volume, and each NATS container's own writable layer and logs.
const (
	nativeWorkHeadroomGiB = 16
	nativeNATSHeadroomGiB = 4
)

// NativeStorage is a native run's disk (the record's cluster.native_storage): each server's
// JetStream max_file_store, sized from the run's stream byte limits (nativeStoreGiB); the size
// limit of the pod's work volume, which holds the three stores beside the driver's headroom; and
// each NATS container's ephemeral storage, its store beside its own headroom, as request and limit.
type NativeStorage struct {
	MaxFileStoreBytes    int64  `json:"max_file_store_bytes"`
	WorkSizeLimit        string `json:"work_size_limit"`
	NATSEphemeralStorage string `json:"nats_ephemeral_storage"`
}

// nativeStoreGiB is the store, in whole GiB, of streams whose byte limits sum to limit: the
// stream at its limit, 10% of it for the Raft log and 1 GiB for the KV buckets, ⌈(1.1 × limit
// + 1 GiB) / 1 GiB⌉.
// The clustered hub's rule (infra/gcp/clusteredhub.go, hubSizing), which infra/ builds apart.
func nativeStoreGiB(limit int64) int64 {
	const gib = int64(1) << 30
	num, den := 11*limit+10*gib, 10*gib
	return (num + den - 1) / den
}

// nativeStorage is the disk of a native run of settings, whose store holds every stream fan-out
// writes at its byte limit.
func nativeStorage(settings NativeSettings) NativeStorage {
	store := nativeStoreGiB(settings.MailboxesMaxBytes + settings.NotificationsMaxBytes + settings.ControlMaxBytes)
	return NativeStorage{MaxFileStoreBytes: store << 30, WorkSizeLimit: fmt.Sprintf("%dGi", nativeWorkHeadroomGiB+int64(len(jobServers))*store),
		NATSEphemeralStorage: fmt.Sprintf("%dGi", nativeNATSHeadroomGiB+store)}
}
