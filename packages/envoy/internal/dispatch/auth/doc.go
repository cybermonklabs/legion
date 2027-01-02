// Package auth holds the browser session cookies of Dispatch and the keys that sign them
// (session.go), the parsing of the sign-in callback (callback.go) and the interface of the people
// store (people.go). It also holds the shared agent tokens and the address of a caller
// (agent_token.go), and the credentials of the GitHub App (app.go). Beside them are the account
// that a verified sign-in names, with the interface of its store and its browser cookie
// (principal.go), and the limit on a warning that a caller's requests can repeat (caller_log.go).
//
// A deployment reads the credentials of the GitHub App from the DISPATCH_APP_* variables of its
// environment (LoadAppFromEnv). On a developer's machine they come from
// ~/.local/share/dispatch/app.json (ReadApp), which a person writes by hand with the client ID and
// the private key (PEM) of the App. The variables take precedence over the file (cmd/dispatchd's
// loadAppCredentials). Dispatch only reads that file, and never creates or changes it. A person
// registers the App once, as docs/site/src/content/docs/legion/running-legion.md, "The GitHub
// Apps", says.
package auth
