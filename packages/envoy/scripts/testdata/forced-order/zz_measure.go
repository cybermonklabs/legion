// The fixture hooks' shared file, which forced-order.sh adds beside a set's zz_measure_write.go,
// as it adds internal/testnats/testdata/hooked/zz_measure.go to a real copy.
package server

var measured []string

func measure(point string) { measured = append(measured, point) }

// MeasureSourceDigest is the digest of the source tree this copy was built from.
func MeasureSourceDigest() string { return measureSourceDigest }

// MeasureSet names the hook set this copy was hooked by.
func MeasureSet() string { return measureSet }
