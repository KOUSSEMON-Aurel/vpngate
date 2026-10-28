#!/usr/bin/env python3
"""
scan_opencode_docker.py:
Scans VPNGate servers in isolated Docker containers to determine which relays
have usable OpenCode free AI quotas without affecting the host machine's network.

Saves results to ~/.vpngate/cache/opencode.v2.json so that 'vpngate tui'
displays real-time status and allows sorting with 's'.
"""

import argparse
import base64
import json
import os
import subprocess
import sys
import tempfile
import time

CACHE_PATH = os.path.expanduser("~/.vpngate/cache/opencode.v2.json")

def load_cache():
    if os.path.exists(CACHE_PATH):
        try:
            with open(CACHE_PATH, "r") as f:
                return json.load(f)
        except Exception:
            pass
    return {}

def save_cache(cache):
    os.makedirs(os.path.dirname(CACHE_PATH), exist_ok=True)
    with open(CACHE_PATH, "w") as f:
        json.dump(cache, f, indent=2)

def test_node_in_docker(server, timeout=25):
    host = server.get("HostName", "")
    ip = server.get("IPAddr", "")
    country = server.get("CountryShort", "")
    cfg_b64 = server.get("OpenVpnConfigData", "")

    if not cfg_b64:
        return {"status": "error", "detail": "no openvpn config"}

    try:
        cfg = base64.b64decode(cfg_b64).decode("utf-8", errors="ignore")
    except Exception as e:
        return {"status": "error", "detail": f"decode error: {e}"}

    with tempfile.NamedTemporaryFile(mode="w", suffix=".ovpn", delete=False) as f:
        f.write(cfg)
        cfg_file = f.name

    try:
        cmd = [
            "docker", "run", "--rm",
            "--cap-add=NET_ADMIN",
            "--device", "/dev/net/tun",
            "--dns", "8.8.8.8",
            "-v", f"{cfg_file}:/etc/openvpn/client.ovpn:ro",
            "vpngate-tester",
            "sh", "-c",
            """
            openvpn --config /etc/openvpn/client.ovpn --verb 3 --data-ciphers AES-128-CBC > /tmp/vpn.log 2>&1 &
            for i in $(seq 1 10); do
                if grep -q "Initialization Sequence Completed" /tmp/vpn.log 2>/dev/null; then
                    break
                fi
                sleep 1
            done
            if ! grep -q "Initialization Sequence Completed" /tmp/vpn.log 2>/dev/null; then
                echo "FAIL_TUNNEL"
                exit 1
            fi

            EXIT_IP=$(curl -s --max-time 5 https://api4.ipify.org)
            echo "EXIT_IP:$EXIT_IP"

            RESP=$(curl -s --max-time 10 -w "\\nSTATUS:%{http_code}" -X POST "https://opencode.ai/inference/openai/v1/chat/completions" \
              -H "Content-Type: application/json" \
              -H "User-Agent: opencode/1.19.4" \
              -d '{"model":"big-pickle","messages":[{"role":"user","content":"ping"}],"max_tokens":1}')
            echo "$RESP"
            """
        ]
        res = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
        out = res.stdout.strip()
        lines = out.splitlines()

        if "FAIL_TUNNEL" in out or not any(l.startswith("EXIT_IP:") for l in lines):
            return {"status": "error", "detail": "tunnel failed to establish"}

        exit_ip = ""
        status_code = ""
        body = ""
        for line in lines:
            if line.startswith("EXIT_IP:"):
                exit_ip = line.split(":", 1)[1].strip()
            elif line.startswith("STATUS:"):
                status_code = line.split(":", 1)[1].strip()
            else:
                body = line

        if status_code == "200":
            return {"status": "usable", "detail": f"free AI usable (exit: {exit_ip})", "exit_ip": exit_ip}
        elif status_code == "429" or "FreeUsageLimitError" in body:
            return {"status": "limited", "detail": f"quota reached 429 (exit: {exit_ip})", "exit_ip": exit_ip}
        elif status_code == "403":
            return {"status": "blocked", "detail": f"Cloudflare 403 (exit: {exit_ip})", "exit_ip": exit_ip}
        else:
            return {"status": "error", "detail": f"HTTP {status_code}: {body[:80]}", "exit_ip": exit_ip}

    except subprocess.TimeoutExpired:
        return {"status": "error", "detail": "test timeout"}
    finally:
        if os.path.exists(cfg_file):
            os.remove(cfg_file)

def main():
    parser = argparse.ArgumentParser(description="Scan VPNGate nodes for OpenCode free quota via Docker")
    parser.add_argument("--limit", type=int, default=20, help="Max nodes to test")
    parser.add_argument("--country", type=str, default="", help="Filter by country code (e.g. JP, KR, US)")
    parser.add_argument("--all", action="store_true", help="Test all available nodes")
    args = parser.parse_args()

    print("[*] Fetching server list from vpngate...")
    cmd = ["vpngate", "list", "-o", "json", "--tui=false"]
    if args.country:
        cmd.extend(["--country", args.country])

    try:
        raw = subprocess.check_output(cmd)
        servers = json.loads(raw)
    except Exception as e:
        print(f"[-] Error fetching servers: {e}")
        sys.exit(1)

    print(f"[*] Found {len(servers)} servers")
    if not args.all and args.limit:
        servers = servers[:args.limit]

    cache = load_cache()
    usable_found = 0

    print(f"[*] Starting isolated Docker testing on {len(servers)} servers...")
    print("-" * 65)

    for idx, s in enumerate(servers, 1):
        host = s.get("HostName", "")
        ip = s.get("IPAddr", "")
        country = s.get("CountryShort", "")
        ping = s.get("Ping", "-")

        print(f"[{idx}/{len(servers)}] {host} ({ip} {country} ping:{ping}ms)... ", end="", flush=True)
        start = time.time()
        result = test_node_in_docker(s)
        elapsed = round(time.time() - start, 1)

        status = result.get("status", "error")
        detail = result.get("detail", "")

        cache[host] = {
            "status": status,
            "detail": detail,
            "latency_ms": int(elapsed * 1000),
            "checked_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
        }
        save_cache(cache)

        if status == "usable":
            usable_found += 1
            print(f"\033[32m✔ USABLE\033[0m ({elapsed}s) -> {detail}")
        elif status == "limited":
            print(f"\033[33m✕ 429 LIMITED\033[0m ({elapsed}s)")
        else:
            print(f"\033[90m? {detail}\033[0m ({elapsed}s)")

    print("-" * 65)
    print(f"[*] Done! Found {usable_found} usable nodes for OpenCode.")
    print(f"[*] Results saved to {CACHE_PATH}")
    print("[*] Launch 'vpngate tui' and press 's' to sort usable nodes to the top!")

if __name__ == "__main__":
    main()
