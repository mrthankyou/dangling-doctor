// Package bundled embeds the rule files shipped with kubectl-dangling.
package bundled

import "embed"

// FS holds the built-in rule files.
//
//go:embed *.yaml
var FS embed.FS
