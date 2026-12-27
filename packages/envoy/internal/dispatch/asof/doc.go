// Package asof reconstructs content at a past-time cut while retaining present access protection.
// Shadows preserve the physical row's protection and writer provenance, including NULLs.
// Verified undelivered source identities are read from the present message row because repairs
// attach them without a dated content event; an unresolved identity is not a known-empty source.
package asof
