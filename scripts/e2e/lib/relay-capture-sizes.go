//go:build ignore

// relay-capture-sizes prints, as one JSON object, the names and sizes relay-too-large-sessions.sh
// sizes its probes against, each one computed by the listener's own code in the checkout it is
// built from: the stream (bus.Stream), a session's own agent subject
// (contracts.LegacyAgentSubject), its consumer (bus.SessionConsumerName), the most bytes the
// relay frame's headers take on that subject (bus.RelayFrameHeaderBytes), and, for each text file
// given, the bytes of the envelope POST /v1/messages/send builds of a request that names only
// target_session and message: contracts.AgentSendEnvelope of the message the route reads from
// such a request, encoded as the bus measures it (encoding/json). The script reads the stored copy
// of one such message as well, and keeps both readings.
//
// It belongs to no package: relay-too-large-sessions.sh builds it with `go build -overlay` as
// packages/envoy/cmd/relay-capture-sizes/main.go, the one kind of place the listener's internal
// packages can be imported from, and that directory is the overlay's alone. The build tag keeps
// Gazelle and every package build of this directory off it.
//
// Usage: relay-capture-sizes <session id> [<text file>...]
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

type message struct {
	File          string `json:"file"`
	TextBytes     int    `json:"text_bytes"`
	EnvelopeBytes int    `json:"envelope_bytes"`
}

type sizes struct {
	Stream                string    `json:"stream"`
	SessionID             string    `json:"session_id"`
	Subject               string    `json:"subject"`
	Consumer              string    `json:"consumer"`
	RelayFrameHeaderBytes int       `json:"relay_frame_header_bytes"`
	Messages              []message `json:"messages"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "relay-capture-sizes:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: relay-capture-sizes <session id> [<text file>...]")
	}
	session := args[0]
	consumer, ok := bus.SessionConsumerName(session)
	if !ok {
		return fmt.Errorf("session id %q names no session consumer", session)
	}
	subject := contracts.LegacyAgentSubject(session)
	out := sizes{
		Stream:                bus.Stream,
		SessionID:             session,
		Subject:               subject,
		Consumer:              consumer,
		RelayFrameHeaderBytes: bus.RelayFrameHeaderBytes(subject),
		Messages:              []message{},
	}
	for _, file := range args[1:] {
		text, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		// The route's own reading of {"target_session", "message"}: no source (the envelope's
		// "agent"), no source session (so no sender stamp), no payload and no expects_reply.
		item := contracts.AgentSendEnvelope(session, "", contracts.Message{Text: string(text), ExpectsReply: contracts.ExpectsReplyUnset})
		encoded, err := json.Marshal(item)
		if err != nil {
			return fmt.Errorf("encode the envelope of %s: %w", file, err)
		}
		out.Messages = append(out.Messages, message{File: file, TextBytes: len(text), EnvelopeBytes: len(encoded)})
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
