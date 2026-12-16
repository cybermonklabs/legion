package pglisten

import "time"

// SetHubBackoff sets the wait before each redial of hub's connection, in place of RedialBackoff, for
// a row that moves a fake clock to the end of a backoff it knows. It is set before Run.
func SetHubBackoff(hub *Hub, backoff func(attempt int) time.Duration) { hub.backoff = backoff }

// HubRunning is whether hub's Run has started, so a row registers only once Run is past its
// start.
func HubRunning(hub *Hub) bool {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return hub.started
}

// ListenerBackoffFor is l's wait before its attempt'th redial in a row.
func ListenerBackoffFor(l *Listener, attempt int) time.Duration { return l.backoffFor(attempt) }

// ListenerStatement is the statement l's LISTEN sends on each connection it dials.
func ListenerStatement(l *Listener) string { return statement(l.Channels) }
