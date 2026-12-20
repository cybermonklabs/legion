package fold

import "os"

// CONTROL (INFRA-6469): an executable write the fork lock check must name. Not in Bazel's srcs:
// only envoy_go_files carries it.
func plantedInstall(name string) error { return os.WriteFile(name, nil, 0o755) }
