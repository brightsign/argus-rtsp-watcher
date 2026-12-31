// Package profiles carries the bundled camera profiles inside the binary.
package profiles

import "embed"

// FS holds every bundled *.yaml camera profile.
//
//go:embed *.yaml
var FS embed.FS
