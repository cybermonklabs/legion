// Package routing declares the paths mounted outside the Dispatch API route table, each with the
// module whose code serves it, and the interfaces the server asks of a decoded body and a response
// writer. The interfaces let modules supply those checks and answers without importing the server.
package routing
