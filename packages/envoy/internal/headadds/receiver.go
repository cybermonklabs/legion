package main

import (
	"bytes"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testport"
)

func receiverProgram() program {
	support := &companionBuild{}
	return program{
		name: "intake-receiver", module: "packages/envoy", pkg: "./cmd/intake-receiver", closed: true,
		setup: support.build,
		provision: func(t *testing.T, r *run) {
			intaketest.MakeStores(t, r.admin)
			support.start(t, r)
		},
		drive: driveReceiver,
	}
}

func driveReceiver(t *testing.T, r *run, binary string) (*process, string) {
	t.Helper()
	host, ports, err := testport.LoopbackPorts(2)
	if err != nil {
		t.Fatalf("take two loopback ports: %v", err)
	}
	public, observations := "http://"+net.JoinHostPort(host, strconv.Itoa(ports[0])), "http://"+net.JoinHostPort(host, strconv.Itoa(ports[1]))
	cmd := exec.Command(binary)
	cmd.Env = r.env(
		"ENVOY_GITHUB_WEBHOOK_SECRET="+intaketest.GitHubSecret,
		"ENVOY_SLACK_SIGNING_SECRET="+intaketest.SlackSecret,
		"NATS_URLS="+r.proxy.URL(),
		"ENVOY_INTAKE_LISTEN="+net.JoinHostPort(host, strconv.Itoa(ports[0])),
		"ENVOY_INTAKE_METRICS_LISTEN="+net.JoinHostPort(host, strconv.Itoa(ports[1])),
	)
	p := startProcess(t, "the intake receiver", cmd)
	p.awaitHealthy(t, observations+"/readyz", "")
	send := func(request *http.Request) {
		t.Helper()
		if status := intaketest.Send(t, request); status != http.StatusOK {
			t.Fatalf("the receiver answered %s %s with %d, want 200", request.Method, request.URL, status)
		}
	}
	send(intaketest.GitHubRequest(t, public+"/webhook/github", "push", "headadds-github", []byte(`{"ref":"refs/heads/main"}`), nil))
	send(intaketest.SlackRequest(t, public+"/webhook/slack", []byte(`{"type":"event_callback","event_id":"headadds-slack","event":{"type":"app_mention"}}`), time.Now()))
	large := bytes.Repeat([]byte("x"), 600<<10)
	for range 2 {
		send(intaketest.GitHubRequest(t, public+"/webhook/github", "push", "headadds-large", large, nil))
	}
	r.companion.drive(t, r)
	p.running(t)
	r.companion.finish(t, r)
	return p, observations + "/metrics"
}
