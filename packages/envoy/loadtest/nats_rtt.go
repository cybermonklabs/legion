package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const natsRTTFile = "nats-rtt.json"

type natsRTTRecord struct {
	Path               string    `json:"path"`
	Source             string    `json:"source"`
	Pod                string    `json:"pod"`
	Phase              string    `json:"phase"`
	Target             string    `json:"target"`
	Proxy              string    `json:"proxy"`
	DispatchTargets    string    `json:"dispatch_targets"`
	DispatchProxy      string    `json:"dispatch_proxy"`
	ProductionSource   string    `json:"production_source"`
	ProductionRTTMS    float64   `json:"production_rtt_ms"`
	AddedRTTMS         float64   `json:"added_rtt_ms"`
	At                 time.Time `json:"at"`
	SamplesMS          []float64 `json:"samples_ms"`
	RouteChecked       bool      `json:"route_checked"`
	Connections        int       `json:"connections"`
	ActiveConnections  int       `json:"active_connections"`
	ShaperListen       string    `json:"shaper_listen"`
	ExpectedAddedRTTMS float64   `json:"expected_added_rtt_ms"`
	DirectSamplesMS    []float64 `json:"direct_samples_ms"`
	Error              string    `json:"error,omitempty"`
}

func natsRTTMeasures(readings []natsRTTRecord) []measure {
	pods := map[string]bool{}
	for _, r := range readings {
		pods[r.Pod] = true
	}
	ordered := slices.Clone(readings)
	slices.SortStableFunc(ordered, func(a, b natsRTTRecord) int { return a.At.Compare(b.At) })
	previous := map[string]int{}
	fell := map[string]bool{}
	for _, r := range ordered {
		if n, seen := previous[r.Pod]; seen && r.Connections < n {
			fell[r.Pod] = true
		}
		previous[r.Pod] = r.Connections
	}
	var out []measure
	for _, phase := range []string{"before", "load", "after"} {
		m := measure{ID: "outbox.nats_rtt." + phase, Unit: "ms", State: measureUnmeasured, Reason: "no complete direct NATS RTT evidence"}
		seen, reasons := map[string]bool{}, []string{}
		worst, missing, failed := 0.0, false, false
		for i := range readings {
			r := &readings[i]
			if r.Phase != phase {
				continue
			}
			if seen[r.Pod] || r.Pod == "" {
				missing = true
			}
			seen[r.Pod] = true
			proof := natsRTTMeasure(r)
			if fell[r.Pod] {
				proof.Value, proof.State = nil, measureUnmeasured
				proof.Reason += "; shaper connection counter fell; process continuity is unavailable"
			}
			reasons = append(reasons, proof.Reason)
			missing = missing || proof.State == measureUnmeasured
			failed = failed || proof.State == measureFail
			if proof.Value != nil {
				worst = max(worst, *proof.Value)
			}
		}
		if len(seen) > 0 && len(seen) == len(pods) && !missing {
			m.State, m.Value, m.Limit, m.Comparison = measurePass, &worst, new(0.5), compareAtMost
			if failed {
				m.State = measureFail
			}
		}
		m.Reason += "; three point samples, each observed Dispatch pod needs before, under-load and after phases; a nondecreasing connection count does not prove continuity; " + strings.Join(reasons, "; ")
		out = append(out, m)
	}
	return out
}

