# StrataVM: Hardware-Isolated AI Sandbox — Hackathon Implementation Plan

## Goal Description

Reframe **StrataVM** from an incomplete VM CLI skeleton into a functional, hackathon-ready **Hardware-Isolated AI Code Execution Sandbox** (similar to E2B / Vertex AI Code Interpreter) for the **IST Google Developer Group (GDG)** hackathon (deadline: **Dec 12, 09:00**).

The design prioritizes:
1. **Simplicity & speed to build:** Reuses the existing netlink bridge/TAP + static kernel IP (`CONFIG_IP_PNP` verified in `assets/kernel/vmlinux`) architecture, exposing the host control plane via **Go Fiber (`github.com/gofiber/fiber/v2`)**.
2. **Extensibility for surprise on-the-spot GDG assignments:** Supports both **stateful multi-step sessions** (with `/workspace` file I/O and idle TTL auto-cleanup) and **one-shot ephemeral execution**, fronted by a **SvelteKit** web app using the official **Google Gen AI SDK (`@google/genai`)** where Firebase or extra tools can be dropped in cleanly.
3. **High-impact live demo:** Sub-second Firecracker microVM boot times via **btrfs Copy-on-Write (`--reflink=auto`)**, outbound internet access (for `pip install`, API calls, scraping) with a **per-sandbox `allow_internet` toggle**, live Gemini multi-step code execution, and 1-click adversarial safety presets (`rm -rf /`, fork bomb, host-network isolation test) proving real KVM hardware isolation.

---

## User Review Required

> [!IMPORTANT]
> **Linux 15-Character Interface Limit & Firebase Compatibility:** Linux kernel network interfaces (`IFNAMSIZ`) have a hard limit of **15 characters** (so `br-<tenant>` previously broke if `<tenant>` exceeded **12 characters**, such as a 28-character Firebase UID, and failed if one user booted 2 VMs).
> **Fix:** We decouple logical user/tenant IDs from kernel names. StrataVM will create **one shared bridge (`br-strata`, `172.16.0.1/16`)** and generate **8-char hex short IDs** for VMs (`sb-a1b2c3d4`) and TAP devices (`tap-a1b2c3d4` = 12 chars). A logical `tenant_id` string field (default `"default"`, arbitrary length) is stored in sandbox metadata so Firebase UIDs work with zero kernel naming limits.

> [!TIP]
> **Instant Rootfs Cloning on Your Btrfs Partition:** Your `/home` filesystem is **btrfs**, while `/tmp` is `tmpfs` (RAM). Keeping both the base image (`./data/base-rootfs.ext4`) and per-sandbox drives (`./data/sandboxes/sb-xxxx.ext4`) under `./data/` on `/home` allows `cp --reflink=auto` to clone a 300 MB Python rootfs in **<1 ms using 0 MB extra disk/RAM** until blocks diverge.

> [!WARNING]
> **Firecracker Version Pinning & Root Privileges:** Deep audit of `firecracker-go-sdk v1.0.0` confirmed its swagger client expects Firecracker `v1.1–v1.4` API schemas (`smt`, `MmdsConfig`). `scripts/setup_firecracker.sh` pins **Firecracker `v1.4.1`** into `./bin/firecracker` to avoid schema errors with `v1.7+`. Running `sudo ./strata serve` requires root for netlink/`iptables`/KVM, while SvelteKit (`npm run dev`) and CLI client commands (`./strata sandbox ...`) run as your normal user.

---

## Architecture & Data Flow

```mermaid
sequenceDiagram
    participant UI as "SvelteKit UI (:5173)"
    participant Gem as "Gemini 2.5 Flash (@google/genai)"
    participant API as "Go Fiber Daemon (:8090)"
    participant FC as "Firecracker MicroVM (172.16.0.x)"
    participant GA as "In-Guest Agent (:8080)"

    UI->>Gem: User prompt ("Analyze data / run untrusted code")
    UI->>API: POST /api/sandboxes (CPU: 1, RAM: 256MB, TTL: 10m)
    API->>FC: CoW clone rootfs (<1ms) + TAP + boot vmlinux
    FC->>GA: PID 1 /sbin/init starts guest-agent
    API->>GA: Poll GET /health (ready in ~150-300ms)
    API-->>UI: {id: "sb-a1b2c3d4", boot_time_ms: 185}
    loop Gemini Tool-Calling Loop
        Gem-->>UI: Tool call: execute_python(code)
        UI->>API: POST /api/sandboxes/sb-a1b2c3d4/exec
        API->>GA: POST http://172.16.0.2:8080/exec
        GA-->>API: {stdout, stderr, exit_code, duration_ms}
        API-->>UI: Execution result
        UI->>Gem: Tool response (self-corrects if exit_code != 0)
    end
    Gem-->>UI: Final answer + workspace artifacts
```

