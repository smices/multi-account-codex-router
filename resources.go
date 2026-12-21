// Package resources carries the bundled presets and optional skills for standalone installs.
package resources

import "embed"

//go:embed presets/sol-luna shared-skills
var Files embed.FS

// Workbench is the self-contained, prebuilt SvelteKit page. No frontend tools
// are needed when compiling or running the Go executable.
//
//go:embed workbench-ui/embedded.html.gz
var Workbench []byte
