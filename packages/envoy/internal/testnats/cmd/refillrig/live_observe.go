package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

type proofLine struct {
	logLine
	From       uint64    `json:"from_revision"`
	Markers    int       `json:"delete_markers"`
	Through    uint64    `json:"through"`
	First      uint64    `json:"first_seq"`
	Cause      string    `json:"cause"`
	Server     string    `json:"server"`
	Name       string    `json:"name"`
	ServerTime time.Time `json:"read1_server_time"`
	Reason     string    `json:"reason"`
}

func readProofLog(path string) ([]proofLine, error) {
	lines, _, err := readProofLogFrom(path, 0)
	return lines, err
}

func readProofLogFrom(path string, offset int64) ([]proofLine, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, offset, err
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, err
	}
	reader := bufio.NewReader(file)
	var lines []proofLine
	for {
		raw, err := reader.ReadBytes('\n')
		if err != nil {
			if err == io.EOF {
				return lines, offset, nil
			}
			return nil, offset, err
		}
		offset += int64(len(raw))
		raw = bytes.TrimSpace(raw)
		base, ok := parseLogLine(raw)
		if !ok {
			continue
		}
		line := proofLine{logLine: base}
		if len(raw) > 0 && raw[0] == '{' {
			if err := json.Unmarshal(raw, &line); err != nil {
				return nil, offset, err
			}
		}
		lines = append(lines, line)
	}
}

var (
	memberPosition = regexp.MustCompile(`server="([1-3]) of 3"`)
	loggedName     = regexp.MustCompile(`(?:^|\s)name="([^"]+)"`)
)

// matchesListenerConnection reports whether name is the listener's main NATS connection for
// instance: "envoy-listener <instance>" (an unstamped or dirty build) or
// "envoy-listener <instance> legion@<build>" with no whitespace in <build> (a clean or stamped
// build, bus.connectionName).
func matchesListenerConnection(name, instance string) bool {
	base := "envoy-listener " + instance
	if name == base {
		return true
	}
	suffix, ok := strings.CutPrefix(name, base+" legion@")
	return ok && len(suffix) > 0 && !strings.ContainsAny(suffix, " \t\r\n")
}

// reconnectedMember is the member of the three-member cluster that a reconnect line of the
// listener's main client (envoy-listener <instance>, with or without a legion@<build> suffix)
// names by its position among the configured servers (server="n of 3", natsconn.ServerPosition),
// and 0 for every other line. The bus logs a reconnect's server but no line for a first
// connection, which the servers' own /connz names instead (live_connected, connectionHolder). The
// bus writes its lines in Go's text format through the default logger; a JSON record of the same
// line is read by its fields.
func reconnectedMember(line proofLine, instance string) int {
	if !strings.Contains(line.msg, "envoy nats reconnected") {
		return 0
	}
	if matchesListenerConnection(line.Name, instance) {
		var member, total int
		if _, err := fmt.Sscanf(line.Server, "%d of %d", &member, &total); err == nil && total == 3 {
			return member
		}
	}
	nameMatch := loggedName.FindStringSubmatch(line.msg)
	if len(nameMatch) != 2 || !matchesListenerConnection(nameMatch[1], instance) {
		return 0
	}
	match := memberPosition.FindStringSubmatch(line.msg)
	if len(match) != 2 {
		return 0
	}
	member, _ := strconv.Atoi(match[1])
	return member
}

// A collector line is emitted only once its batch returned. An older binary has no collector;
// two completed reaper cycles after the boundary prove it had a whole subsequent pass to purge.
func rolePass(lines []proofLine, cutoff int64) (proofLine, bool) {
	cycles := 0
	var cycle proofLine
	for _, line := range lines {
		if line.msg == "role markers collected" && line.ServerTime.UnixNano() >= cutoff {
			return line, true
		}
		if line.msg == "role claim reaper cycle" && line.at >= cutoff {
			cycles++
			cycle = line
		}
	}
	if cycles >= 2 {
		for _, line := range lines {
			if line.msg == "role markers collected" {
				return proofLine{}, false
			}
		}
		return cycle, true
	}
	return proofLine{}, false
}

func runAwaitRolePass(args []string) error {
	flags := flag.NewFlagSet("await-role-pass", flag.ContinueOnError)
	path := flags.String("log", "", "listener log")
	cutoff := flags.Int64("after-ns", 0, "server time at which the last marker is old")
	wait := flags.Duration("wait", 5*time.Minute, "time allowed for the actual batch")
	if err := flags.Parse(args); err != nil {
		return err
	}
	deadline := time.Now().Add(*wait)
	var offset int64
	var passes []proofLine
	for {
		lines, next, err := readProofLogFrom(*path, offset)
		if err != nil {
			return err
		}
		offset = next
		for _, line := range lines {
			if line.msg == "role markers collected" || line.msg == "role claim reaper cycle" {
				passes = append(passes, line)
			}
		}
		if line, ok := rolePass(passes, *cutoff); ok {
			fmt.Printf("%d %s\n", line.at, line.msg)
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no completed role reaper/collector pass after %d", *cutoff)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

type roleStreamEvidence struct {
	Before   streamEvidence `json:"before"`
	Messages []roleMessage  `json:"messages"`
	After    streamEvidence `json:"after"`
}

func runReadRoles(args []string) error {
	flags := flag.NewFlagSet("read-roles", flag.ContinueOnError)
	url := flags.String("nats", "", "NATS URL")
	out := flags.String("out", "", "JSON output")
	if err := flags.Parse(args); err != nil {
		return err
	}
	conn, js, err := connect(*url)
	if err != nil {
		return err
	}
	defer conn.Close()
	const stream = "KV_" + bus.RoleClaimBucket
	proof := roleStreamEvidence{}
	proof.Before, err = readStream(conn, stream)
	if err != nil {
		return err
	}
	if proof.Before.Info.State.Msgs > 0 {
		sub, err := js.SubscribeSync("$KV."+bus.RoleClaimBucket+".>", nats.BindStream(stream), nats.OrderedConsumer(), nats.DeliverAll())
		if err != nil {
			return err
		}
		defer sub.Unsubscribe()
		for {
			message, err := sub.NextMsg(30 * time.Second)
			if err != nil {
				return err
			}
			meta, err := message.Metadata()
			if err != nil {
				return err
			}
			row := roleMessage{Key: strings.TrimPrefix(message.Subject, "$KV."+bus.RoleClaimBucket+"."), Sequence: meta.Sequence.Stream, Stored: meta.Timestamp.UnixNano(), Read: time.Now().UnixNano(), Operation: message.Header.Get("KV-Operation")}
			if row.Operation == "" {
				row.Operation = "PUT"
				if err := json.Unmarshal(message.Data, &row.Claim); err != nil {
					return err
				}
			}
			proof.Messages = append(proof.Messages, row)
			if meta.NumPending == 0 {
				break
			}
		}
	}
	proof.After, err = readStream(conn, stream)
	if err != nil {
		return err
	}
	return writeJSON(*out, proof)
}
