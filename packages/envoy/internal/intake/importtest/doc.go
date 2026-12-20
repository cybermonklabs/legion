// Package importtest holds webhook intake's import rules, read from go list over the module's
// own sources: the receiver links no CI store, no GitHub client and no package of Dispatch or
// Cipher, and the session listener links no intake package. It has no code of its own.
package importtest
