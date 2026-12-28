package envoyload

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestTheKernelsCountersAreReadByName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
		want       map[string]int64
	}{
		{name: "one protocol's lines among others", text: "Ip: Forwarding\nIp: 1\nTcp: MaxConn OutRsts\nTcp: -1 7\n", want: map[string]int64{"MaxConn": -1, "OutRsts": 7}},
		{name: "a protocol whose name begins the same", text: "TcpExt: OutRsts\nTcpExt: 7\n"},
		{name: "fewer values than names", text: "Tcp: MaxConn OutRsts\nTcp: -1\n"},
		{name: "a value that is no number", text: "Tcp: OutRsts\nTcp: many\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "snmp")
			if err := os.WriteFile(path, []byte(row.text), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := procNetCounters(path, "Tcp")
			if (err != nil) != (row.want == nil) || !maps.Equal(got, row.want) {
				t.Errorf("the counters are %v with error %v, want %v", got, err, row.want)
			}
		})
	}
}
