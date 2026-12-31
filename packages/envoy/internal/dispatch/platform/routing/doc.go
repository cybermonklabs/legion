// Package routing owns route policy, query models, wire writers, and pure document-schema helpers.
// It also records paths mounted outside the Dispatch API route table and the modules that serve them.
// Server admission and permission checks consume these values without becoming routing dependencies.
package routing
