//go:build testhooks

package embed

// AzureEmbedRequestForTest is the body the Azure client sends, for the tests of a stand-in that reads it.
type AzureEmbedRequestForTest = azureEmbedRequest
