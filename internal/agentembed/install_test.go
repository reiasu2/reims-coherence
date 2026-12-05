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
	if AgentVersion != "0.1.20" {
		t.Errorf("AgentVersion = %q, want 0.1.20", AgentVersion)
	}
	for _, required := range []string{
		"#!/bin/sh\nset -eu", `umask 077`, `Library/Application Support/ReimsCoherence`, `Library/LaunchAgents`,
		`com.reims.coherence.agent`, `curl --fail --silent --show-error --globoff`, `tar -xzf`, `uname -m`,
		`prebuilt/ReimsCoherenceAgent`, `file -b`, `xcode-select --install`, `swift build`, `-c release`, `--show-bin-path`,
		`app="$HOME/Applications/ReimsCoherenceAgent.app"`, `executable="$app/Contents/MacOS/ReimsCoherenceAgent"`,
		`logs="$HOME/Library/Logs"`, `logpath="$logs/reims-coherence-agent.log"`,
		`mkdir -p "$support" "$agents" "$app/Contents/MacOS" "$logs"`,
		`install -m 755 "$agent" "$executable"`, `install -m 600 "$work/config.json" "$support/config.json"`,
		`install -m 644 "$work/Info.plist" "$app/Contents/Info.plist"`, `install -m 644 "$work/agent.plist" "$plist"`,
		`<key>CFBundleIdentifier</key><string>com.reims.coherence.agent</string>`,
		`<key>CFBundleName</key><string>Reims Coherence Agent</string>`,
		`<key>CFBundleDisplayName</key><string>Reims Coherence Agent</string>`,
		`<key>CFBundleExecutable</key><string>ReimsCoherenceAgent</string>`,
		`<key>CFBundlePackageType</key><string>APPL</string>`,
		`<key>CFBundleShortVersionString</key><string>` + AgentVersion + `</string>`,
		`<key>CFBundleVersion</key><string>21</string>`,
		`<key>LSMinimumSystemVersion</key><string>12.3</string>`,
		`<key>LSUIElement</key><true/>`,
		`<key>NSScreenCaptureUsageDescription</key><string>Reims Coherence Agent captures individual macOS application windows to display them on Windows.</string>`,
		`command -v codesign >/dev/null 2>&1`, `sign_app`, `signing.keychain-db`, `CN = Reims Coherence Local Signer`,
		`security list-keychains -d user -s "$@" "$keychain"`, `security add-trusted-cert -r trustRoot -p codeSign "$certfile"`,
		`codesign --force --deep --keychain "$keychain" --sign "$identity" "$app"`, `codesign --force --deep --sign - "$app"`,
		`program=$(xml_escape "$executable")`, `log=$(xml_escape "$logpath")`,
		`<key>ProgramArguments</key><array><string>$program</string></array>`,
		`<key>LimitLoadToSessionType</key><string>Aqua</string>`, `<key>KeepAlive</key><true/>`, `<key>RunAtLoad</key><true/>`,
		`<key>StandardOutPath</key><string>$log</string>`, `<key>StandardErrorPath</key><string>$log</string>`,
		`rm -f "$support/ReimsCoherenceAgent"`, `launchctl bootout "$service" >/dev/null 2>&1 || true`,
		`launchctl bootstrap "$domain" "$plist"`, `launchctl kickstart -k "$service"`,
		`Screen & System Audio Recording and Accessibility`, `"$app" "$logpath" "$service"`,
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
