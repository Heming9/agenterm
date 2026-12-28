// Package targz creates deterministic, single-executable downloads.
package targz

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
)

// Single preserves the executable's bytes and always stores mode 0755.
func Single(name string, data []byte) ([]byte, error) {
	var out bytes.Buffer
	gz, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(gz)
	header := &tar.Header{Name: name, Size: int64(len(data)), Mode: 0755, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}
	if err := tw.WriteHeader(header); err != nil {
		return nil, err
	}
	if _, err := tw.Write(data); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
