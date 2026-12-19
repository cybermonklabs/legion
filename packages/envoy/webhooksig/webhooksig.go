// Package webhooksig publishes the listener's webhook signatures: GitHub's X-Hub-Signature-256 and
// Slack's X-Slack-Signature, each as a sender writes it and as the listener checks it. Every name
// forwards to internal/verify, by which the listener's webhook routes (internal/webhook) check a
// delivery, so a delivery signed here is checked by the listener's own verifier.
//
// It sits outside internal/ because Dispatch's code reaches Envoy only through public packages
// (ARCHITECTURE.md, Invariants), and Dispatch's webhook corpus (loadtest/cmd/webhook-corpus)
// signs its deliveries with these and checks them by them.
package webhooksig

import (
	"time"

	"github.com/sjawhar/envoy/internal/verify"
)

// Github forwards to internal/verify.Github: whether signature is body's sha256= HMAC under
// secret. An empty secret answers false for every signature.
func Github(secret string, body []byte, signature string) bool {
	return verify.Github(secret, body, signature)
}

// GithubSignature forwards to internal/verify.GithubSignature: the X-Hub-Signature-256 value
// GitHub sends with body under secret.
func GithubSignature(secret string, body []byte) string {
	return verify.GithubSignature(secret, body)
}

// Slack forwards to internal/verify.Slack: whether signature is body's v0= signature at timestamp
// under secret, with timestamp within 5 minutes of now. An empty secret answers false for every
// signature.
func Slack(secret string, body []byte, timestamp string, signature string, now time.Time) bool {
	return verify.Slack(secret, body, timestamp, signature, now)
}

// SlackSignature forwards to internal/verify.SlackSignature: the X-Slack-Signature value Slack
// sends with body at timestamp under secret.
func SlackSignature(secret, timestamp string, body []byte) string {
	return verify.SlackSignature(secret, timestamp, body)
}
