package api

// serverIssuesState holds the issues module's part of server.
type serverIssuesState struct {
	// rosters is how this process reads and refreshes the stored listener answer every process's
	// issue reads judge routes against and agents lists list (issue_route_status.go). Only
	// register gives it non-zero TTLs.
	rosters rosterCache
}
