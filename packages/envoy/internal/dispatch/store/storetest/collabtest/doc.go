// Package collabtest is the xid window rigs' structural check on Dispatch's collaborators: the
// services, stores and HTTP peers Dispatch calls outside its own Postgres. Its helpers build only
// under the testhooks tag.
//
// A call to a collaborator inside a transaction's xid window holds the transaction ID and the
// pooled connection until the call ends. The window starts at the first statement that writes,
// inline or batched, and ends with the transaction (store.InXidWindow, which storetest.XidTracer
// opens). Holding the connection starves the pool and stretches the window whatever the machine's
// speed. A rig wraps the collaborators it hands the product in decorators that call Check on each
// method that takes a context. Check fails the test if the context carries the window's mark. The
// check reads no clock.
//
// Most decorators sit beside the rig because importing the docs and api interfaces here would
// create an import cycle in those packages' tests. The shared helpers include Check, the identity
// decorator CheckedIdentity, the HTTP client for the Envoy listener and GitHub App clients, and
// RecordedFailures for tests that exercise Check itself.
package collabtest
