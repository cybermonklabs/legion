Each directory is one recorded window of the deploy read's case set, named by the case's number.
Every file is a value as fan-out stores it, written by fan-out's own encoders with `go -C packages/envoy run ./internal/fanout/deployread/gen internal/fanout/deployread/testdata/windows`.
TestTheRecordedWindowsMatchTheirGenerator fails on any difference from a fresh run of that command.
