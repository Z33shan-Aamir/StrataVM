# StrataVM: Live WebSockets Streaming & In-VM Web Server Preview — Implementation Plan

## Goal Description

Upgrade StrataVM's demo experience for the IST GDG hackathon with three high-impact features:
1. **Persistent Background Web Servers + Live App Preview (Option B):** Allow the user or Gemini to write and launch a real web server (e.g., Python `http.server` / Flask / API) inside a Firecracker microVM, keep it running cleanly after the tool call returns, and preview it live via a Go Fiber reverse proxy (`http://localhost:8090/preview/:id/:port/`) or inline `<iframe>` in SvelteKit.
2. **Real-Time Live Progress UX (Go Fiber WebSockets + Streaming Agent Events):** Eliminate the "frozen disabled button" feel by:
   - Streaming live Firecracker lifecycle & execution events from Go Fiber over **WebSockets (`ws://localhost:8090/ws/events`)** directly into a live **Engine Activity Feed** in the UI.
   - Streaming real-time Gemini reasoning/tool progress (`Booting VM...` → `Gemini Turn 1...` → live tool card with spinner → `stdout`/`stderr` → `Preview Ready`) from SvelteKit's `POST /api/agent` via **Server-Sent Events (`text/event-stream`)**.
3. **Rich `/workspace` File Viewer & Downloads:** Safely render `.svg` (and `.png`/`.jpg`/`.webp`/`.gif`) artifacts visually right in the Studio (with a Preview/Source toggle for SVGs) and add 1-click file downloads for any generated `/workspace` file.

---

## User Review Required

> [!IMPORTANT]
> **One-Time Rootfs Rebuild Required After Implementation:** Because we are adding persistent background service management (`POST /services`) to `cmd/guest-agent/main.go`, you will need to re-run `sudo ./scripts/image_management/build_ai_rootfs.sh` (~15 seconds) once after we finish so `./data/base-rootfs.ext4` gets the updated `./bin/guest-agent` binary, then restart `sudo ./strata serve`.

> [!TIP]
> **Why WebSockets (Go Fiber) + SSE (SvelteKit `/api/agent`) Together:**
> - **Go Fiber WebSocket (`ws://localhost:8090/ws/events`)** broadcasts real-time host engine events (`rootfs_cloning`, `tap_created`, `vm_booting`, `vm_ready`, `exec_started`, `exec_finished`, `service_started`, `internet_toggled`, `vm_destroyed`) across all browser tabs with `github.com/gofiber/contrib/websocket` (already in your local Go module cache!).
> - **SvelteKit SSE (`POST /api/agent`)** works natively inside SvelteKit's `+server.ts` with zero extra Node WebSocket server setup, streaming Gemini's multi-turn tool calls into the UI step-by-step the millisecond each turn fires.

---

## Architecture & Real-Time Flow

```mermaid
sequenceDiagram
    participant UI as "SvelteKit Studio (:5173)"
    participant Agent as "SvelteKit /api/agent (SSE)"
    participant Fiber as "Go Fiber (:8090 + /ws/events)"
    participant GA as "Guest Agent (:8080 inside VM)"
    participant App as "In-VM Web Server (:3000)"

    UI->>Fiber: Connect WS ws://localhost:8090/ws/events
    UI->>Agent: POST /api/agent ("Build a Todo web app on port 3000")
    Agent-->>UI: SSE event: status ("Booting Firecracker microVM...")
    Agent->>Fiber: POST /api/sandboxes
    Fiber-->>UI: WS events: rootfs_cloning -> tap_created -> vm_ready (175ms)
    Agent-->>UI: SSE event: tool_start ("start_web_server :3000")
    Agent->>Fiber: POST /api/sandboxes/:id/services
    Fiber->>GA: POST http://172.16.0.2:8080/services
    GA->>App: Spawn detached process + verify port 3000 listening
    GA-->>Fiber: {name, port: 3000, pid, status: "running"}
    Fiber-->>UI: WS event: service_started (preview_url)
    Agent-->>UI: SSE event: tool_result + done
    UI->>Fiber: Open iframe/tab -> GET /preview/sb-xxxx/3000/
    Fiber->>App: Proxy HTTP -> http://172.16.0.2:3000/
```

---

## Proposed Changes

### 1. In-Guest Background Service Manager

