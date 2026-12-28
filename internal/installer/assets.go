// Package installer contains the installation scripts and release download assets.
package installer

import (
	"agenterm/internal/fetch"
	"agenterm/internal/i18n"
	"agenterm/internal/theme"
	"embed"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

//go:embed install.sh install.cmd install.ps1
var content embed.FS

var resourceKey = regexp.MustCompile(`installer\.[a-z0-9.]+`)

func Script(name string) ([]byte, error) {
	data, err := content.ReadFile(name)
	if err != nil {
		return nil, err
	}
	if name == "install.ps1" {
		batch, err := Script("install.cmd")
		if err != nil {
			return nil, err
		}
		return []byte(strings.Replace(string(data), "@CMD@", string(batch), 1)), nil
	}
	cmd := strings.HasSuffix(name, ".cmd")
	logo := theme.TerminalLogo()
	wordmark := theme.InstallerWordmark()
	template := strings.NewReplacer(
		"@PLATFORM@", fetch.Platform,
		"@DOWNLOAD_SH@", fetch.Shell,
		"@DOWNLOAD@", fetch.CMD,
		"@LOGO_TOP@", logo[0], "@LOGO_MIDDLE@", logo[1], "@LOGO_BOTTOM@", logo[2],
		"@WORDMARK_TOP@", wordmark[0], "@WORDMARK_BOTTOM@", wordmark[1],
		"@COLOR_PRIMARY_SGR@", theme.PrimarySGR(),
		"@COLOR_PRIMARY@", theme.InstallerColor("primary"),
		"@COLOR_SUCCESS@", theme.InstallerColor("success"),
	).Replace(string(data))
	unique := make(map[string]string)
	for _, key := range resourceKey.FindAllString(template, -1) {
		unique[key] = ""
	}
	keys := make([]string, 0, len(unique))
	for key := range unique {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for index, key := range keys {
		unique[key] = fmt.Sprintf("k%d", index)
	}
	template = resourceKey.ReplaceAllStringFunc(template, func(key string) string { return unique[key] })
	template = strings.ReplaceAll(template, "@TRANSLATIONS@", i18n.ScriptTranslations(cmd, unique))
	if cmd {
		template = strings.ReplaceAll(strings.ReplaceAll(template, "\r\n", "\n"), "\n", "\r\n")
	}
	return []byte(template), nil
}
