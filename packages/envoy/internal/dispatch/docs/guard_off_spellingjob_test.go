//go:build spellingjob && !spellguard

package docs

// spellguardBuild says the rows run at the spellguard build, whose path-wide check records each
// search for spellings that runs with no place (pmdoc.SearchViolations).
const spellguardBuild = false
