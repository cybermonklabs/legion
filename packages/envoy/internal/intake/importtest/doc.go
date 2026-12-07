// Package importtest holds webhook intake's import rules (R1 and R13 of dispatch://INFRA-8421),
// read from `go list` over the module's own sources: no package of the two programs imports
// Cipher's or Dispatch's internals, the receiver links no CI store, no GitHub client and no
// package of Dispatch or Cipher, and the session listener links no intake package. It has no code
// of its own.
package importtest
