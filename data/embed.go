// Package data embeds the label-change data file.
package data

import _ "embed"

// LabelChanges is the content of k8s-label-changes.yaml.
//
//go:embed k8s-label-changes.yaml
var LabelChanges []byte
