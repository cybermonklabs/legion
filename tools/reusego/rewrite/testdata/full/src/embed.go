package full

import _ "embed"

//go:generate echo the generator runs here

//go:embed answer.txt
var answer string

// Answer returns what the package embeds.
func Answer() string { return answer }
