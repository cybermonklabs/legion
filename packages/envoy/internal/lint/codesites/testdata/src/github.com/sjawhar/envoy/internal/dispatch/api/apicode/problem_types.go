package apicode

import "embed"

// declarationFiles are the files that declare codes.
//
//go:embed codes.go *_code.go
var declarationFiles embed.FS
