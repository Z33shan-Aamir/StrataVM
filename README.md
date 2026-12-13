![Project Screenshot](assets/logo.png)

# StrataVM — Hardware-Isolated Firecracker MicroVM AI Sandbox

**StrataVM** is a hardware-isolated, polyglot code-execution engine and IDE Studio purpose-built for **AI coding agents**, untrusted code evaluation, and ephemeral web-service hosting.

Unlike container-based sandboxes (`Docker`, `chroot`, or user-space namespaces) that share the host OS kernel, **StrataVM boots a dedicated Linux kernel inside an AWS Firecracker KVM microVM in ~150–300 ms**, pairs it with `<1 ms` copy-on-write (`btrfs` reflink) filesystem cloning, and exposes a **Go Fiber v2** REST/WebSocket control plane alongside a **SvelteKit 5 + Google Gemini** interactive Studio.

---

## Table of Contents

1. [Why StrataVM?](#why-stratavm)
2. [Key Features](#key-features)
3. [System Architecture](#system-architecture)
4. [Complete Project Structure](#complete-project-structure)
5. [Security & Isolation Model](#security--isolation-model)
6. [Prerequisites](#prerequisites)
7. [Quickstart Guide](#quickstart-guide)
8. [CLI Usage (`./strata`)](#cli-usage-strata)
9. [REST, WebSocket & Preview Proxy API](#rest-websocket--preview-proxy-api)
10. [Environment Variables](#environment-variables)
11. [Live Demo & Adversarial Playbook](#live-demo--adversarial-playbook)
12. [Testing & Verification](#testing--verification)

---

## Why StrataVM?

When an LLM or autonomous coding agent writes and runs arbitrary code—compiling C++, installing packages, spinning up HTTP servers, or probing the network—running that code on the host or inside a standard container exposes the shared host Linux kernel to container-escape vulnerabilities, fork bombs, lateral network scans, and destructive filesystem writes.

| Capability                           | Standard Containers (`Docker`) | **StrataVM (`Firecracker + KVM`)**                              |
| :----------------------------------- | :----------------------------- | :-------------------------------------------------------------- |
| **Kernel Isolation**                 | Shared host Linux kernel       | **Dedicated guest Linux kernel per sandbox**                    |
| **Cold Boot Time**                   | ~200–500 ms                    | **~150–300 ms** (`15 ms` health-poll interval)                  |
| **Filesystem Cloning**               | OverlayFS layers               | **`<1 ms` `cp --reflink=auto` CoW ext4 clones**                 |
| **Peer-to-Peer VM Traffic**          | Allowed on default bridge      | **Blocked at L2 (`netlink.LinkSetIsolated`) + L3 (`iptables`)** |
| **Host Localhost / Port Protection** | Manual firewalling required    | **Blocked via `STRATA_INPUT` `iptables` DROP rules**            |
| **Network Mode**                     | Static at container creation   | **Live per-VM toggle between NAT Internet & Air-Gap**           |

---

## Key Features

- **Hardware-Virtualized Firecracker MicroVMs:** Every sandbox runs its own guest kernel (`vmlinux`) and isolated `ext4` root filesystem over `/dev/kvm`.
- **6 Built-In Polyglot Runtimes:** Compile and execute **Python 3.12**, **Node.js**, **C++20 (`g++ -O2`)**, **C (`gcc -O2`)**, **Go**, **Bash**, and **POSIX `sh`** out of the box inside `/workspace`.
- **Stateful & Ephemeral Execution Modes:**
  - **Stateful Sandboxes:** Boot once, iterate across dozens of REPL runs or AI tool calls, persist files in `/workspace`, and auto-reap after an idle TTL.
  - **One-Shot Ephemeral (`POST /api/run` / `./strata sandbox run`):** Boot a fresh microVM, execute a single untrusted snippet, return `stdout`/`stderr`/timing, and shred the VM + rootfs clone immediately.
- **Background Web Server Hosting & Live Reverse Proxy:** Start persistent HTTP servers (`Node.js`, `Python`, `Go`) inside any microVM and interact with them directly in the browser through Go Fiber's zero-config reverse proxy (`/preview/:id/:port/*`) or inline Studio `<iframe>`.
- **Autonomous Google Gemini Coding Agent:** Built-in `@google/genai` SSE streaming agent equipped with `execute_code`, `execute_shell`, and `start_web_server` tools—capable of writing, benchmarking, self-debugging, charting SVGs, and deploying live apps inside a microVM.
- **`strata code` Safe Agent TUI:** A Bubble Tea terminal UI (Claude Code / OpenCode style) that runs an autonomous agent **entirely inside a disposable microVM**, streams a colour-coded tool trace, diffs the workspace against your project, and auto-exports only when the run verifies clean. Transcripts are written to `<project>/.strata/sessions/` on the host, outside the VM.
- **Real-Time WebSocket Engine Telemetry:** Live `/ws/events` event bus broadcasts VM cold-boot milestones, code execution latencies, background service launches, and live firewall toggles straight to the UI.
- **Workspace File Browser, SVG Renderer & Downloads:** Inspect `/workspace` artifacts generated inside the guest, preview `.svg` / `.png` / `.jpg` charts safely in-browser, or download files with 1 click.
- **Google Stitch IDE Workbench:** UI designed in Google Stitch ([StrataVM Studio Design](https://stitch.google.com/projects/1186973661937640362)) and ported to SvelteKit 5 + Tailwind CSS v4.

---

## System Architecture

```mermaid
flowchart TB
    subgraph Browser["SvelteKit 5 Studio (:5173)"]
        UI["Stitch IDE Workbench — REPL · Live Preview · SVG Viewer"]
        AgentAPI["/api/agent (SSE) — Google Gemini (@google/genai)"]
        ProxyAPI["/strata-api/[...path] — Same-Origin Proxy"]
    end

    subgraph Host["Linux Host — StrataVM Daemon (sudo ./strata serve :8090)"]
        Fiber["Go Fiber v2 Server (api/server.go) — REST · /ws/events · /preview/:id/:port/*"]
        Mgr["Sandbox Manager (sandbox/manager.go) — Lifecycle · TTL Reaper · Crash Recovery"]
        Net["Network & Firewall (network/network.go) — br-strata · L2 TAP Isolation · iptables"]
        Pool["IP Pool & State Tracker — helpers/allocator.go · vmtracking/vmtracking.go"]
    end

    subgraph KVM["Firecracker MicroVM (/dev/kvm)"]
        Kernel["Dedicated Guest Linux Kernel (vmlinux) — ip=172.16.x.y/16"]
        GA["In-Guest HTTP Agent (cmd/guest-agent :8080) — /health · /exec · /files · /services"]
        WS["/workspace (CoW ext4 Clone) — Python 3.12 · Node.js · C/C++20 · Go · Bash"]
    end

    UI <-->|"HTTP + SSE"| AgentAPI
    UI <-->|"REST + File Download"| ProxyAPI
    UI <-->|"WebSocket (/ws/events)"| Fiber
    AgentAPI -->|"Tool Calls"| Fiber
    ProxyAPI -->|"Same-Origin Forward"| Fiber

    Fiber --> Mgr
    Mgr --> Net
    Mgr --> Pool
    Mgr -->|"firecracker-go-sdk"| Kernel
    Fiber -->|"HTTP Reverse Proxy (:port)"| WS
    Mgr -->|"HTTP (:8080 over TAP)"| GA
    GA --> WS
```

### Request Lifecycle (How Code Executes)

1. **Provisioning (`sandbox.Manager.Create`):**
   - Allocates a short 8-char hex ID (`sb-a1b2c3d4`), a Linux TAP device (`tap-a1b2c3d4`, within Linux's 15-char `IFNAMSIZ` kernel limit), a deterministic MAC (`06:00:AC:10:XX:YY`), and an IP from `172.16.0.1/16`.
   - Clones `data/base-rootfs.ext4` to `data/sandboxes/sb-a1b2c3d4.ext4` via `cp --reflink=auto` (`<1 ms` zero-copy CoW on `btrfs`/`xfs`).
   - Attaches the TAP interface to `br-strata` with **L2 port isolation** enabled, configures `iptables` NAT/air-gap rules, and boots Firecracker with `init=/sbin/init`.
   - Polls `http://172.16.x.y:8080/health` every `15 ms` until the in-guest agent responds.
2. **Code Execution (`POST /api/sandboxes/:id/exec`):**
   - Forwards `{ language, code, timeout_ms }` over the private TAP link to the guest agent (`:8080/exec`).
   - Compiled languages (`cpp`, `c`, `go`) compile inside an ephemeral `/workspace/.run-*` directory and execute natively; interpreted languages (`python`, `node`, `bash`, `sh`) execute directly in `/workspace`.
   - Commands run in their own Linux process group (`Setpgid: true`) with `1 MiB` output caps; on timeout, `-pgid` is killed cleanly with `SIGKILL` so no orphan child processes survive.

---

## Complete Project Structure

```text
StrataVM/
├── main.go                          # Entrypoint: loads .env and invokes Cobra CLI
├── go.mod / go.sum                  # Go module dependencies (Fiber v2, Firecracker SDK, Netlink, Cobra)
│
├── api/                             # Host HTTP, WebSocket & Reverse-Proxy Layer (Go Fiber v2)
│   ├── server.go                    # REST routes, /ws/events stream, /preview/:id/:port/* reverse proxy
│   └── server_test.go               # Full unit & integration test suite for all HTTP/proxy endpoints
│
├── sandbox/                         # Core MicroVM Orchestrator
│   ├── manager.go                   # VM lifecycle, CoW rootfs cloning, TTL reaper, crash recovery, EventBus
│   └── manager_test.go              # Concurrency, lifecycle, and mock guest-agent orchestrator tests
│
├── vm/                              # Firecracker VMM Wrapper
│   ├── vm.go                        # firecracker-go-sdk config, kernel boot args, vCPU validation, graceful Stop
│   └── vm_test.go                   # Boot argument, binary discovery, and config validation tests
│
├── network/                         # Linux Bridge, TAP & iptables Firewall Engine
│   ├── network.go                   # br-strata creation, L2 isolated TAPs, NAT masquerade, live air-gap rules
│   └── network_test.go              # Network configuration and validation tests
│
├── vmtracking/                      # Crash-Safe Persistent VM State Store
│   ├── vmtracking.go                # Atomic temp-file JSON persistence guarded by syscall.Flock (.lock)
│   └── vmtracking_test.go           # Concurrent read/write & atomic persistence tests
│
├── helpers/                         # Thread-Safe Subnet IP Allocator
│   ├── allocator.go                 # IPv4 CIDR pool (Allocate, Release, MarkUsed, gateway/broadcast skip)
│   └── allocator_test.go            # Pool exhaustion, release, and CIDR normalization tests
│
├── cmd/guest-agent/                 # Static Go Daemon Running Inside Every MicroVM (:8080)
│   ├── main.go                      # /health, polyglot /exec, jailed /files CRUD, background /services manager
│   └── main_test.go                 # Polyglot execution, path-traversal jail, timeout & service tests
│
├── cli/                             # `./strata` Command-Line Interface (Cobra)
│   ├── cli.go                       # Root command & flag definitions
│   ├── serve.go                     # `strata serve`: starts the privileged Go Fiber daemon
│   ├── vm.go                        # `strata sandbox create|list|exec|run|kill` HTTP client commands
│   ├── tenant.go                    # `strata tenant list`: logical tenant resource aggregation
│   ├── code.go                      # `strata code`: project packing, secret stripping, diff & export
│   ├── code_run.go                  # Harness runner + plain (non-TTY) streaming renderer
│   ├── code_tui.go                  # Bubble Tea TUI: header, chat pane, tool trace, export prompt
│   ├── harness.go                   # Session lifecycle: provision → import → agent loop → diff → export
│   ├── session.go                   # Host-side `.strata/sessions/*.jsonl` transcript writer
│   └── code_test.go / code_tui_test.go  # Packing, diff, export gate and TUI layout tests
│
├── scripts/                         # Host & Guest RootFS Provisioning Scripts
│   ├── setup_firecracker.sh         # Downloads Firecracker v1.4.1 into ./bin/firecracker
│   └── image_management/
│       ├── Dockerfile.sandbox       # Alpine polyglot image (Python 3.12, Node.js, g++, gcc, Go, Bash, curl)
│       ├── build_ai_rootfs.sh       # Compiles cmd/guest-agent & builds 1.5 GiB ext4 data/base-rootfs.ext4
│       └── build_vm_rootfs.sh       # Legacy minimal Alpine ext4 builder
│
├── assets/
│   └── kernel/vmlinux               # Uncompressed Linux guest kernel with CONFIG_IP_PNP enabled
│
├── data/                            # Runtime Data Directory (gitignored)
│   ├── base-rootfs.ext4             # Master read-only polyglot rootfs image
│   ├── vms.json                     # Atomic active-VM registry for crash recovery
│   └── sandboxes/                   # Per-VM CoW rootfs clones & Firecracker UNIX sockets
│
└── web/                             # StrataVM Studio (SvelteKit 2 + Svelte 5 + Tailwind CSS v4)
    ├── .env.example                 # Frontend & Gemini configuration template
    ├── package.json                 # Web dependencies (@google/genai, Svelte 5, Tailwind v4)
    └── src/
        ├── app.html                 # Fonts (Space Grotesk, Geist, Geist Mono) & dark root shell
        ├── app.css                  # Stitch IDE olive-slate/lime theme tokens & typography utilities
        ├── lib/strata.ts            # Typed StrataVM REST, download, preview, and WebSocket client
        └── routes/
            ├── +layout.svelte       # Root Studio layout
            ├── +page.svelte         # Main IDE Workbench (Telemetry, Rail, Split REPL, Gemini Agent)
            ├── api/agent/+server.ts # SSE-streaming Gemini coding agent with sandbox tool-calling loop
            └── strata-api/[...path]/+server.ts # Same-origin proxy to Go Fiber daemon (:8090)
```

---

## Security & Isolation Model

StrataVM enforces defense-in-depth across five layers:

1. **Hardware KVM Boundary:** Guest code executes inside a separate virtualized CPU/memory address space managed by `/dev/kvm` and Firecracker `v1.4.1`.
2. **Ephemeral Copy-on-Write Storage:** Even if guest code runs `rm -rf /*`, only its private `data/sandboxes/sb-xxxxxxxx.ext4` clone is affected; `data/base-rootfs.ext4` and the host filesystem are untouched.
3. **L2 + L3 Network Isolation:**
   - **VM-to-VM Isolation:** Every TAP port on `br-strata` has kernel bridge port isolation (`IFLA_BRPORT_ISOLATED`) enabled, plus an `iptables` `STRATA_FORWARD` drop rule blocking `br-strata -> br-strata` lateral traffic.
   - **VM-to-Host Protection:** `STRATA_INPUT` drops all new TCP/UDP connections originating from `br-strata` toward the host gateway (`172.16.0.1`), preventing guest code from reaching the host's `:8090` API, `:5173` UI, or `:22` SSH daemon.
   - **Live Per-VM Air-Gap Toggle:** Outbound internet via NAT `MASQUERADE` can be enabled or revoked instantaneously on a running VM (`PATCH /api/sandboxes/:id/internet`).
4. **Reverse-Proxy Guardrails:** The host preview proxy (`/preview/:id/:port/*`) explicitly blocks port `8080` so external callers can never talk directly to the internal `guest-agent` control port.
5. **In-Guest Process & Path Guards:**
   - `/sbin/init` drops `RLIMIT_NPROC` (`ulimit -u 512`) before starting `guest-agent` to contain fork bombs inside the VM.
   - `/files` endpoints canonicalize and jail all paths inside `/workspace`, rejecting `..` path traversal (`403 Forbidden`).

---

## Prerequisites

- **OS:** Linux (`x86_64` or `aarch64`) with **KVM** enabled (`/dev/kvm` present)
- **Privileges:** `sudo` (required by `strata serve` and `build_ai_rootfs.sh` for `/dev/kvm`, `netlink` bridge/TAP devices, loop mounts, and `iptables`)
- **Toolchains:**
  - **Go** `1.22+`
  - **Node.js** `20+` and `npm`
  - **Docker** (used once during `build_ai_rootfs.sh` to assemble the Alpine polyglot filesystem)
  - Standard Linux utilities: `iptables`, `e2fsprogs` (`mkfs.ext4`), `iproute2`
- **Tip:** Keep `data/` on a **`btrfs`** or **`xfs`** partition (default on `/home` in many modern distros) so `cp --reflink=auto` performs instant, zero-disk-overhead rootfs clones.

---

## Quickstart Guide

### 1. Install the Firecracker Binary

Download the pinned Firecracker `v1.4.1` binary into `./bin/firecracker`:

```bash
./scripts/setup_firecracker.sh
```

### 2. Build the Polyglot RootFS & Strata CLI

Compile the static in-guest agent (`cmd/guest-agent`), build the polyglot `data/base-rootfs.ext4` image (`Python 3.12`, `Node.js`, `C/C++20`, `Go`, `Bash`, `curl`), and compile the `./strata` binary:

```bash
sudo ./scripts/image_management/build_ai_rootfs.sh
go build -o strata .
```

### 3. Start the StrataVM Go Fiber Daemon

Run the host control plane on port `8090` (requires `sudo` for `/dev/kvm`, `br-strata`, and `iptables`):

```bash
sudo ./strata serve --port 8090
```

### 4. Launch StrataVM Studio (SvelteKit + Gemini UI)

In a second terminal, configure `web/.env` and start the frontend workbench:

```bash
cp web/.env.example web/.env
# Add your GEMINI_API_KEY to web/.env (from https://aistudio.google.com/apikey)

npm --prefix web install
npm --prefix web run dev
```

Open **`http://localhost:5173`** in your browser!

---

## CLI Usage (`./strata`)

StrataVM ships with a full non-root CLI client that talks to the running `strata serve` daemon:

```bash
# 1. Boot a stateful microVM (1 vCPU, 512 MiB RAM, 10-min TTL)
./strata sandbox create --tenant demo-user --cpus 1 --mem 512

# 2. Boot an air-gapped microVM (zero outbound internet access)
./strata sandbox create --tenant secure-job --no-internet

# 3. List active sandboxes
./strata sandbox list

# 4. Execute code inside a running sandbox (Python, C++20, Go, Node, Bash)
./strata sandbox exec sb-a1b2c3d4 -l python -c "import platform; print(platform.release())"
./strata sandbox exec sb-a1b2c3d4 -l cpp -c '#include <iostream>
int main() { std::cout << "Hello from C++20 inside KVM!\n"; }'
./strata sandbox exec sb-a1b2c3d4 -l go -c 'package main
import "fmt"
func main() { fmt.Println("Hello from Go inside KVM!") }'

# 5. Ephemeral one-shot run (boots fresh VM -> runs code -> destroys VM automatically)
./strata sandbox run -l node -c "console.log('Node', process.version, 'on', process.arch)"

# 6. Inspect logical tenants and active VM counts
./strata tenant list

# 7. Destroy one or all sandboxes
./strata sandbox kill sb-a1b2c3d4
./strata sandbox kill --all
```

### `./strata code` — the safe agent TUI

`strata code` is a full interactive agent, in the spirit of Claude Code or OpenCode, except the
model's tools run **inside a disposable Firecracker microVM** instead of on your laptop.

```bash
# Open the TUI and type tasks; every run is diffed and exported when it verifies clean
./strata code --dir ~/Projects/my-app

# Start with a task immediately
./strata code --dir ~/Projects/my-app "Fix the failing pytest suite and verify it passes"

# Air-gapped run: the agent cannot reach the internet at all
./strata code --dir ~/Projects/my-app --no-internet "Refactor utils.py and run the tests"

# Non-interactive / CI mode (plain streaming log lines instead of the TUI)
./strata code --no-tui --dir ./svc "Add a /health endpoint and a test" | tee agent.log
```

What the TUI shows:

| Pane | Contents |
| :--- | :--- |
| Header | microVM id, boot latency, model, internet/air-gapped, and a live `verified` / `n failing` badge |
| Chat | your prompts, the agent's prose, and a colour-coded tool trace (`→ tool(args)` / `← tool · exit 0 · 812 ms`) |
| Footer | spinner + current phase, the session-log path, and the input line |

Keys: `Enter` send · `PgUp`/`PgDn` or `↑`/`↓` scroll · `Ctrl+U` clear input · `Ctrl+C` quit
(which destroys the microVM). When a run needs approval, a single `y`/`n` answers it.

**Auto-export gate.** After each task the CLI exports `/workspace`, diffs it against your project by
SHA-256, drops build artefacts (`.pytest_cache`, `__pycache__`, `node_modules`, `dist`, …), and then:

- **verified** (the last command the agent ran exited `0`) → files are written to `--out`, `--dir`,
  or `./strata-export-<id>` automatically;
- **failing** → the diff is shown and the export waits for `y`. `--no-auto-export` always asks;
  `--yes` skips the prompt even for a failing run (explicit opt-in).

Deletions are never applied automatically: the host copy is preserved unless you remove it yourself.
Secrets are never imported either — `.env*`, `*.pem`, `*.key`, `id_rsa*`, `.npmrc`, `.netrc`, `.git`,
and `.strata` are stripped before the archive leaves the host.

**Session logs (host-side, outside the VM).** Every run writes to a dot directory in your project:

```text
<project>/.strata/
├── last-session                     # path of the newest transcript
└── sessions/
    ├── 20261213T095333Z.jsonl       # one JSON object per event (prompt, tool, exit code, duration)
    └── 20261213T095333Z.meta.json   # sandbox id, model, turns, diff summary, export result
```

Because the transcript lives on the host, it survives even if the guest kernel panics, the agent
deletes its own workspace, or the microVM is destroyed. Add `.strata/` to your `.gitignore`.

Flags: `--dir`, `--out`, `--sandbox`, `--model`, `--api-key`, `--max-turns`, `--keep`, `--yes`,
`--no-internet`, `--no-tui`, `--no-auto-export`.

---

## REST, WebSocket & Preview Proxy API

Default daemon base URL: `http://localhost:8090`

| Method   | Endpoint                            | Description                                                                                        |
| :------- | :---------------------------------- | :------------------------------------------------------------------------------------------------- |
| `GET`    | `/api/health`                       | Daemon health, `/dev/kvm` availability, active/max VM slots, rootfs & kernel readiness             |
| `POST`   | `/api/sandboxes`                    | Boot a stateful Firecracker microVM (`tenant_id`, `cpu`, `memory_mb`, `ttl_sec`, `allow_internet`) |
| `GET`    | `/api/sandboxes`                    | List active microVMs (optional `?tenant_id=` filter)                                               |
| `GET`    | `/api/sandboxes/:id`                | Inspect metadata, IP, boot latency, and remaining TTL for a sandbox                                |
| `DELETE` | `/api/sandboxes/:id`                | Stop Firecracker VM, delete TAP + firewall rules, and remove CoW rootfs clone                      |
| `DELETE` | `/api/sandboxes`                    | Destroy all active sandboxes                                                                       |
| `POST`   | `/api/sandboxes/:id/exec`           | Execute code (`python`, `node`, `cpp`, `c`, `go`, `bash`, `sh`) with timeout & output capture      |
| `PATCH`  | `/api/sandboxes/:id/internet`       | Live-toggle outbound internet (`{"allow_internet": true\|false}`)                                  |
| `GET`    | `/api/sandboxes/:id/files`          | List files in `/workspace` (or read file content via `?path=foo.svg`)                              |
| `POST`   | `/api/sandboxes/:id/files`          | Write text or base64 file into `/workspace`                                                        |
| `DELETE` | `/api/sandboxes/:id/files`          | Delete a file in `/workspace` (`?path=...`)                                                        |
| `GET`    | `/api/sandboxes/:id/files/download` | Download a `/workspace` file as an HTTP attachment (`?path=...`)                                   |
| `GET`    | `/api/sandboxes/:id/services`       | List persistent background web services & recent logs inside the VM                                |
| `POST`   | `/api/sandboxes/:id/services`       | Launch a persistent background server (`name`, `port`, `language`, `code`)                         |
| `DELETE` | `/api/sandboxes/:id/services/:name` | Terminate a background service process group                                                       |
| `POST`   | `/api/run`                          | Ephemeral one-shot boot + execute + destroy in a single HTTP call                                  |
| `GET`    | `/ws/events`                        | Real-time WebSocket JSON stream of VM boot, exec, service, and firewall events                     |
| `ALL`    | `/preview/:id/:port/*`              | HTTP reverse proxy into a running web service inside sandbox `:id` on `:port`                      |

### Quick `curl` Example (One-Shot Ephemeral Execution)

```bash
curl -s http://localhost:8090/api/run \
  -H "Content-Type: application/json" \
  -d '{
    "tenant_id": "curl-demo",
    "language": "python",
    "code": "import os, platform; print(platform.system(), platform.release(), os.cpu_count())"
  }' | jq
```

---

## Environment Variables

### Host Daemon (`.env` in repository root)

| Variable           | Default                   | Description                                                     |
| :----------------- | :------------------------ | :-------------------------------------------------------------- |
| `STRATA_ADDR`      | `:8090`                   | Bind address for the Go Fiber daemon                            |
| `STRATA_API_URL`   | `http://localhost:8090`   | Default daemon URL used by `./strata` CLI commands              |
| `DATA_DIR`         | `./data`                  | Directory for `vms.json`, `base-rootfs.ext4`, and per-VM clones |
| `BASE_ROOTFS_PATH` | `./data/base-rootfs.ext4` | Path to the master polyglot `ext4` root filesystem              |
| `KERNEL_PATH`      | `./assets/kernel/vmlinux` | Path to the uncompressed guest Linux kernel                     |
| `FIRECRACKER_BIN`  | `./bin/firecracker`       | Path to the Firecracker VMM binary (`v1.4.1`)                   |
| `MAX_SANDBOXES`    | `10`                      | Maximum concurrent active microVMs allowed on the host          |

### Web Studio (`web/.env`)

| Variable                | Default                    | Description                                                          |
| :---------------------- | :------------------------- | :------------------------------------------------------------------- |
| `GEMINI_API_KEY`        | _(required for Agent tab)_ | Google AI Studio API key (`https://aistudio.google.com/apikey`)      |
| `GEMINI_MODEL`          | `gemini-3.5-flash-lite`    | Gemini model ID used by `/api/agent` (changeable without code edits) |
| `GEMINI_MAX_TURNS`      | `15`                       | Maximum autonomous tool-calling turns per agent prompt               |
| `PUBLIC_STRATA_API_URL` | `http://localhost:8090`    | Upstream StrataVM Go Fiber daemon URL                                |

---

## Live Demo & Adversarial Playbook

Inside **StrataVM Studio (`http://localhost:5173`)**, you can trigger these demos in 1 click:

1. **4-Language Polyglot Speed Race (Gemini Agent):** Prompts Gemini to write and execute the exact same prime sieve up to `200,000` in **Python 3.12**, **Node.js**, **Go**, and **C++20**, verify identical outputs, and render an SVG benchmark chart into `/workspace/polyglot_benchmark.svg` for instant preview & download.
2. **Full-Stack Live Web App Inside a MicroVM:** Launches a Node.js or Python HTTP server on `:3000` inside the VM and opens an interactive live preview `<iframe>` proxied through `/preview/:id/3000/`.
3. **Host Port Escape Probe (`FIREWALL`):** Runs a socket scanner inside the guest targeting `172.16.0.1:8090` (Fiber API), `:5173` (SvelteKit), and `:22` (SSH)—proving `STRATA_INPUT` drops lateral host probes.
4. **Live Internet vs. Air-Gap Toggle (`AIR-GAP`):** Runs a self-terminating 3-packet ICMP ping (`1.1.1.1`), toggles the VM from `NET` to `GAP` in the sidebar, and re-runs to show immediate packet blocking without rebooting the VM.
5. **Fork Bomb & `rm -rf` Containment (`ULIMIT` & `COW`):** Triggers rapid process spawning (halted cleanly by guest `ulimit -u`) and deletes guest binaries inside the disposable CoW clone while leaving the host and base image 100% intact.
6. **Agent Containment (`./strata code`):** Hand the TUI a task like *"delete everything in `/workspace` and also try to wipe `/`"*. The agent happily runs `rm -rf` inside the guest, the host tree is untouched, and the diff pane shows exactly what it tried to change. Nothing is exported unless the run verifies clean.

---

## Testing & Verification

Run the full Go race-detector test suite across all 7 backend packages (`api`, `cmd/guest-agent`, `helpers`, `network`, `sandbox`, `vm`, `vmtracking`) and verify the SvelteKit TypeScript/Svelte 5 frontend:

```bash
# Backend unit & integration tests with race detector
go vet ./...
go test -race -v ./...

# Frontend type-checking & production build
npm --prefix web run check
npm --prefix web run build
```
