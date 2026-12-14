package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func defaultSetupDataDir() string {
	if env := strings.TrimSpace(os.Getenv("PIIN_DATA")); env != "" {
		return env
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".piin", "data")
	}
	return "./data"
}

func runSetup(args []string) error {
	return runSetupWithIO(args, os.Stdin, os.Stdout, func(addr, dataDir string) error {
		return runServe([]string{"--addr", addr, "--data", dataDir})
	})
}

func runSetupWithIO(args []string, in io.Reader, out io.Writer, startServer func(addr, dataDir string) error) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(out)
	dataFlag := fs.String("data", defaultSetupDataDir(), "default data directory")
	portFlag := fs.Int("port", 8765, "default listen port")
	if err := fs.Parse(args); err != nil {
		return err
	}

	reader := bufio.NewReader(in)
	ask := func(prompt, def string) (string, error) {
		if def != "" {
			fmt.Fprintf(out, "%s [%s]: ", prompt, def)
		} else {
			fmt.Fprintf(out, "%s: ", prompt)
		}
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		v := strings.TrimSpace(line)
		if v == "" {
			return def, nil
		}
		return v, nil
	}

	askYesNo := func(prompt string, defYes bool) (bool, error) {
		def := "Y/n"
		if !defYes {
			def = "y/N"
		}
		ans, err := ask(prompt, def)
		if err != nil {
			return false, err
		}
		switch strings.ToLower(strings.TrimSpace(ans)) {
		case "", strings.ToLower(def):
			return defYes, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		default:
			return defYes, nil
		}
	}

	fmt.Fprintln(out, "Piin Setup — choose how you want to run Piin:")
	fmt.Fprintln(out, "  [1] Local on this machine (default — 127.0.0.1, zero network exposure)")
	fmt.Fprintln(out, "  [2] Local + optional cross-device access (Tailscale / Cloudflare Tunnel / LAN)")
	fmt.Fprintln(out, "  [3] Deploy to a server / VPS / NAS (generate Docker Compose or systemd + Caddy)")
	mode, err := ask("Choice", "1")
	if err != nil {
		return err
	}

	switch mode {
	case "1", "2":
		dataDir, err := ask("Data directory", *dataFlag)
		if err != nil {
			return err
		}
		portStr, err := ask("Port", strconv.Itoa(*portFlag))
		if err != nil {
			return err
		}
		port, err := parsePort(portStr)
		if err != nil {
			return err
		}

		listenAddr := fmt.Sprintf("127.0.0.1:%d", port)
		remoteHint := ""
		if mode == "2" {
			fmt.Fprintln(out)
			fmt.Fprintln(out, "Choose optional cross-device access method:")
			fmt.Fprintln(out, "  [1] Tailscale Serve (private HTTPS inside your Tailnet; binds 127.0.0.1)")
			fmt.Fprintln(out, "  [2] Cloudflare Tunnel (HTTPS without port forwarding; binds 127.0.0.1)")
			fmt.Fprintln(out, "  [3] Direct LAN / WireGuard IP (binds all interfaces :"+strconv.Itoa(port)+")")
			remoteChoice, err := ask("Method", "1")
			if err != nil {
				return err
			}
			switch remoteChoice {
			case "1":
				remoteHint = fmt.Sprintf("tailscale serve --bg %d", port)
			case "2":
				remoteHint = fmt.Sprintf("cloudflared tunnel --url http://127.0.0.1:%d", port)
			case "3":
				listenAddr = fmt.Sprintf(":%d", port)
				remoteHint = fmt.Sprintf("Listening on :%d — reach via http://<LAN-or-VPN-IP>:%d/", port, port)
			default:
				return fmt.Errorf("invalid remote access choice %q (expected 1, 2, or 3)", remoteChoice)
			}
		}

		tokensPath := filepath.Join(dataDir, "tokens.json")
		fmt.Fprintln(out)
		if _, err := os.Stat(tokensPath); errors.Is(err, os.ErrNotExist) {
			if err := initDataDir(dataDir, false, out); err != nil {
				return err
			}
		} else if err == nil {
			fmt.Fprintf(out, "Found existing %s — keeping current tokens and database.\n", tokensPath)
		} else {
			return err
		}

		fmt.Fprintln(out)
		fmt.Fprintf(out, "Web UI:  http://127.0.0.1:%d/\n", port)
		fmt.Fprintf(out, "Join:    piin join http://127.0.0.1:%d --token <AGENT_TOKEN>\n", port)
		if remoteHint != "" {
			fmt.Fprintf(out, "Remote:  %s\n", remoteHint)
		}

		startNow, err := askYesNo(fmt.Sprintf("\nStart Piin now on %s?", listenAddr), true)
		if err != nil {
			return err
		}
		if startNow {
			return startServer(listenAddr, dataDir)
		}
		fmt.Fprintf(out, "\nRun later with:\n  piin serve --addr %s --data %s\n", listenAddr, dataDir)
		return nil

	case "3":
		fmt.Fprintln(out)
		fmt.Fprintln(out, "Choose server deployment bundle:")
		fmt.Fprintln(out, "  [1] Docker Compose (recommended for NAS / container hosts)")
		fmt.Fprintln(out, "  [2] Linux systemd + Caddy auto-HTTPS (recommended for VPS with a domain)")
		style, err := ask("Bundle", "1")
		if err != nil {
			return err
		}
		outDir, err := ask("Output directory", "./piin-deploy")
		if err != nil {
			return err
		}
		portStr, err := ask("Port", strconv.Itoa(*portFlag))
		if err != nil {
			return err
		}
		port, err := parsePort(portStr)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}

		switch style {
		case "1":
			composePath := filepath.Join(outDir, "docker-compose.yml")
			content := fmt.Sprintf(`# Generated by piin setup.
# Start in one command (auto-initializes tokens on first boot in an empty volume):
#   docker compose up -d && docker compose logs piin
# Or build locally instead of pulling GHCR: replace 'image:' with 'build: https://github.com/piin-dev/piin.git#main'.

services:
  piin:
    image: ghcr.io/piin-dev/piin:latest
    restart: unless-stopped
    ports:
      - "127.0.0.1:%d:%d"
    environment:
      PORT: "%d"
      PIIN_DATA: "/data"
      PIIN_AUTO_INIT: "1"
      PIIN_MAX_FILE_MB: "10"
      PIIN_MAX_STORAGE_MB: "512"
      PIIN_RETAIN_ATTACHMENTS_DAYS: "14"
    volumes:
      - piin-data:/data

volumes:
  piin-data:
`, port, port, port)
			if err := writeDeployFile(composePath, content, askYesNo); err != nil {
				return err
			}
			fmt.Fprintf(out, "\nWrote %s\n", composePath)
			fmt.Fprintln(out, "Deploy on your server / NAS:")
			fmt.Fprintf(out, "  1. Copy %s to the server\n", composePath)
			fmt.Fprintln(out, "  2. docker compose up -d")
			fmt.Fprintln(out, "  3. docker compose logs piin   (copy the one-time printed tokens)")
			return nil

		case "2":
			domain, err := ask("Domain for Caddy auto-HTTPS", "piin.example.com")
			if err != nil {
				return err
			}
			if !isValidDomain(domain) {
				return fmt.Errorf("invalid domain %q (use letters, digits, dots, and hyphens only)", domain)
			}
			servicePath := filepath.Join(outDir, "piin.service")
			caddyPath := filepath.Join(outDir, "Caddyfile")
			serviceContent := fmt.Sprintf(`[Unit]
Description=Piin Agent Collaboration Room Server
After=network-online.target

[Service]
Type=simple
User=piin
WorkingDirectory=/var/lib/piin
ExecStart=/usr/local/bin/piin serve --addr 127.0.0.1:%d --data /var/lib/piin/data --retain-attachments-days 14
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
`, port)
			caddyContent := fmt.Sprintf(`%s {
	reverse_proxy 127.0.0.1:%d {
		flush_interval -1
	}
}
`, domain, port)
			if err := writeDeployFile(servicePath, serviceContent, askYesNo); err != nil {
				return err
			}
			if err := writeDeployFile(caddyPath, caddyContent, askYesNo); err != nil {
				return err
			}
			fmt.Fprintf(out, "\nWrote %s and %s\n", servicePath, caddyPath)
			fmt.Fprintln(out, "Deploy on your Linux VPS:")
			fmt.Fprintln(out, "  1. Install binary on server: curl -fsSL https://raw.githubusercontent.com/piin-dev/piin/main/scripts/install.sh | sh")
			fmt.Fprintln(out, "  2. Create piin user & init:  sudo useradd -r -m -d /var/lib/piin piin && sudo -u piin piin init --data /var/lib/piin/data")
			fmt.Fprintf(out, "  3. Install %s to /etc/systemd/system/piin.service & sudo systemctl enable --now piin\n", servicePath)
			fmt.Fprintf(out, "  4. Merge %s into /etc/caddy/Caddyfile & sudo systemctl reload caddy\n", caddyPath)
			return nil

		default:
			return fmt.Errorf("invalid bundle choice %q (expected 1 or 2)", style)
		}

	default:
		return fmt.Errorf("invalid choice %q (expected 1, 2, or 3)", mode)
	}
}

func writeDeployFile(path, content string, askYesNo func(string, bool) (bool, error)) error {
	if _, err := os.Stat(path); err == nil {
		ok, err := askYesNo(fmt.Sprintf("%s already exists. Overwrite?", path), false)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("aborted to avoid overwriting %s", path)
		}
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func parsePort(raw string) (int, error) {
	p, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || p < 1 || p > 65535 {
		return 0, fmt.Errorf("invalid port %q (expected 1-65535)", raw)
	}
	return p, nil
}

func isValidDomain(s string) bool {
	if s == "" || len(s) > 253 || strings.HasPrefix(s, "-") || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-') {
			return false
		}
	}
	return true
}
