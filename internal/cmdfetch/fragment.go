// Package cmdfetch embeds the shared Windows download routines in each
// bootstrap script so clients need no separate helper download.
package cmdfetch

import _ "embed"

// Script requires delayed expansion off, a :stage callback and the variables
// sys, work, url (ending in .exe), candidate, member and expected (EXE SHA-256).
//
//go:embed download.cmd
var Script string
