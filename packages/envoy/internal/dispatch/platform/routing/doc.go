// Package routing owns route policy, query models, wire writers, and pure document-schema helpers.
// It also records paths mounted outside the Dispatch API route table and the modules that serve them,
// and it holds the rule for the form of a refusal that a layer outside the routes writes: the
// request's path decides it (FormOfPath).
// Server admission and permission checks consume these values without becoming routing dependencies.
// The interfaces of a decoded body and of a response writer let modules supply their checks and
// answers without importing the server.
//
// It holds the form in which Dispatch's modules declare their HTTP operations to Huma. A module
// states each route once, as an Operation with ordinary Huma input and output types and its policy,
// and binds it to a handler (Bind, BindHandler). The server's layers, the published document and the
// module's Go client all read that one declaration. Huma reads the request and checks it, after the
// policy, at an address that nothing served before. At one that was served, the server's decoder
// fills the same input, so the answers stay as they were, and checks fewer of the rules in its tags
// (ReadByDecoder). The package links neither the server nor a store, so a program that writes the
// document, or calls an operation, links neither.
package routing
