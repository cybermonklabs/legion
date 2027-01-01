package testnats

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// PipeServer stands in for a NATS server over an in-memory pipe (nats.InProcessServer). A connection
// made in a testing/synctest bubble with nats.NoReconnect then has no goroutine or socket outside
// the bubble, so a wait on it moves the bubble's clock. It speaks as much of the protocol as a
// request needs: it holds no stream, and answers each publish as its answer function says. It takes
// the next line also while its client reads none of its answers, since a NATS client can write while it
// holds the lock that its own reader waits for.
type PipeServer struct {
	answer func(subject string) (payload string, permitted bool)

	mu   sync.Mutex
	sent []string
}

// NewPipeServer answers a publish that asks for a reply with the payload answer gives for its
// subject. Where answer does not permit the subject, the server refuses the publish as a grant that
// lacks it does, and the request behind it waits out its own bound.
func NewPipeServer(answer func(subject string) (payload string, permitted bool)) *PipeServer {
	return &PipeServer{answer: answer}
}

const unreadAnswers = 1024

func (p *PipeServer) InProcessConn() (net.Conn, error) {
	client, server := net.Pipe()
	go p.serve(server)
	return client, nil
}

// Sent is each line that the clients sent once connected, as its verb and its first argument.
func (p *PipeServer) Sent() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

func (p *PipeServer) record(fields []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, strings.Join(fields[:min(len(fields), 2)], " "))
}

func (p *PipeServer) serve(conn net.Conn) {
	defer conn.Close()
	answers := make(chan string, unreadAnswers)
	defer close(answers)
	go writeEach(conn, answers)
	answers <- `INFO {"server_id":"stand-in","version":"2.10.29","proto":1,"headers":true,"max_payload":1048576}` + "\r\n"
	lines := bufio.NewReader(conn)
	subscriptions := map[string]string{}
	connected := false
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] == "CONNECT" {
			continue
		}
		if connected {
			p.record(fields)
		}
		answer := ""
		switch fields[0] {
		case "PING":
			connected = true
			answer = "PONG\r\n"
		case "SUB":
			subscriptions[fields[1]] = fields[len(fields)-1]
		case "PUB", "HPUB":
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			if _, err := io.CopyN(io.Discard, lines, int64(size+len("\r\n"))); err != nil {
				return
			}
			answer = p.published(fields, subscriptions)
		}
		if answer != "" {
			answers <- answer
		}
	}
}

func writeEach(conn net.Conn, answers <-chan string) {
	for answer := range answers {
		if _, err := io.WriteString(conn, answer); err != nil {
			conn.Close()
		}
	}
}

func (p *PipeServer) published(fields []string, subscriptions map[string]string) string {
	payload, permitted := p.answer(fields[1])
	if !permitted {
		return fmt.Sprintf("-ERR 'Permissions Violation for Publish to %q'\r\n", fields[1])
	}
	sizes := 1
	if fields[0] == "HPUB" {
		sizes = 2
	}
	if len(fields) != 3+sizes {
		return ""
	}
	sid, subscribed := subscribedTo(subscriptions, fields[2])
	if !subscribed {
		return ""
	}
	return fmt.Sprintf("MSG %s %s %d\r\n%s\r\n", fields[2], sid, len(payload), payload)
}

func subscribedTo(subscriptions map[string]string, reply string) (string, bool) {
	for subject, sid := range subscriptions {
		if subject == reply {
			return sid, true
		}
		if prefix, wild := strings.CutSuffix(subject, ".*"); wild && strings.HasPrefix(reply, prefix+".") && !strings.Contains(reply[len(prefix)+1:], ".") {
			return sid, true
		}
	}
	return "", false
}