#### [MODIFY] [main.go](file:///home/zeeshan/Projects/StrataVM/cmd/guest-agent/main.go)
- Add an in-memory `services map[string]*managedService` (protected by `sync.Mutex`) to `Agent`, storing process handle, PGID, port, start time, alive state, and a `64 KiB` capped log buffer (`stdout` + `stderr`).
- Add 3 new endpoints on `:8080`:
  - `POST /services`: Accepts `{"name", "port", "language", "code", "command", "workdir"}`. Starts a detached process (`cmd.Start()`, `Setpgid: true`) **without** killing its process group on HTTP return. If `port > 0`, polls `127.0.0.1:<port>` for up to `3s` (also detecting immediate crash/exit so syntax errors fail fast with stderr logs!).
  - `GET /services`: Returns list of tracked services (`name`, `port`, `pid`, `status`, `started_at`, `logs`).
  - `DELETE /services?name=<name>`: Kills `-pgid` via `syscall.SIGKILL` and removes the service.
- Update `reapOrphansIfIdle()` so it never interferes with tracked background services (`len(a.services) == 0` check or direct `cmd.Wait()` goroutine per service).

#### [MODIFY] [main_test.go](file:///home/zeeshan/Projects/StrataVM/cmd/guest-agent/main_test.go)
- Add test starting a real Python `http.server` via `POST /services`, verifying `GET /services` reports it running, verifying HTTP requests reach the bound port, and stopping it cleanly via `DELETE /services`.

---

### 2. Sandbox Manager EventBus & Service Proxying

#### [MODIFY] [manager.go](file:///home/zeeshan/Projects/StrataVM/sandbox/manager.go)
- Add `EngineEvent` struct (`timestamp`, `type`, `sandbox_id`, `message`, `meta`) and lightweight pub/sub methods on `Manager`:
  ```go
  func (m *Manager) SubscribeEvents() (chan EngineEvent, func())
  func (m *Manager) emit(eventType, sandboxID, message string, meta map[string]any)
  ```
- Emit real-time granular progress events during `Create`, `Exec`, `SetInternet`, `StartService`, `StopService`, and `Destroy`:
  - `rootfs_cloning` → `tap_created` → `vm_booting` → `vm_ready` (with `boot_time_ms`)
  - `exec_started` → `exec_finished` (with `exit_code`, `duration_ms`)
  - `service_started` (with `port`, `preview_url`) / `service_stopped`
  - `internet_toggled` / `vm_destroyed`
- Add `StartService`, `ListServices`, `StopService`, and `SandboxIP(id string) (string, error)` to `Service` interface and `Manager`.

---

### 3. Go Fiber WebSocket Hub & Preview Reverse Proxy

#### [MODIFY] [go.mod](file:///home/zeeshan/Projects/StrataVM/go.mod)
- Add `github.com/gofiber/contrib/websocket v1.3.2` (already in your local Go module cache; `go get` adds its checksum cleanly).

#### [MODIFY] [server.go](file:///home/zeeshan/Projects/StrataVM/api/server.go)
- **WebSocket endpoint (`GET /ws/events`):**
  - Uses `github.com/gofiber/contrib/websocket` to subscribe to `s.svc.SubscribeEvents()`, send an initial `connected` snapshot (`health` + active `sandboxes`), and push every `EngineEvent` JSON frame live to connected browsers (with ping keepalive and clean disconnect unsubscribe).
- **Service management endpoints:**
  - `POST /api/sandboxes/:id/services`
  - `GET /api/sandboxes/:id/services`
  - `DELETE /api/sandboxes/:id/services/:name`
- **File download endpoint (`GET /api/sandboxes/:id/files/download?path=...`):**
  - Reads the file via `s.svc.ReadFile(...)`, decodes `Base64` if binary (or UTF-8 `Content`), sets `Content-Disposition: attachment; filename="<basename>"` and appropriate MIME type, and streams the raw file bytes so browser downloads work cleanly for both text and binary artifacts.
