package server

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsgrant"
)

const loginAnswer = 5 * time.Second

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
	if left <= 0 || left > natsgrant.MailLoginLife {
		return 0, fmt.Errorf("the hub ends the connection after %v, where 0 is never, and the role service needs an end within %v", left, natsgrant.MailLoginLife)
	}
	return left, nil
}
