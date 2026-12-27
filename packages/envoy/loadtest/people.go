package main

import (
	"context"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/loadtest/signin"
)

var people = sync.OnceValues(signin.FromEnv)

func setPerson(ctx context.Context, header http.Header, base, name string, origin bool) error {
	p, err := people()
	if err != nil {
		return err
	}
	return p.Set(ctx, header, base, name, origin)
}

func personHeader(ctx context.Context, base, name string) (http.Header, error) {
	header := http.Header{}
	if err := setPerson(ctx, header, base, name, true); err != nil {
		return nil, err
	}
	return header, nil
}

func isWrite(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}
