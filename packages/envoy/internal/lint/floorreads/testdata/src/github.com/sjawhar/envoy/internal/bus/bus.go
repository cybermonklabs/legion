package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

type Client struct{}

type CIPurgeOperator struct{}

type Other struct{}

func (c *Client) NextStoredMessageAbove(ctx context.Context, floor uint64, subject string, since time.Time) ([]byte, error) {
	if since.IsZero() {
		return json.Marshal(struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"` // allowed read
		}{floor + 1, subject})
	}
	return json.Marshal(struct {
		StartTime time.Time `json:"start_time"`   // want `json tag "start_time" names a stored-message read by start_time`
		NextFor   string    `json:"next_by_subj"` // allowed read
	}{since.UTC(), subject})
}

func (c *Client) NextStoredMessage(ctx context.Context, subject string, seq uint64) ([]byte, error) {
	return json.Marshal(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"` // allowed read
	}{seq, subject})
}

func (c *Client) ReadFloor(ctx context.Context, since time.Time) ([]byte, error) {
	return json.Marshal(struct {
		StartTime time.Time `json:"start_time"` // allowed read
		NoHeader  bool      `json:"no_hdr"`
	}{since.UTC(), true})
}

func (c *Client) SequenceAt(ctx context.Context, since time.Time, subject string) ([]byte, error) {
	if subject == "" {
		return json.Marshal(struct {
			StartTime time.Time `json:"start_time"` // allowed read
			NoHeader  bool      `json:"no_hdr"`
		}{since.UTC(), true})
	}
	return json.Marshal(struct {
		StartTime time.Time `json:"start_time"`   // allowed read
		NextFor   string    `json:"next_by_subj"` // want `json tag "next_by_subj" names a stored-message read by subject`
	}{since.UTC(), subject})
}

func (o *CIPurgeOperator) nextCIPurgeMessage(seq uint64) ([]byte, error) {
	return json.Marshal(struct {
		Seq      uint64 `json:"seq"`
		Next     string `json:"next_by_subj"` // allowed read
		NoHeader bool   `json:"no_hdr"`
	}{seq, "ci.copies.>", true})
}

type nextRead struct {
	NextFor string `json:"next_by_subj"` // want `json tag "next_by_subj" names a stored-message read by subject`
}

func NextStoredMessageAbove(floor uint64, subject string) ([]byte, error) {
	return json.Marshal(map[string]any{"seq": floor + 1, "next_by_subj": subject}) // want `string holding "next_by_subj" names a stored-message read by subject`
}

func (o *Other) SequenceAt(since time.Time) ([]byte, error) {
	return json.Marshal(map[string]any{"start_time": since.UTC()}) // want `string holding "start_time" names a stored-message read by start_time`
}

func (o *Other) FirstStoredMessage(subject string) ([]byte, error) {
	return json.Marshal(map[string]any{"seq": 1, "next_by_subj": subject}) // want `string holding "next_by_subj" names a stored-message read by subject`
}

func (c *Client) nextCIPurgeMessage(seq uint64) ([]byte, error) {
	return json.Marshal(map[string]any{"seq": seq, "next_by_subj": "ci.copies.>"}) // want `string holding "next_by_subj" names a stored-message read by subject`
}

func (c *Client) StoredMessageAt(seq uint64) ([]byte, error) {
	return json.Marshal(struct {
		Seq      uint64 `json:"seq"`
		NoHeader bool   `json:"no_hdr"`
	}{seq, true})
}

func (c *Client) LastStoredMessage(subject string) ([]byte, error) {
	return json.Marshal(struct {
		LastFor string `json:"last_by_subj"`
	}{subject})
}

func (c *Client) logStart(pid int, start time.Time) string {
	return fmt.Sprintf("listener pid=%d start_time=%d", pid, start.Unix())
}
