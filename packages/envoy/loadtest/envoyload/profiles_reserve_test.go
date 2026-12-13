package envoyload

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// syntheticNativeVersion is the synthetic profiles file's one version, loaded afresh.
func syntheticNativeVersion(t *testing.T) ProfileVersion {
	t.Helper()
	data, err := os.ReadFile("testdata/profiles-native-synthetic.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pf, err := LoadProfiles(data)
	if err != nil {
		t.Fatal(err)
	}
	return pf.Versions[0]
}

// Every term of each reserved stream's soft limit is a declared input: without its value, its
// source or its capture, the native run's inputs are refused, naming the term.
func TestANativeRunRequiresEveryReservedCapacityTerm(t *testing.T) {
	t.Parallel()
	fields := []struct {
		name string
		get  func(*ReservedStream) *NativeInput
	}{
		{"hard_limit", func(s *ReservedStream) *NativeInput { return s.HardLimit }},
		{"soft_limit", func(s *ReservedStream) *NativeInput { return s.SoftLimit }},
		{"writers[0].writer_bytes", func(s *ReservedStream) *NativeInput { return s.Writers[0].WriterBytes }},
		{"writers[0].cells", func(s *ReservedStream) *NativeInput { return s.Writers[0].Cells }},
		{"writers[1].writer_bytes", func(s *ReservedStream) *NativeInput { return s.Writers[1].WriterBytes }},
		{"writers[1].cells", func(s *ReservedStream) *NativeInput { return s.Writers[1].Cells }},
		{"c[0]", func(s *ReservedStream) *NativeInput { return &s.C[0].NativeInput }},
		{"d[0]", func(s *ReservedStream) *NativeInput { return &s.D[0].NativeInput }},
	}
	for _, stream := range []string{"ENVOY_MAILBOXES", "ENVOY_NOTIFICATIONS"} {
		for _, field := range fields {
			for _, member := range []string{"value", "source", "capture"} {
				t.Run(stream+"/"+field.name+"/"+member, func(t *testing.T) {
					t.Parallel()
					version := syntheticNativeVersion(t)
					input := field.get(version.NativeInputs.ReservedStreams[stream])
					switch member {
					case "value":
						input.Value = ""
					case "source":
						input.Source = ""
					case "capture":
						input.Capture = ""
					}
					want := "native_inputs.reserved_streams." + stream + "." + field.name
					if _, err := RequireMeasuredNative(version); err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("without its %s, %s answers %v", member, want, err)
					}
				})
			}
		}
	}
}

// A provisioned cell with no traffic, a standing reservation and a replacement allowance each
// keep their reserve, so a soft limit that leaves any of them out is refused at that stream's
// soft_limit; a reserve that overflows or leaves M nothing is refused at that stream too.
func TestANativeReserveCountsProvisionedCellsAndStandingTerms(t *testing.T) {
	t.Parallel()
	const mailboxes = "native_inputs.reserved_streams.ENVOY_MAILBOXES"
	for _, c := range []struct {
		name   string
		change func(*ReservedStream)
		want   string
	}{
		{"a free provisioned cell", func(s *ReservedStream) { s.Writers[1].Cells.Value = "3" }, mailboxes + ".soft_limit"},
		{"a standing reservation", func(s *ReservedStream) { s.C[0].Value = "10001" }, mailboxes + ".soft_limit"},
		{"a replacement allowance", func(s *ReservedStream) { s.D[0].Value = "20001" }, mailboxes + ".soft_limit"},
		{"an overflowing writer product", func(s *ReservedStream) { s.Writers[0].Cells.Value = "9223372036854775807" }, mailboxes + ".writers[0]"},
		{"a reserve that leaves M nothing", func(s *ReservedStream) { s.HardLimit.Value = "3230000" }, mailboxes},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			version := syntheticNativeVersion(t)
			c.change(version.NativeInputs.ReservedStreams["ENVOY_MAILBOXES"])
			if _, err := RequireMeasuredNative(version); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the native inputs answer %v, want a refusal naming %q", err, c.want)
			}
		})
	}
}

func Example_readReservedStream() {
	input := func(value string) *NativeInput {
		return &NativeInput{Value: value, Source: "synthetic example", Capture: "Example_readReservedStream"}
	}
	limits, err := readReservedStream("ENVOY_MAILBOXES", &ReservedStream{
		InventorySource: "synthetic inventory: three fan-out writers",
		HardLimit:       input("1000"), SoftLimit: input("650"),
		Writers: []ReservedWriter{{Class: "fanout", WriterBytes: input("100"), Cells: input("3")}},
		C:       []OwnerTerm{{Owner: "synthetic-owner", NativeInput: *input("20")}},
		D:       []OwnerTerm{{Owner: "synthetic-owner", NativeInput: *input("30")}},
	})
	fmt.Println(limits.hard, limits.soft, limits.writer, err)
	// Output: 1000 650 100 <nil>
}
