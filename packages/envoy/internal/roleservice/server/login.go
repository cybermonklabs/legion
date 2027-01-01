package server

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const loginAnswer = 5 * time.Second

// The auth service sets the end of a login by its own clock, and the hub counts what is left by its own.
const loginLimit = natsgrant.MailLoginLife + roleservice.ClockLimit

func loginLeft(ctx context.Context, conn *nats.Conn) (time.Duration, error) {
	ctx, done := context.WithTimeout(ctx, loginAnswer)
	defer done()
	answer, err := conn.RequestWithContext(ctx, natsgrant.LoginSubject, nil)
	if err != nil {
		return 0, fmt.Errorf("ask the hub when the connection ends: %w", err)
	}
	var login struct {
		Data struct {
			Expires time.Duration `json:"expires"`
		} `json:"data"`
	}
	if err := json.Unmarshal(answer.Data, &login); err != nil {
		return 0, fmt.Errorf("read when the connection ends: %w", err)
	}
	left := login.Data.Expires
	if left <= 0 || left > loginLimit {
		return 0, fmt.Errorf("the hub ends the connection after %v, where 0 is never, and the role service needs an end within %v", left, loginLimit)
	}
	return left, nil
}
