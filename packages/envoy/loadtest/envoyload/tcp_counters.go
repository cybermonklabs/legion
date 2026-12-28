package envoyload

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// TCPCounters is one read of the kernel's TCP counters of the run's pod: every counter of the Tcp
// line of /proc/net/snmp and of the TcpExt line of /proc/net/netstat, by the kernel's names. Error
// says why a line was not read, and its counters are then nil.
type TCPCounters struct {
	ReadAt time.Time        `json:"read_at"`
	TCP    map[string]int64 `json:"tcp"`
	TCPExt map[string]int64 `json:"tcp_ext"`
	Error  string           `json:"error,omitempty"`
}

// PhaseTCPCounters is the counters just before a phase's schedule starts and just after it ends.
type PhaseTCPCounters struct {
	Start TCPCounters `json:"start"`
	End   TCPCounters `json:"end"`
}

func readTCPCounters() TCPCounters {
	read := TCPCounters{ReadAt: time.Now().UTC()}
	var tcpErr, tcpExtErr error
	read.TCP, tcpErr = procNetCounters("/proc/net/snmp", "Tcp")
	read.TCPExt, tcpExtErr = procNetCounters("/proc/net/netstat", "TcpExt")
	if err := errors.Join(tcpErr, tcpExtErr); err != nil {
		read.Error = err.Error()
	}
	return read
}

func procNetCounters(path, protocol string) (map[string]int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var names []string
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != protocol+":" {
			continue
		}
		if names == nil {
			names = fields[1:]
			continue
		}
		values := fields[1:]
		if len(values) != len(names) {
			return nil, fmt.Errorf("%s: the %s lines hold %d names and %d values", path, protocol, len(names), len(values))
		}
		counters := make(map[string]int64, len(names))
		for i, name := range names {
			if counters[name], err = strconv.ParseInt(values[i], 10, 64); err != nil {
				return nil, fmt.Errorf("%s: %s %s: %w", path, protocol, name, err)
			}
		}
		return counters, nil
	}
	return nil, fmt.Errorf("%s holds no %s counters", path, protocol)
}
