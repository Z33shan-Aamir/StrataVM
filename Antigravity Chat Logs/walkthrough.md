# StrataVM — Hardware-Isolated AI Sandbox Walkthrough

## Overview

StrataVM has been transformed from an incomplete VM CLI skeleton into a complete, end-to-end **Hardware-Isolated AI Code Execution Sandbox** built on **Firecracker microVMs**, **Go Fiber v2**, and **SvelteKit + Google Gemini 2.5 Flash**.

```mermaid
flowchart LR
    UI["SvelteKit Studio (:5173)"] -->|"Tool Calls"| Gem["Gemini 2.5 Flash (@google/genai)"]
    UI -->|"REST + X-Tenant-ID"| API["Go Fiber v2 Daemon (:8090)"]
    API -->|"btrfs --reflink=auto (<1ms)"| Disk["./data/sandboxes/sb-xxxx.ext4"]
    API -->|"HTTP :8080 over br-strata"| VM["Firecracker MicroVM (172.16.0.x)"]
    VM -->|"NAT MASQUERADE (toggleable)"| Net["Outbound Internet"]
```

---

## Changes Made

### 1. In-Guest Execution Agent & Rootfs Tooling
- **[cmd/guest-agent/main.go](file:///home/zeeshan/Projects/StrataVM/cmd/guest-agent/main.go)** & **[main_test.go](file:///home/zeeshan/Projects/StrataVM/cmd/guest-agent/main_test.go):** Static zero-dependency Go HTTP server injected into the microVM as PID 1's execution engine (`:8080`). Implements `/health`, `POST /exec` (Python 3 & POSIX shell, process-group timeout kills via `Setpgid`, `1 MiB` stream truncation caps, idle PID 1 orphan reaper), and path-jailed `/files` CRUD APIs (including base64 binary support for generated charts/images).
- **[scripts/setup_firecracker.sh](file:///home/zeeshan/Projects/StrataVM/scripts/setup_firecracker.sh):** Downloads the official static **Firecracker `v1.4.1`** binary (100% OpenAPI schema-compatible with `firecracker-go-sdk v1.0.0`) into `./bin/firecracker`.
- **[scripts/image_management/build_ai_rootfs.sh](file:///home/zeeshan/Projects/StrataVM/scripts/image_management/build_ai_rootfs.sh)** & **[build_vm_rootfs.sh](file:///home/zeeshan/Projects/StrataVM/scripts/image_management/build_vm_rootfs.sh):** Compiles `guest-agent`, exports `python:3.12-alpine` into `./data/base-rootfs.ext4`, configures public DNS (`8.8.8.8`, `1.1.1.1`), sets fork-bomb `ulimit -u 256`, and writes `/sbin/init`.

### 2. Hardened Core VM, Network, Allocator & Tracking Packages
- **[network/network.go](file:///home/zeeshan/Projects/StrataVM/network/network.go):** Added `EnsureBridge` (idempotent `br-strata`), `DeleteTapDevice`, Layer-2 bridge port isolation (`netlink.LinkSetIsolated`), `ConfigureNATAndFirewall` (enables `ip_forward`, interface-agnostic `MASQUERADE` `! -o br-strata`, `FORWARD` rules inserted above Docker's `DROP` policy, and dedicated `STRATA_INPUT` chain protecting host ports), plus `SetVMInternetAccess` for live per-VM internet/air-gap toggling.
- **[vm/vm.go](file:///home/zeeshan/Projects/StrataVM/vm/vm.go):** Added `./bin/firecracker` & `FIRECRACKER_BIN` discovery, Firecracker vCPU parity validation, `ForwardSignals: []os.Signal{}` so VMs don't hijack host signals from Go Fiber, `--id` & `--no-seccomp` builder flags, `PID()`, and `Machine.Wait` synchronization inside `Stop()`.
- **[helpers/allocator.go](file:///home/zeeshan/Projects/StrataVM/helpers/allocator.go)** & **[vmtracking/vmtracking.go](file:///home/zeeshan/Projects/StrataVM/vmtracking/vmtracking.go):** Added CIDR suffix normalization on `Gateway`, `MarkUsed()`, and sandbox metadata fields (`TenantID`, `AllowInternet`, `BootTimeMs`, `ExpiresAt`).

### 3. Sandbox Orchestrator, Go Fiber v2 API & CLI
- **[sandbox/manager.go](file:///home/zeeshan/Projects/StrataVM/sandbox/manager.go)** & **[manager_test.go](file:///home/zeeshan/Projects/StrataVM/sandbox/manager_test.go):** Orchestrates 8-char short hex IDs (`sb-xxxxxxxx`, `tap-xxxxxxxx` <= 15 chars, decoupled from arbitrary-length `tenant_id` / Firebase UIDs), deterministic MAC addresses, `<1ms` btrfs CoW rootfs cloning (`cp --reflink=auto`), `15ms` health polling for exact `boot_time_ms`, crash-recovery cleanup, and background TTL expiration.
- **[api/server.go](file:///home/zeeshan/Projects/StrataVM/api/server.go)** & **[server_test.go](file:///home/zeeshan/Projects/StrataVM/api/server_test.go):** Go Fiber v2 REST API (`Immutable: true`, `70s` timeouts, `recover` + `cors` middlewares) exposing `/api/health`, `/api/sandboxes`, `/api/sandboxes/:id/exec`, `/api/sandboxes/:id/internet`, `/api/sandboxes/:id/files`, and one-shot `/api/run`.
- **[cli/cli.go](file:///home/zeeshan/Projects/StrataVM/cli/cli.go)**, **[cli/serve.go](file:///home/zeeshan/Projects/StrataVM/cli/serve.go)**, **[cli/vm.go](file:///home/zeeshan/Projects/StrataVM/cli/vm.go)**, **[cli/tenant.go](file:///home/zeeshan/Projects/StrataVM/cli/tenant.go):** Working `sudo ./strata serve` daemon command plus non-root client commands (`./strata sandbox create|list|exec|run|kill` and `./strata tenant list`).

### 4. SvelteKit + Google Gemini 2.5 Sandbox Studio (`web/`)
- **[web/src/lib/strata.ts](file:///home/zeeshan/Projects/StrataVM/web/src/lib/strata.ts):** Typed REST client with `X-Tenant-ID` support (ready for drop-in Firebase Auth UIDs).
- **[web/src/routes/api/agent/+server.ts](file:///home/zeeshan/Projects/StrataVM/web/src/routes/api/agent/+server.ts):** Server-side `@google/genai` (`gemini-2.5-flash`) multi-turn tool-calling agent (`execute_python`, `execute_shell`) executing inside stateful Firecracker microVMs.
- **[web/src/routes/+page.svelte](file:///home/zeeshan/Projects/StrataVM/web/src/routes/+page.svelte):** Live microVM fleet sidebar (boot latency badge, live Internet/Air-Gap toggle, `/workspace` file explorer & previewer), Gemini Coding Agent trace viewer, and 1-click Adversarial Security Torture presets (Host Port Escape Probe, Internet Toggle Test, Fork Bomb Containment, and CoW Destructive Wipe).

### 5. Live WebSockets, In-VM Web Server Previews, SVG Viewer & File Downloads
- **[cmd/guest-agent/main.go](file:///home/zeeshan/Projects/StrataVM/cmd/guest-agent/main.go)** & **[main_test.go](file:///home/zeeshan/Projects/StrataVM/cmd/guest-agent/main_test.go):** Added persistent background services (`POST/GET/DELETE /services`) with TCP port-readiness polling, early crash detection, 64 KiB rolling logs, and race-tested lifecycle coverage.
- **[sandbox/manager.go](file:///home/zeeshan/Projects/StrataVM/sandbox/manager.go):** Added `EventBus` (`SubscribeEvents` / `emit`) broadcasting live Firecracker stages (`rootfs_cloning`, `tap_created`, `vm_booting`, `vm_ready`, `exec_started`, `exec_finished`, `service_started`, `internet_toggled`, `vm_destroyed`), plus `StartService`, `ListServices`, `StopService`, and `SandboxIP`.
- **[api/server.go](file:///home/zeeshan/Projects/StrataVM/api/server.go)** & **[server_test.go](file:///home/zeeshan/Projects/StrataVM/api/server_test.go):** Added Go Fiber WebSocket (`GET /ws/events`), background service routes (`/api/sandboxes/:id/services`), file downloads (`GET /api/sandboxes/:id/files/download` with `Content-Disposition` & MIME types), and the live HTTP preview reverse proxy (`ALL /preview/:id/:port/*`, blocking guest-agent port `8080`).
- **[web/src/routes/api/agent/+server.ts](file:///home/zeeshan/Projects/StrataVM/web/src/routes/api/agent/+server.ts):** Added Gemini's `start_web_server` tool and switched `/api/agent` to live Server-Sent Events (`text/event-stream`) streaming every turn, tool start/result, and live preview URL as it happens.
- **[web/src/routes/+page.svelte](file:///home/zeeshan/Projects/StrataVM/web/src/routes/+page.svelte)** & **[web/src/lib/strata.ts](file:///home/zeeshan/Projects/StrataVM/web/src/lib/strata.ts):** Added the live `WS Live` Engine Activity Stream, streaming Gemini status & live spinning tool cards, **Live Web Servers** panel with inline `<iframe>` preview & logs, safe visual `.svg`/image rendering (with Preview/Source toggle), and 1-click file downloads (`⬇`).

---

## Validation Results

| Check | Command | Result |
| :--- | :--- | :--- |
| Go Static Analysis | `go vet ./...` | Passed (0 warnings) |
| Go Binary Builds | `go build -o ./strata . && CGO_ENABLED=0 go build -o ./bin/guest-agent ./cmd/guest-agent` | Passed |
| Go Race-Detector Tests | `go test -race -v ./...` | Passed (all 7 test suites: `api`, `cmd/guest-agent`, `helpers`, `network`, `sandbox`, `vm`, `vmtracking`) |
| Shell Script Syntax | `bash -n scripts/setup_firecracker.sh scripts/image_management/build_ai_rootfs.sh scripts/image_management/build_vm_rootfs.sh` | Passed |
| SvelteKit Type Check | `npm --prefix web run check` | Passed (`0 errors and 0 warnings`) |
| SvelteKit Production Build | `npm --prefix web run build` | Passed |

---

## Quickstart to Run Your Live Hackathon Demo

1. **Rebuild base rootfs once (to bake in the updated `./bin/guest-agent` with background web service support):**
   ```bash
   ./scripts/setup_firecracker.sh
   sudo ./scripts/image_management/build_ai_rootfs.sh
   ```

2. **Terminal 1 — Start (or restart) the StrataVM Go Fiber daemon (`:8090` + `/ws/events` + `/preview`):**
   ```bash
   sudo ./strata serve --port 8090
   ```

3. **Terminal 2 — Optional quick CLI smoke test (no `sudo` needed):**
   ```bash
   ./strata sandbox run --lang python --code "import platform; print('Hello from Firecracker kernel:', platform.release())"
   ```

4. **Terminal 2 — Start the SvelteKit + Gemini Studio (`http://localhost:5173`):**
   ```bash
   cp web/.env.example web/.env
   # Add GEMINI_API_KEY=... to web/.env (or paste it directly in the Studio UI header)
   npm --prefix web run dev
   ```
