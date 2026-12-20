package telemetry

// The runner's statements a test that stands between it and ClickHouse tells apart
// (newReadBarrier): the version table's DDL, and the read of the recorded versions.
const (
	VersionTableDDL       = versionTableDDL
	ReadRecordedStatement = readRecordedStatement
)