- **Live HTTP Preview Reverse Proxy (`ALL /preview/:id/:port` and `ALL /preview/:id/:port/*`):**
  - Looks up sandbox IP via `s.svc.SandboxIP(id)`, validates `port` (`1024–65535` and `!= 8080` so `guest-agent` itself isn't exposed via preview!), and forwards the request via Fiber's `proxy.Do(c, targetURL)` to `http://<vm_ip>:<port>/<subpath>`.

#### [MODIFY] [server_test.go](file:///home/zeeshan/Projects/StrataVM/api/server_test.go)
- Update `mockSandboxService` for the new `Service` methods and add unit tests for `/api/sandboxes/:id/services` and `/preview/:id/:port` (verifying port `8080` is blocked and valid ports proxy cleanly).

---

### 4. SvelteKit Streaming Agent & Live UI

#### [MODIFY] [strata.ts](file:///home/zeeshan/Projects/StrataVM/web/src/lib/strata.ts)
- Add `ServiceInfo`, `EngineEvent`, `startService`, `listServices`, `stopService`, `getPreviewUrl(id, port)`, `getFileDownloadUrl(id, filePath)`, and `getEventsWsUrl()` helpers.

#### [MODIFY] [+server.ts](file:///home/zeeshan/Projects/StrataVM/web/src/routes/api/agent/+server.ts)
- Add **`start_web_server`** tool declaration (`name`, `port`, `language`, `code`) so Gemini can build and launch live web apps inside the microVM and hand the user a working preview URL.
- Switch `POST /api/agent` response to a streaming `ReadableStream` (`Content-Type: text/event-stream`), emitting live SSE frames:
  - `status` (e.g. `"Booting Firecracker microVM..."`, `"Gemini thinking (turn 1)..."`)
  - `sandbox` (emitted immediately after boot with `boot_time_ms`)
  - `tool_start` (emitted **before** executing code so the step card + live spinner appears immediately)
  - `tool_result` (updates that exact step card with `stdout`, `stderr`, `exit_code`, `duration_ms`)
  - `service_started` (emits `{name, port, preview_url}`)
  - `done` (emits final `answer`, `files`, `services`) / `error`

#### [MODIFY] [+page.svelte](file:///home/zeeshan/Projects/StrataVM/web/src/routes/+page.svelte)
- **Live Engine Activity Stream (WebSocket):** Connects to `ws://localhost:8090/ws/events` with a green `"WS Live"` indicator and collapsible live event feed showing millisecond-by-millisecond microVM boot, exec, and service events.
- **Streaming Agent Progress:** Reads the SSE stream from `POST /api/agent` using `fetch` + `ReadableStream` reader—displays a live pulsing status ticker (`"Booting microVM..."` → `"Turn 1: Gemini writing code..."` → `"Executing Python in sb-xxxx..."`) and renders each tool card live as it executes.
- **Rich `/workspace` SVG/Image Viewer & 1-Click File Downloads:**
  - `.svg` files render visually via safe `data:image/svg+xml` `<img>` tags (preventing SVG script execution) with a **Preview / Source** toggle and an **Expand** option; `.png`/`.jpg`/`.jpeg`/`.webp`/`.gif` render from their `base64` payloads.
  - Add a **Download** button on every file row in `/workspace Files` and in the file preview header pointing to `/strata-api/sandboxes/:id/files/download?path=...` so any generated JSON, CSV, Python script, SVG, or PNG downloads in one click.
- **Live Services & Inline Preview Panel:**
  - Sidebar lists active background web servers for the selected VM with **"Open Tab"** (`http://localhost:8090/preview/:id/:port/`), **"Inline Preview"** (opens an embedded `<iframe>` right in the Studio!), **"Logs"**, and **"Stop"** buttons.
  - Add a **1-click Gemini preset**: *"Build a clean interactive HTML/JS + Python web app (e.g., Live Task Tracker) listening on port 3000 and launch it with start_web_server"*.
  - Add a **1-click REPL preset**: *"Start Live Web Server (Port 3000)"* using the new service endpoint.

---

## Verification Plan

### Automated Tests
```bash
go vet ./...
go build -o ./strata .
CGO_ENABLED=0 go build -ldflags="-s -w" -o ./bin/guest-agent ./cmd/guest-agent
go test -race -v ./...
npm --prefix web run check && npm --prefix web run build
```

### Manual Verification (Live Hackathon Demo Check)
1. Rebuild `./data/base-rootfs.ext4` once with the new `guest-agent`:
   ```bash
   sudo ./scripts/image_management/build_ai_rootfs.sh
   ```
2. Restart the Go Fiber daemon:
   ```bash
   sudo ./strata serve --port 8090
   ```
3. Open `http://localhost:5173`, verify the green **`WS Live`** badge in the header, boot a microVM and watch the live boot stages stream in real time, then run the **"Build a Live Web App on Port 3000"** Gemini preset and watch steps stream live until the **Inline Preview / Open Tab** button loads the live app served from inside the Firecracker microVM.
