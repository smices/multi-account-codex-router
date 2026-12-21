// Package resources carries the bundled presets and optional skills for standalone installs.
package resources

import "embed"

//go:embed presets/sol-luna shared-skills
var Files embed.FS
