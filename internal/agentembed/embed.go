package agentembed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"embed"
	"io/fs"
)

//go:embed macosagent/Package.swift macosagent/Sources all:prebuilt
var bundle embed.FS

// BuildBundleTarGz returns the Swift package and optional prebuilt agent.
func BuildBundleTarGz() ([]byte, error) {
	var result bytes.Buffer
	compressed := gzip.NewWriter(&result)
	archive := tar.NewWriter(compressed)
	err := fs.WalkDir(bundle, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := bundle.ReadFile(path)
		if err != nil {
			return err
		}
		mode := int64(0644)
		if path == "prebuilt/ReimsCoherenceAgent" {
			mode = 0755
		}
		if err := archive.WriteHeader(&tar.Header{Name: path, Size: int64(len(content)), Mode: mode}); err != nil {
			return err
		}
		_, err = archive.Write(content)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	if err := compressed.Close(); err != nil {
		return nil, err
	}
	return result.Bytes(), nil
}
