package embeds

import _ "embed"

//go:embed no-such-file.txt
var Text string