func natsRTTMeasure(r *natsRTTRecord) measure {
	m := measure{ID: "outbox.nats_rtt", Unit: "ms", State: measureUnmeasured}
	if r == nil {
		m.Reason = "no direct Dispatch-to-NATS PING/PONG evidence in " + natsRTTFile
		return m
	}
	m.Reason = fmt.Sprintf("path %s from %s (%s, %s) to %s through %s at %s; production %g ms (%s); added %g ms; %d prior proxy connections; %s",
		r.Path, r.Source, r.Pod, r.Phase, r.Target, r.Proxy, r.At.UTC().Format(time.RFC3339Nano), r.ProductionRTTMS, r.ProductionSource, r.AddedRTTMS, r.Connections, r.Error)
	if r.Path != "dispatch-to-nats" || r.Source != "dispatch-pod" || !strings.HasPrefix(r.Target, "nats://") || r.Proxy == "" || !r.RouteChecked || r.DispatchProxy != r.Proxy || r.ShaperListen != r.Proxy || !slices.Contains(strings.Split(r.DispatchTargets, ","), r.Target) || r.Connections <= 0 || r.ActiveConnections <= 0 || r.ProductionSource == "" || !(r.ProductionRTTMS > 0) || math.IsInf(r.ProductionRTTMS, 0) || r.At.IsZero() || len(r.SamplesMS) == 0 || len(r.DirectSamplesMS) == 0 || r.Error != "" {
		m.Reason += "; direct route, production measurement, or successful PING/PONG samples unavailable"
		return m
	}
	values := slices.Clone(r.SamplesMS)
	for _, v := range values {
		if !(v > 0) || math.IsInf(v, 0) {
			m.Reason += "; invalid PING/PONG latency"
			return m
		}
	}
	direct := slices.Clone(r.DirectSamplesMS)
	for _, v := range direct {
		if !(v > 0) || math.IsInf(v, 0) {
			m.Reason += "; invalid unshaped NATS latency"
			return m
		}
	}
	if r.AddedRTTMS < 0 || math.IsNaN(r.AddedRTTMS) || math.IsInf(r.AddedRTTMS, 0) || r.ExpectedAddedRTTMS < 0 || math.IsNaN(r.ExpectedAddedRTTMS) || math.IsInf(r.ExpectedAddedRTTMS, 0) {
		return m
	}
	slices.Sort(direct)
	slices.Sort(values)
	median := values[len(values)/2]
	added := median - direct[len(direct)/2]
	errorMS, tolerance := max(math.Abs(median-r.ProductionRTTMS), math.Abs(added-r.ExpectedAddedRTTMS), math.Abs(r.AddedRTTMS-r.ExpectedAddedRTTMS)), 0.5
	m.Value, m.Limit, m.Comparison = &errorMS, &tolerance, compareAtMost
	m.State = measurePass
	if errorMS > tolerance {
		m.State = measureFail
	}
	m.Reason += fmt.Sprintf("; shaped median %g ms, unshaped median %g ms; observed added %g ms versus configured %g ms and expected %g ms; value is worst absolute difference from production or expected added RTT, tolerance 0.5 ms; %d active shaper connections existed before this probe dialed", median, direct[len(direct)/2], added, r.AddedRTTMS, r.ExpectedAddedRTTMS, r.ActiveConnections)
	return m
}

func runNATSRTT(args []string) error {
	fs := newCommandFlagSet("nats-rtt", "-target nats://host:port -out FILE [flags]", "Measure direct NATS PING/PONG from the Dispatch pod network through the configured SOCKS5 route. HTTP listener latency cannot qualify this measurement.")
	target := fs.String("target", "", "credential-free nats://host:port used by Dispatch")
	proxy := fs.String("proxy", "", "SOCKS5 host:port read back from Dispatch's ENVOY_NATS_SOCKS5_PROXY")
	stats := fs.String("stats", "http://127.0.0.1:14223/stats", "loopback shaper stats URL for actual added RTT and successful prior connections")
	out := fs.String("out", "", "output JSON path, or - for stdout")
	samples := fs.Int("samples", 20, "number of sequential PING/PONG measurements (1 to 100)")
	production := fs.Float64("production-rtt-ms", 0, "production's measured direct NATS round trip in milliseconds")
	source := fs.String("production-source", "", "source and time of production's direct NATS PING/PONG reading")
	expectedAdded := fs.Duration("expected-added-rtt", 0, "configured added round trip to verify against direct-versus-shaped PING/PONG")
	pod := fs.String("pod", "", "Dispatch pod whose network runs this command")
	phase := fs.String("phase", "", "before, load or after the measured load")
	dispatchTargets := fs.String("dispatch-targets", "", "NATS_URLS read back from this pod's envoy-dispatch container")
	dispatchProxy := fs.String("dispatch-proxy", "", "ENVOY_NATS_SOCKS5_PROXY read back from this pod's envoy-dispatch container")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	u, err := url.Parse(*target)
	if err != nil || u.Scheme != "nats" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("-target must be a credential-free nats://host:port, the direct NATS path")
	}
	if _, _, err := net.SplitHostPort(u.Host); err != nil {
		return errors.New("-target needs host:port")
	}
	if fs.NArg() != 0 || *samples < 1 || *samples > 100 || *out == "" {
		return errors.New("nats-rtt needs -out and 1 to 100 -samples")
	}
	r := natsRTTRecord{Path: "dispatch-to-nats", Source: "dispatch-pod", Pod: *pod, Phase: *phase, Target: *target, Proxy: *proxy, DispatchTargets: *dispatchTargets, DispatchProxy: *dispatchProxy, At: time.Now().UTC(), ProductionRTTMS: *production, ProductionSource: *source,
		RouteChecked: *proxy != "" && *proxy == *dispatchProxy && slices.Contains(strings.Split(*dispatchTargets, ","), *target)}
	r.ExpectedAddedRTTMS = float64(*expectedAdded) / float64(time.Millisecond)
	if values, err := directNATSPings(u.Host, *samples); err != nil {
		r.Error = "unshaped NATS PING/PONG unavailable"
	} else {
		r.DirectSamplesMS = values
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, statsErr := client.Get(*stats)
	if statsErr != nil {
		r.Error = "read shaper stats: " + statsErr.Error()
	} else {
		var stats struct {
			Connections       int     `json:"connections"`
			AddedRTTMS        float64 `json:"added_rtt_ms"`
			ActiveConnections int     `json:"active_connections"`
			Listen            string  `json:"listen"`
		}
		statsErr = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&stats)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || statsErr != nil {
			r.Error = "invalid shaper stats response"
		} else {
			r.Connections, r.AddedRTTMS = stats.Connections, stats.AddedRTTMS
			r.ActiveConnections, r.ShaperListen = stats.ActiveConnections, stats.Listen
		}
	}
	conn, err := dialNATSRoute(u.Host, *proxy)
	if err != nil {
		r.Error += "; direct NATS dial: " + err.Error()
	} else {
		defer func() { _ = conn.Close() }()
		reader := bufio.NewReader(conn)
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		line, readErr := reader.ReadString('\n')
		if readErr != nil || !strings.HasPrefix(line, "INFO ") {
			r.Error += "; target did not answer with NATS INFO"
		} else {
			_, err = io.WriteString(conn, "CONNECT {\"verbose\":false,\"pedantic\":false}\r\n")
			for range *samples {
				if err != nil {
					break
				}
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				start := time.Now()
				_, err = io.WriteString(conn, "PING\r\n")
				for err == nil {
					line, err = reader.ReadString('\n')
					if line == "PONG\r\n" {
						r.SamplesMS = append(r.SamplesMS, float64(time.Since(start))/float64(time.Millisecond))
						break
					}
					if line == "PING\r\n" {
						_, err = io.WriteString(conn, "PONG\r\n")
					}
					if strings.HasPrefix(line, "-ERR") {
						err = errors.New("NATS refused probe")
					}
				}
			}
			if err != nil {
				r.Error += "; PING/PONG: " + err.Error()
			}
		}
	}
	if *out == "-" {
		return json.NewEncoder(os.Stdout).Encode(r)
	}
	return writeIndentedJSON(*out, r)
}

