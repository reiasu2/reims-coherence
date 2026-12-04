package agentembed

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

type InstallOptions struct {
	Host   string
	Port   int
	Token  string
	VMName string
}

// RenderInstallScript returns a POSIX sh installer for the macOS agent.
func RenderInstallScript(opts InstallOptions) string {
	if opts.Port < 1 || opts.Port > 65535 || opts.Token == "" {
		return "#!/bin/sh\nprintf '%s\\n' 'Reims Coherence requires a gateway port (1-65535) and token.' >&2\nexit 1\n"
	}
	if opts.Host == "" {
		opts.Host = "10.0.2.2"
	}
	host := strings.TrimSuffix(strings.TrimPrefix(opts.Host, "["), "]")
	download := url.URL{
		Scheme:   "http",
		Host:     net.JoinHostPort(host, strconv.Itoa(opts.Port)),
		Path:     "/agent/bundle",
		RawQuery: url.Values{"token": {opts.Token}}.Encode(),
	}
	config, _ := json.Marshal(struct {
		Host   string `json:"host"`
		Port   int    `json:"port"`
		Token  string `json:"token"`
		VMName string `json:"vmName"`
	}{host, opts.Port, opts.Token, opts.VMName})
	return fmt.Sprintf(installScript, "'"+strings.ReplaceAll(download.String(), "'", "'\"'\"'")+"'", config)
}

const installScript = `#!/bin/sh
set -eu
umask 077

support="$HOME/Library/Application Support/ReimsCoherence"
agents="$HOME/Library/LaunchAgents"
app="$HOME/Applications/ReimsCoherenceAgent.app"
executable="$app/Contents/MacOS/ReimsCoherenceAgent"
logs="$HOME/Library/Logs"
logpath="$logs/reims-coherence-agent.log"
label=com.reims.coherence.agent
plist="$agents/$label.plist"
domain="gui/$(id -u)"
service="$domain/$label"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM

curl --fail --silent --show-error --globoff --output "$work/bundle.tar.gz" %s
tar -xzf "$work/bundle.tar.gz" -C "$work"

agent="$work/prebuilt/ReimsCoherenceAgent"
arch=$(uname -m)
if [ ! -f "$agent" ] || ! file -b "$agent" | grep -q "Mach-O.*$arch"; then
    if ! xcrun --find swift >/dev/null 2>&1; then
        printf '%%s\n' 'Building Reims Coherence from source requires macOS 13.5 or later and Swift 5.9 or later. Install Xcode Command Line Tools with xcode-select --install, or use a plugin build with the CI-prebuilt macOS agent.' >&2
        exit 1
    fi
    swift build --package-path "$work/macosagent" -c release
    bin=$(swift build --package-path "$work/macosagent" -c release --show-bin-path)
    agent="$bin/ReimsCoherenceAgent"
fi

cat > "$work/config.json" <<'REIMS_CONFIG'
%s
REIMS_CONFIG

cat > "$work/Info.plist" <<'REIMS_INFO'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
    <key>CFBundleIdentifier</key><string>com.reims.coherence.agent</string>
    <key>CFBundleName</key><string>Reims Coherence Agent</string>
    <key>CFBundleDisplayName</key><string>Reims Coherence Agent</string>
    <key>CFBundleExecutable</key><string>ReimsCoherenceAgent</string>
    <key>CFBundlePackageType</key><string>APPL</string>
    <key>CFBundleShortVersionString</key><string>0.1.7</string>
    <key>CFBundleVersion</key><string>8</string>
    <key>LSMinimumSystemVersion</key><string>12.3</string>
    <key>LSUIElement</key><true/>
    <key>NSScreenCaptureUsageDescription</key><string>Reims Coherence Agent captures individual macOS application windows to display them on Windows.</string>
</dict></plist>
REIMS_INFO

xml_escape() {
    printf '%%s' "$1" | sed -e 's/\&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'
}
program=$(xml_escape "$executable")
log=$(xml_escape "$logpath")
cat > "$work/agent.plist" <<REIMS_PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
    <key>Label</key><string>$label</string>
    <key>ProgramArguments</key><array><string>$program</string></array>
    <key>LimitLoadToSessionType</key><string>Aqua</string>
    <key>KeepAlive</key><true/>
    <key>RunAtLoad</key><true/>
    <key>StandardOutPath</key><string>$log</string>
    <key>StandardErrorPath</key><string>$log</string>
</dict></plist>
REIMS_PLIST

mkdir -p "$support" "$agents" "$app/Contents/MacOS" "$logs"
launchctl bootout "$service" >/dev/null 2>&1 || true
install -m 755 "$agent" "$executable"
install -m 644 "$work/Info.plist" "$app/Contents/Info.plist"
if command -v codesign >/dev/null 2>&1; then
    codesign --force --deep --sign - "$app"
fi
rm -f "$support/ReimsCoherenceAgent"
install -m 600 "$work/config.json" "$support/config.json"
install -m 644 "$work/agent.plist" "$plist"
launchctl bootstrap "$domain" "$plist"
launchctl kickstart -k "$service"
printf 'Installed Reims Coherence Agent at %%s (log: %%s). On first use, enable Screen & System Audio Recording and Accessibility for Reims Coherence Agent in System Settings → Privacy & Security, then run: launchctl kickstart -k %%s\n' "$app" "$logpath" "$service"
`
