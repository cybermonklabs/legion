package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"syscall"
)

type apiTestTransport func(*http.Request) (*http.Response, error)

func (fn apiTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func refusedTestDial() *api {
	return &api{base: "http://dispatch.example", client: &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
		},
	}}}
}