### Network & Isolation Model (`br-strata` — Internet On by Default + Per-Sandbox Toggle)
- **Outbound Internet via Interface-Agnostic NAT (`allow_internet: true` by default):**
  - Enables `/proc/sys/net/ipv4/ip_forward = 1`.
  - `iptables -t nat -I POSTROUTING -s 172.16.0.0/16 ! -o br-strata -j MASQUERADE` (uses `! -o br-strata` rather than hardcoding `wlo1`, so switching between venue Wi-Fi and a phone hotspot keeps working without restarting).
  - `iptables -I FORWARD -i br-strata ! -o br-strata -j ACCEPT` and `iptables -I FORWARD -o br-strata -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT` (inserted with `-I` above Docker's default `FORWARD DROP` policy).
  - Configures `/etc/resolv.conf` (`8.8.8.8`, `1.1.1.1`) inside the guest rootfs (replacing the host's unreachable `127.0.0.53` `systemd-resolved` stub).
- **Host & Sibling-VM Protection (Always Active) + Optional Air-Gap Toggle:**
  - Each TAP port on `br-strata` has bridge port isolation enabled (`netlink.LinkSetIsolated(tap, true)`) and `FORWARD -i br-strata -o br-strata -j DROP` so sibling VMs cannot talk to each other.
  - `INPUT -i br-strata` allows `ESTABLISHED,RELATED` replies back to the host daemon's `:8080` requests and `DROP`s VM-initiated connections to host services (`:8090`, `:5173`, `:22`).
  - When a sandbox is created with `allow_internet: false`, a per-IP rule (`iptables -I FORWARD -s <vm_ip> -j DROP`) air-gaps that specific microVM on demand (and cleans up the rule on destroy).

---

## Proposed Changes

### 1. In-Guest Execution Agent & Rootfs Image Pipeline

A tiny, zero-dependency static Go binary (`net/http` stdlib to keep the guest binary ~4 MB) injected into a `python:3.12-alpine` ext4 image so every booted microVM immediately serves code execution and workspace file APIs.

#### [NEW] [main.go](file:///home/zeeshan/Projects/StrataVM/cmd/guest-agent/main.go)
- Pure Go stdlib HTTP server listening on `0.0.0.0:8080` inside the microVM.
- Background `SIGCHLD` `wait4` reaper goroutine so orphaned child processes are reaped when running under PID 1.
- Endpoints:
  - `GET /health` → `{"status": "ok"}`
  - `POST /exec` → executes `python3 -c <code>`, `sh -c <code>`, or raw `command` inside `/workspace` with:
    - `context.WithTimeout` (default `15s`, max `60s`)
    - Process-group kill (`Setpgid: true`, `syscall.Kill(-pgid, syscall.SIGKILL)`) so fork-bombs/subprocesses die cleanly on timeout
    - `1 MiB` capped `stdout`/`stderr` buffers to prevent output-flood OOMs
    - Returns `{"stdout", "stderr", "exit_code", "duration_ms", "timed_out"}`
  - `GET /files` (list `/workspace`), `GET /files/content?path=...`, `POST /files` (write file into `/workspace`, path-traversal guarded).

#### [NEW] [setup_firecracker.sh](file:///home/zeeshan/Projects/StrataVM/scripts/setup_firecracker.sh)
- Downloads the official static **Firecracker `v1.4.1`** `x86_64` release binary (compatible with `firecracker-go-sdk v1.0.0`) into `./bin/firecracker` and makes it executable.

#### [NEW] [build_ai_rootfs.sh](file:///home/zeeshan/Projects/StrataVM/scripts/image_management/build_ai_rootfs.sh)
- Compiles `cmd/guest-agent` with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 -ldflags="-s -w"`.
- Exports `python:3.12-alpine` via Docker into `./data/base-rootfs.ext4` (default `350 MB`), creates `/workspace`, configures `/etc/resolv.conf` (`nameserver 8.8.8.8` / `1.1.1.1`), installs `/usr/local/bin/guest-agent`, and writes `/sbin/init` (mounts `/proc`, `/sys`, `/dev/pts`, `/tmp`, sets `ulimit -u 256` against fork-bombs, brings up `lo` & `eth0` without flushing kernel `IP-Config` addresses, and `exec /usr/local/bin/guest-agent`).

#### [MODIFY] [build_vm_rootfs.sh](file:///home/zeeshan/Projects/StrataVM/scripts/image_management/build_vm_rootfs.sh)
- Add `/etc/resolv.conf` (`8.8.8.8` / `1.1.1.1`) injection so generic Docker images converted with this script also have working DNS inside Firecracker.

---

### 2. Core Package Hardening (`helpers`, `vmtracking`, `network`, `vm`)

Fixes subtle integration issues discovered during the final deep audit of `firecracker-go-sdk v1.0.0` and the existing packages.

#### [MODIFY] [allocator.go](file:///home/zeeshan/Projects/StrataVM/helpers/allocator.go)
- Normalize `p.Gateway` inside `Allocate()` (stripping any `/mask` suffix if CIDR notation like `"172.16.0.1/16"` was passed) so the host bridge IP `.1` can never be allocated to a VM.

#### [MODIFY] [vmtracking.go](file:///home/zeeshan/Projects/StrataVM/vmtracking/vmtracking.go)
- Add optional JSON fields to `VMDetails`: `TenantID string`, `AllowInternet bool`, `BootTimeMs int64`, and `ExpiresAt time.Time`.

#### [MODIFY] [network.go](file:///home/zeeshan/Projects/StrataVM/network/network.go)
- Add `EnsureBridge(bridgeName, cidr string) (Network, error)`: idempotently creates or reuses `br-strata` (`172.16.0.1/16`), checking `netlink.AddrList` before `AddrAdd` so restarting `strata serve` never fails with `EEXIST`.
- Add `ConfigureNATAndFirewall(bridgeName, subnetCIDR string) error`:
  - Enables `/proc/sys/net/ipv4/ip_forward = 1`.
  - Idempotently adds `POSTROUTING` `MASQUERADE` (`! -o br-strata`) and `FORWARD` `ACCEPT` rules (inserted above Docker's `FORWARD DROP` policy).
  - Protects the host (`INPUT -i br-strata` drops new VM->host connections) and blocks VM-to-VM forwarding (`FORWARD -i br-strata -o br-strata -j DROP`).
- Add `SetVMInternetAccess(vmIP string, allow bool) error`: inserts/removes `iptables -I FORWARD -s <vmIP> -j DROP` for per-sandbox `allow_internet` toggling.
- In `CreateTapDevice`, call `netlink.LinkSetIsolated(tap, true)` so sibling VMs are isolated at Layer 2.
- Add `DeleteTapDevice(tapDevice string) error` (ignoring `LinkNotFoundError`) for clean VM teardown.

#### [MODIFY] [vm.go](file:///home/zeeshan/Projects/StrataVM/vm/vm.go)
- Check `FIRECRACKER_BIN` env var and `./bin/firecracker` first in `resolveFirecrackerBin()`.
- Validate Firecracker's vCPU rule in `validateVMConfig`: `cfg.CPU == 1 || (cfg.CPU%2 == 0 && cfg.CPU <= 32)`.
- Set `ForwardSignals: []os.Signal{}` in `firecracker.Config` so `firecracker-go-sdk` does **not** install per-VM `signal.Notify` handlers that hijack `SIGINT`/`SIGTERM` from the Go Fiber server.
- Pass `--id <VMName>` and `--no-seccomp` (matching `configureBuilder` in `firecracker-go-sdk`) on `VMCommandBuilder`.
- Update `Stop()` to wait on `vm.Machine.Wait(waitCtx)` (with a `500ms` graceful `SIGTERM` window before `vm.Cancel()` `SIGKILL`) so the Firecracker process completely releases the TAP fd and `.ext4` file before `Destroy()` deletes them.
- Add `PID() int` helper wrapping `vm.Machine.PID()`.

---

### 3. Sandbox Orchestrator & Go Fiber REST API

Connects `helpers.IPPool`, `network.Network`, `vm.VM`, and `vmtracking.Tracker` into a cohesive lifecycle manager served over **Go Fiber (`github.com/gofiber/fiber/v2`)**.

#### [MODIFY] [go.mod](file:///home/zeeshan/Projects/StrataVM/go.mod)
- Add `github.com/gofiber/fiber/v2` (`v2.52.5` is already present in your local Go module cache).

#### [NEW] [manager.go](file:///home/zeeshan/Projects/StrataVM/sandbox/manager.go)
- `Manager` struct holding `network.Network`, `*helpers.IPPool`, `*vmtracking.Tracker`, `map[string]*Sandbox`, max-concurrency cap (default `10`), and a TTL reaper `time.Ticker`.
- Converts `KERNEL_PATH`, `BASE_ROOTFS_PATH`, and `DATA_DIR` to absolute paths (`filepath.Abs`) and reconciles/cleans any stale `vms.json` entries or orphaned `tap-*` devices from previous crashed runs on startup.
- Key methods:
  ```go
  func NewManager(cfg Config) (*Manager, error)
  func (m *Manager) Create(ctx context.Context, req CreateRequest) (*SandboxInfo, error)
  func (m *Manager) Exec(ctx context.Context, id string, req ExecRequest) (*ExecResult, error)
  func (m *Manager) RunOnce(ctx context.Context, req RunOnceRequest) (*RunOnceResult, error)
  func (m *Manager) ListFiles(ctx context.Context, id string) ([]FileInfo, error)
  func (m *Manager) ReadFile(ctx context.Context, id, relPath string) ([]byte, error)
  func (m *Manager) WriteFile(ctx context.Context, id, relPath string, content []byte) error
  func (m *Manager) List() []SandboxInfo
  func (m *Manager) Destroy(id string) error
  func (m *Manager) Shutdown() error
  ```
- Deterministic locally-administered MAC generation from IP (`06:00:ac:10:<octet3>:<octet4>`), fast `cp --reflink=auto` cloning of `./data/base-rootfs.ext4` → `./data/sandboxes/<id>.ext4`, and `15ms` health polling of `http://<vm_ip>:8080/health` to measure exact `boot_time_ms`.

#### [NEW] [server.go](file:///home/zeeshan/Projects/StrataVM/api/server.go)
- Built with **Go Fiber v2** (`github.com/gofiber/fiber/v2`), configured with:
  ```go
  app := fiber.New(fiber.Config{
      AppName:      "StrataVM Sandbox Engine",
      Immutable:    true, // prevents fasthttp buffer reuse from mutating c.Params("id")
      ReadTimeout:  70 * time.Second,
      WriteTimeout: 70 * time.Second,
      BodyLimit:    10 * 1024 * 1024,
  })
  app.Use(recover.New())
  app.Use(cors.New(cors.Config{
      AllowOrigins: "*",
      AllowHeaders: "Origin, Content-Type, Accept, X-Tenant-ID",
      AllowMethods: "GET, POST, DELETE, OPTIONS",
  }))
  ```
- Routes:
  - `GET /api/health` — host status, active VM count, KVM/Firecracker status
  - `POST /api/sandboxes` — boot stateful microVM (`{tenant_id?, cpu?, memory_mb?, ttl_sec?, allow_internet?}`, `allow_internet` defaults to `true`)
  - `GET /api/sandboxes` — list active sandboxes (optional `?tenant_id=` filter)
  - `DELETE /api/sandboxes/:id` — destroy sandbox & reclaim resources
  - `POST /api/sandboxes/:id/exec` — run Python/Shell code in sandbox (`c.UserContext()` passed down)
  - `GET /api/sandboxes/:id/files`, `GET /api/sandboxes/:id/files/content`, `POST /api/sandboxes/:id/files` — workspace file APIs
  - `POST /api/run` — stateless one-shot boot → execute → destroy

---

### 4. CLI Wiring (`strata serve` & `strata sandbox`)

#### [MODIFY] [cli.go](file:///home/zeeshan/Projects/StrataVM/cli/cli.go)
- Add `strata serve [--port 8090]` command with graceful `SIGINT`/`SIGTERM` shutdown (`app.Shutdown()` then `manager.Shutdown()`).
- Replace stub `vm` commands with working `strata sandbox` (aliased to `vm`) subcommands (`create`, `list`, `exec`, `run`, `kill`) acting as HTTP clients to `http://localhost:8090`.

#### [NEW] [serve.go](file:///home/zeeshan/Projects/StrataVM/cli/serve.go)
- Initializes `sandbox.Manager` and the Fiber `api.Server`, listening on `:8090` and shutting down cleanly on `SIGINT`/`SIGTERM`.

#### [MODIFY] [vm.go](file:///home/zeeshan/Projects/StrataVM/cli/vm.go) & [tenant.go](file:///home/zeeshan/Projects/StrataVM/cli/tenant.go)
- Implement CLI subcommand handlers in `cli/vm.go` against the Fiber daemon REST API, and update `cli/tenant.go` (`strata tenant list`) to summarize active sandboxes grouped by logical `tenant_id`.

#### [MODIFY] [.env](file:///home/zeeshan/Projects/StrataVM/.env) & [.gitignore](file:///home/zeeshan/Projects/StrataVM/.gitignore)
- Add `BASE_ROOTFS_PATH="./data/base-rootfs.ext4"`, `DATA_DIR="./data"`, `FIRECRACKER_BIN="./bin/firecracker"`, `STRATA_ADDR=":8090"`.
- Ignore `strata`, `data/`, `bin/`, `web/node_modules/`, and `web/.svelte-kit/`.

---

### 5. SvelteKit + Google Gemini Sandbox Studio (`web/`)

A clean, modern SvelteKit app ready for Google SDK extensions (Gemini today, drop-in Firebase Auth/Firestore if needed for on-the-spot hackathon tasks).

#### [NEW] `web/` (SvelteKit + `@google/genai`)
- **`web/.env.example`**: `GEMINI_API_KEY=...` and `PUBLIC_STRATA_API_URL=http://localhost:8090`.
- **`web/src/routes/api/agent/+server.ts`**:
  - Uses `@google/genai` (`gemini-2.5-flash`) with function declarations `execute_python` and `execute_shell`.
  - Runs the tool-calling loop against a live StrataVM stateful sandbox (`POST /api/sandboxes/:id/exec`), returning structured trace steps (`tool_call` → `stdout/stderr/duration_ms` → `final_answer`) + workspace file list.
- **`web/src/routes/+page.svelte`**:
  - **Live Fleet Header:** Active microVMs, exact VM boot latency (`e.g., 175 ms`), CPU/RAM cap badge, per-sandbox **"Internet Allowed / Air-Gapped"** toggle, manual `"New Sandbox"` / `"Destroy"` controls.
  - **Tab 1 — Gemini Coding Agent:** Chat/task prompt where Gemini writes & iterates on Python/Shell inside the microVM, displaying every tool execution trace and `/workspace` generated files live.
  - **Tab 2 — Interactive Sandbox REPL & Security Torture Tests:** Direct Python/Shell code runner + **1-Click Adversarial Demo Presets**:
    1. *Filesystem Wipe (`rm -rf --no-preserve-root /`)* → destroys guest copy, base image & host untouched, fresh VM boots in ~180 ms.
    2. *Fork Bomb (`:(){ :|:& };:`)* → contained by guest `ulimit` + 1 vCPU / 256 MB VM boundary.
    3. *Host Service Probe (`urllib` to host `172.16.0.1:8090`)* → blocked by `INPUT` firewall rule even when internet is enabled.
    4. *Air-Gapped Exfiltration Test* → boots sandbox with `allow_internet: false` and shows outbound network blocked.

---

## Verification Plan

### Automated Tests
1. **Go Static Analysis & Race-Detector Unit Tests:**
   ```bash
   go vet ./...
   go build ./...
   go build ./cmd/guest-agent
   go test -race -v ./...
   ```
   - Unit tests for `cmd/guest-agent` (`/health`, `/exec` Python/sh, timeout process-group kill, output cap, `/files` path-traversal rejection).
   - Unit tests for `sandbox` (MAC generation, CoW rootfs cloning, TTL expiry logic) and Fiber `api` routes via `app.Test(req, -1)` (using a mock sandbox backend so tests pass without root).
2. **SvelteKit Type & Build Verification:**
   ```bash
   cd web && npm run check && npm run build
   ```
3. **Shell Script Lint:**
   ```bash
   bash -n scripts/setup_firecracker.sh scripts/image_management/build_ai_rootfs.sh scripts/image_management/build_vm_rootfs.sh
   ```

### Manual End-to-End Verification (Live KVM MicroVM Demo)
1. Fetch Firecracker `v1.4.1` & build the base Python+agent rootfs once:
   ```bash
   ./scripts/setup_firecracker.sh
   sudo ./scripts/image_management/build_ai_rootfs.sh
   ```
2. Start the StrataVM Go Fiber daemon:
   ```bash
   sudo ./strata serve --port 8090
   ```
3. Verify microVM boot + outbound internet + host protection via CLI:
   ```bash
   ./strata sandbox run --lang python --code "import platform, urllib.request; print(platform.uname()); print(urllib.request.urlopen('https://example.com', timeout=5).status)"
   ```
4. Launch SvelteKit (`cd web && npm run dev`), set `GEMINI_API_KEY` in `web/.env`, and run both a multi-step Gemini prompt and the adversarial torture-test presets.
