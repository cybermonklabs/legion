package natscred

// EpochProbe is probe, the throwaway connection a service's Keeper dials where its connection
// connects, for the rows of the bus's loss epoch (epoch_probe_test.go), which hand it a bus
// client's connection. It is compiled into the package's tests only.
var EpochProbe = probe
