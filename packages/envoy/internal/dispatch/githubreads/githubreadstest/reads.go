// Package githubreadstest lists the GitHub reads that tests check one by one.
package githubreadstest

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"

// Reads is every read whose attempts Dispatch records.
func Reads() []githubreads.Read {
	return []githubreads.Read{githubreads.WebhookRedelivery, githubreads.ArchitectureImport, githubreads.DeliveryReconcile, githubreads.CIReconcile}
}
