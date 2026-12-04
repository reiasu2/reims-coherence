package agentembed

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestRenderInstallScript(t *testing.T) {
	opts := InstallOptions{Port: 8765, Token: "a'&+% `$HOME\nREIMS_CONFIG\n你好", VMName: "guest's \"VM\"\n$(false)"}
	script := RenderInstallScript(opts)
	for _, required := range []string{
		"#!/bin/sh\nset -eu", `umask 077`, `Library/Application Support/ReimsCoherence`, `Library/LaunchAgents`,
		`com.reims.coherence.agent`, `curl --fail --silent --show-error --globoff`, `tar -xzf`, `uname -m`,
		`prebuilt/ReimsCoherenceAgent`, `file -b`, `xcode-select --install`, `swift build`, `-c release`, `--show-bin-path`,
		`install -m 755`, `install -m 600`, `install -m 644`, `launchctl bootout`, `launchctl bootstrap`, `launchctl kickstart`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("installer missing %q", required)
		}
	}
	_, afterCurl, ok := strings.Cut(script, `--output "$work/bundle.tar.gz" '`)
	if !ok {
		t.Fatal("installer has no single-quoted download URL")
	}
	literal, _, _ := strings.Cut(afterCurl, "'\n")
	download, err := url.Parse(literal)
	if err != nil {
		t.Fatal(err)
	}
	if download.Scheme != "http" || download.Host != "10.0.2.2:8765" || download.Path != "/agent/bundle" || download.Query().Get("token") != opts.Token {
		t.Errorf("invalid bundle download URL %q", literal)
	}
	_, hereDoc, ok := strings.Cut(script, "<<'REIMS_CONFIG'\n")
	if !ok {
		t.Fatal("installer has no quoted config heredoc")
	}
	config, _, ok := strings.Cut(hereDoc, "\nREIMS_CONFIG\n")
	if !ok {
		t.Fatal("installer has no config heredoc terminator")
	}
	var saved InstallOptions
	if err := json.Unmarshal([]byte(config), &saved); err != nil {
		t.Fatal(err)
	}
	opts.Host = "10.0.2.2"
	if saved != opts {
		t.Errorf("config = %#v, want %#v", saved, opts)
	}
}

func TestRenderInstallScriptHost(t *testing.T) {
	for _, host := range []string{"::1", "[::1]"} {
		script := RenderInstallScript(InstallOptions{Host: host, Port: 8765, Token: "token"})
		if !strings.Contains(script, "'http://[::1]:8765/agent/bundle?token=token'") || !strings.Contains(script, `"host":"::1"`) {
			t.Errorf("installer mishandled IPv6 host %q", host)
		}
	}
	script := RenderInstallScript(InstallOptions{Host: "guest'name", Port: 8765, Token: "token"})
	if !strings.Contains(script, `'http://guest'"'"'name:8765/agent/bundle?token=token'`) {
		t.Error("installer did not escape the URL for POSIX sh")
	}
}

func TestRenderInstallScriptInvalidOptions(t *testing.T) {
	for _, opts := range []InstallOptions{{}, {Token: "token"}, {Port: 8765}, {Port: -1, Token: "token"}, {Port: 65536, Token: "token"}} {
		script := RenderInstallScript(opts)
		if !strings.Contains(script, "exit 1\n") || !strings.Contains(script, "port (1-65535) and token") || strings.Contains(script, "curl") {
			t.Errorf("options %#v did not produce an error script", opts)
		}
	}
}
