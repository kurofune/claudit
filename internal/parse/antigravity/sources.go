package antigravity

import "embed"

// Sources is this package's own source, for srchash.
//
//go:embed *.go
var Sources embed.FS
