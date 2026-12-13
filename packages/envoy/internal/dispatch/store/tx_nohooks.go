//go:build !testhooks

package store

import "github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"

// writeOracle answers nil: the production build installs no commit oracle
// (SetWriteOracleForTest is the testhooks build's alone).
func writeOracle() txrecord.Oracle { return nil }

// classCensus answers nil: the production build installs no statement census
// (SetClassCensusForTest is the testhooks build's alone).
func classCensus() *txrecord.Census { return nil }
