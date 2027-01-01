package processor

import (
	"errors"
	"os"
	"testing"
)

func TestTheProcessorsNameIsTheFirstModelName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, cpuinfo string
		err           error
		want          string
	}{
		{
			name:    "two processors",
			cpuinfo: "processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel\t\t: 49\nmodel name\t: AMD EPYC 7B12\n\nprocessor\t: 1\nmodel name\t: AMD EPYC 7B12\n",
			want:    "AMD EPYC 7B12",
		},
		{name: "a kernel that names none, as an arm64 one", cpuinfo: "processor\t: 0\nCPU implementer\t: 0x41\n", want: Unknown},
		{name: "an empty name", cpuinfo: "model name\t:\n", want: Unknown},
		{name: "no cpuinfo to read", err: errors.New("no such file"), want: Unknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := nameIn([]byte(row.cpuinfo), row.err); got != row.want {
				t.Errorf("name = %q, want %q", got, row.want)
			}
		})
	}
}

func TestTheProcessorsNameIsTheOneInProcCpuinfo(t *testing.T) {
	t.Parallel()
	if got, want := Name(), nameIn(os.ReadFile("/proc/cpuinfo")); got != want {
		t.Errorf("name = %q, want %q, which /proc/cpuinfo gives", got, want)
	}
}
