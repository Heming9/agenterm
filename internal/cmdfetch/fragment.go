// Package cmdfetch embeds the shared Windows download routines in each
// bootstrap script so clients need no separate helper download.
package cmdfetch

import _ "embed"

// Platform sets arch and sys for the native OS, even from a WOW64 prompt.
// An empty arch lets each bootstrap report its own unsupported-platform error.
//
//go:embed platform.cmd
var Platform string

// Script requires delayed expansion off, a :stage callback and the variables
// sys, work, url (ending in .exe), candidate, member and expected (EXE SHA-256).
//
//go:embed download.cmd
var Script string