func directNATSPings(target string, count int) ([]float64, error) {
	conn, err := dialNATSRoute(target, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "INFO ") {
		return nil, errors.New("target did not answer with NATS INFO")
	}
	if _, err := io.WriteString(conn, "CONNECT {\"verbose\":false,\"pedantic\":false}\r\n"); err != nil {
		return nil, err
	}
	var values []float64
	for range count {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		start := time.Now()
		if _, err := io.WriteString(conn, "PING\r\n"); err != nil {
			return nil, err
		}
		for {
			line, err := reader.ReadString('\n')
			if err != nil || strings.HasPrefix(line, "-ERR") {
				return nil, errors.New("NATS PING/PONG unavailable")
			}
			if line == "PONG\r\n" {
				values = append(values, float64(time.Since(start))/float64(time.Millisecond))
				break
			}
			if line == "PING\r\n" {
				if _, err := io.WriteString(conn, "PONG\r\n"); err != nil {
					return nil, err
				}
			}
		}
	}
	return values, nil
}

func dialNATSRoute(target, proxy string) (net.Conn, error) {
	address := target
	if proxy != "" {
		address = proxy
	}
	conn, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if proxy == "" {
		return conn, nil
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := socks5Connect(conn, target); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func socks5Connect(conn net.Conn, target string) error {
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 || len(host) > 255 {
		return errors.New("invalid SOCKS5 destination")
	}
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		return err
	}
	var greeting [2]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil {
		return err
	}
	if greeting != [2]byte{5, 0} {
		return errors.New("SOCKS5 refused no-auth greeting")
	}
	request := append([]byte{5, 1, 0, 3, byte(len(host))}, []byte(host)...)
	request = binary.BigEndian.AppendUint16(request, uint16(port))
	if _, err := conn.Write(request); err != nil {
		return err
	}
	var reply [4]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		return err
	}
	if reply[0] != 5 || reply[1] != 0 {
		return errors.New("SOCKS5 refused connection")
	}
	_, err = socks5Address(conn, reply[3])
	return err
}

func socks5Address(r io.Reader, kind byte) (string, error) {
	n := 0
	switch kind {
	case 1:
		n = 4
	case 4:
		n = 16
	case 3:
		var size [1]byte
		if _, err := io.ReadFull(r, size[:]); err != nil {
			return "", err
		}
		n = int(size[0])
	default:
		return "", errors.New("invalid SOCKS5 address type")
	}
	body := make([]byte, n+2)
	if _, err := io.ReadFull(r, body); err != nil {
		return "", err
	}
	host := string(body[:n])
	if kind != 3 {
		host = net.IP(body[:n]).String()
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(body[n:])))), nil
}
