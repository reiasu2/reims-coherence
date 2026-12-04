package agentembed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"testing"
)

func TestBuildBundleTarGz(t *testing.T) {
	data, err := BuildBundleTarGz()
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	archive := tar.NewReader(compressed)
	seen := make(map[string]bool)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if seen[header.Name] || header.Typeflag != tar.TypeReg {
			t.Fatalf("unexpected archive entry %q (%v)", header.Name, header.Typeflag)
		}
		seen[header.Name] = true
		got, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		want, err := bundle.ReadFile(header.Name)
		if err != nil {
			t.Fatalf("archive entry %q is missing from embedded files: %v", header.Name, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("archive contents differ for %q", header.Name)
		}
		if header.Name == "prebuilt/ReimsCoherenceAgent" && header.Mode != 0755 {
			t.Errorf("prebuilt agent mode = %o, want 755", header.Mode)
		}
	}
	if _, err := io.Copy(io.Discard, compressed); err != nil {
		t.Fatalf("gzip trailer: %v", err)
	}
	if err := fs.WalkDir(bundle, ".", func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && !seen[path] {
			t.Errorf("missing archive entry %q", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"macosagent/Package.swift",
		"macosagent/Sources/ReimsCoherenceAgent/AgentMain.swift",
		"macosagent/Sources/ReimsCoherenceAgent/Applications.swift",
		"macosagent/Sources/ReimsCoherenceAgent/Capture.swift",
		"macosagent/Sources/ReimsCoherenceAgent/Connection.swift",
		"macosagent/Sources/ReimsCoherenceAgent/Input.swift",
		"macosagent/Sources/ReimsCoherenceAgent/Protocol.swift",
		"macosagent/Sources/ReimsCoherenceAgent/Windows.swift",
		"prebuilt/.gitkeep",
	} {
		if !seen[required] {
			t.Errorf("missing required file %q", required)
		}
	}
}
