package i18n

import (
	"fmt"
	"sort"
	"strings"
)

// ScriptTranslations renders the requested resources with compact script keys.
// Both languages are included: selection happens on the client.
func ScriptTranslations(cmd bool, names map[string]string) string {
	keys := make([]string, 0, len(names))
	for key := range names {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	if !cmd {
		b.WriteString("text() {\n case \"$chinese:$1\" in\n")
	}
	for _, key := range keys {
		for index, lang := range []string{"en", "zh-CN"} {
			value := Text(lang, key)
			if cmd {
				if index == 1 {
					b.WriteString("if defined zh ")
				}
				fmt.Fprintf(&b, "set \"%s=%s\"\n", names[key], strings.ReplaceAll(value, "%", "%%"))
			} else {
				fmt.Fprintf(&b, " '%d:%s') printf '%%s' '%s';;\n", index, names[key], strings.ReplaceAll(value, "'", "'\"'\"'"))
			}
		}
	}
	if !cmd {
		b.WriteString(" esac\n}\n")
	}
	return b.String()
}
