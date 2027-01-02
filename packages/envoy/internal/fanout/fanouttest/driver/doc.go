// Package driver holds the sessions of a run of the fan-out harness: each signs in through nativeclient, as an
// agent's session does, takes the mail that fan-out and the read service give it, and answers each message at once.
// The sessions and their topics are those of the staged day that the pace program plays. The driver writes down
// what each host got and when, and judges nothing. It starts and stops no server and no service.
package driver
