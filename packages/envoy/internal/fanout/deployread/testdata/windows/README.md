Each directory is one synthetic recorded window of the deploy read's case set, named by the case's number.
Every body uses fan-out's production encoders; window.json holds server-stored times and sequences, with readiness in second/readiness.json.
All cases have fresh readiness except case 7, whose server-stored readiness is stale.
Generate with `go -C packages/envoy run ./internal/fanout/deployread/gen internal/fanout/deployread/testdata/windows`.
TestTheRecordedWindowsMatchTheirGenerator checks every byte and file; these records do not prove live service readiness.
