package components

import (
	"agenterm/internal/targz"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"strings"
)

// Keep the names sorted for the same SHA256SUMS ordering as sourceMetadata.
var clientNames = []string{
	"agenterm-client-cli-linux-amd64", "agenterm-client-cli-linux-arm64",
	"agenterm-client-cli-macos-amd64", "agenterm-client-cli-macos-arm64",
	"agenterm-client-cli-windows-amd64.exe", "agenterm-client-cli-windows-arm64.exe",
}

// BuildClientDownloads uses the same tar.gz encoder as on-demand downloads.
// SHA256SUMS pins the original executable regardless of the transfer format.
func BuildClientDownloads(source fs.FS) (map[string][]byte, error) {
	files := make(map[string][]byte)
	var manifest bytes.Buffer
	for _, name := range clientNames {
		data, err := fs.ReadFile(source, name)
		if err != nil {
			return nil, err
		}
		compressed, err := targz.Single(name, data)
		if err != nil {
			return nil, err
		}
		files[strings.TrimSuffix(name, ".exe")+".tar.gz"] = compressed
		fmt.Fprintf(&manifest, "%x  %s\n", sha256.Sum256(data), name)
	}
	files["SHA256SUMS"] = manifest.Bytes()
	return files, nil
}
