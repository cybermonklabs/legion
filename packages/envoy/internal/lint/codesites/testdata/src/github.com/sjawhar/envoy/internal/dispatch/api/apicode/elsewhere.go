package apicode

// Elsewhere is a code declared in a file declarationFiles does not embed.
var Elsewhere = both("ELSEWHERE", 400) // want `^codesites: Elsewhere is declared in elsewhere\.go, which declarationFiles does not embed \(//go:embed codes\.go \*_code\.go\), so the page of problem types cannot read its meaning: declare it in a file of those$`
