// Package routing owns route policy, query models, wire writers, and pure document-schema helpers.
// It also records paths mounted outside the Dispatch API route table and the modules that serve them.
// Server admission and permission checks consume these values without becoming routing dependencies.
// The interfaces of a decoded body and of a response writer let modules supply their checks and
// answers without importing the server.
package routing
