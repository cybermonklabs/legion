// The module the summary, interleaved and partial-chunk cases of forced-order.test.sh run
// forced-order.sh on (GOWORK=off: no workspace uses it), and a line of
// packages/envoy/internal/testnats/testdata/hooked/selections.txt, so forced-order-inputs.sh writes
// the checksums its build needs and the offline row builds it from the module tree alone.
module example.com/summary

go 1.21

require github.com/nats-io/nats-server/v2 v2.15.1
