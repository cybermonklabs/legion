//go:build testhooks

package pglisten

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARegistrationAfterRunStartsPanics(t *testing.T) {
	t.Parallel()
	dialed := make(chan struct{}, 1)
	hub := &Hub{Dial: func(ctx context.Context) (*pgx.Conn, error) {
		select {
		case dialed <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	hub.Handle("hub_test_a", func(string) {})
	runHub(t, hub)
	testwait.Receive(t, "the hub's first dial", dialed)

	for name, register := range map[string]func(){
		"Handle":         func() { hub.Handle("hub_test_b", func(string) {}) },
		"Wake":           func() { hub.Wake("hub_test_b") },
		"SignalOnly":     func() { hub.SignalOnly("hub_test_a") },
		"OnPayload":      func() { hub.OnPayload("hub_test_a", "p", func() {}) },
		"OnConnected":    func() { hub.OnConnected(func() {}) },
		"OnDisconnected": func() { hub.OnDisconnected(func() {}) },
		"Run":            func() { hub.Run(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				recovered := recover()
				message, _ := recovered.(string)
				if !strings.Contains(message, "Hub."+name) {
					t.Fatalf("%s after Run started recovered %v, want a panic naming Hub.%s", name, recovered, name)
				}
			}()
			register()
		})
	}
}
