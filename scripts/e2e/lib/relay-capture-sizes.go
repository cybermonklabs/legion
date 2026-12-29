//go:build ignore

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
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
		item := contracts.AgentSendEnvelope(session, "", contracts.Message{Text: string(text), ExpectsReply: contracts.ExpectsReplyUnset})
		encoded, err := json.Marshal(item)
		if err != nil {
			return fmt.Errorf("encode the envelope of %s: %w", file, err)
		}
		out.Messages = append(out.Messages, message{File: file, TextBytes: len(text), EnvelopeBytes: len(encoded)})
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
