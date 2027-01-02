package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const (
	dashboardLive = "live"
	dashboardSSE  = "sse"
)

func probeDashboard(ctx context.Context, dispatch string) (string, string, error) {
	liveURL, err := servedLiveSocketURL(ctx, dispatch, "viewer-probe")
	if err != nil {
		return "", "", err
	}
	header, err := personHeader(ctx, dispatch, "viewer-probe")
	if err != nil {
		return "", "", err
	}
	dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, resp, dialErr := dialer.DialContext(ctx, liveURL, header)
	if dialErr == nil {
		_ = conn.Close()
		return dashboardLive, liveURL, nil
	}
	liveAnswer := dialErr.Error()
	if resp != nil {
		liveAnswer = resp.Status
		_ = resp.Body.Close()
	}

	sseURL := dispatch + ssePath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sseURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header = header.Clone()
	req.Header.Set("Accept", "text/event-stream")
	client := &http.Client{Timeout: 30 * time.Second}
	sseResp, sseErr := client.Do(req)
	sseAnswer := "no answer"
	if sseErr != nil {
		sseAnswer = sseErr.Error()
	}
	if sseErr == nil {
		sseAnswer = sseResp.Status
		streams := sseResp.StatusCode == http.StatusOK &&
			strings.HasPrefix(sseResp.Header.Get("Content-Type"), "text/event-stream")
		_ = sseResp.Body.Close()
		if streams {
			return dashboardSSE, sseURL, nil
		}
	}
	return "", "", fmt.Errorf("the Dispatch at %s serves no dashboard stream: /ws/live answered %s, and GET %s answered %s",
		redactURL(dispatch), liveAnswer, ssePath, sseAnswer)
}
