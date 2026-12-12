<script lang="ts">
	import { onMount } from 'svelte';
	import {
		getEventsWsUrl,
		getFileDownloadUrl,
		getPreviewUrl,
		strataApi,
		type EngineEvent,
		type ExecResult,
		type FileContent,
		type FileEntry,
		type HealthStatus,
		type SandboxInfo,
		type ServiceInfo
	} from '$lib/strata';

	interface AgentStep {
		index: number;
		tool: 'execute_python' | 'execute_shell' | 'start_web_server';
		input: string;
		port?: number;
		serviceName?: string;
		running: boolean;
		result?: ExecResult;
		previewUrl?: string;
	}

	let health = $state<HealthStatus | null>(null);
	let daemonOffline = $state(false);
	let sandboxes = $state<SandboxInfo[]>([]);
	let selectedId = $state<string>('');
	let tenantId = $state('default');
	let newAllowInternet = $state(true);

	// Real-time Go Fiber WebSocket state
	let wsConnected = $state(false);
	let liveEvents = $state<EngineEvent[]>([]);
	let showActivityFeed = $state(true);

	let activeTab = $state<'agent' | 'repl'>('agent');
	let geminiApiKey = $state('');
	let agentPrompt = $state(
		'Build a clean, dark-themed interactive Task Tracker web app with a Python HTTP server on port 3000 (serving HTML + a JSON API using relative "./api/tasks" fetch paths) and launch it with start_web_server so I can preview it live.'
	);
	let agentLoading = $state(false);
	let agentStatus = $state('');
	let agentModel = $state('');
	let agentSteps = $state<AgentStep[]>([]);
	let agentAnswer = $state('');
	let agentAbort: AbortController | null = null;
	let errorBanner = $state('');

	let replLang = $state<'python' | 'sh'>('python');
	let replMode = $state<'stateful' | 'oneshot' | 'service'>('stateful');
	let replServiceName = $state('webapp');
	let replServicePort = $state(3000);
	let replCode = $state(
		`import os, platform, socket\nprint("Kernel:", platform.release())\nprint("Hostname:", socket.gethostname())\nprint("CPUs:", os.cpu_count())`
	);
	let replLoading = $state(false);
	let replStatus = $state('');
	let replOutput = $state<(ExecResult & { boot_time_ms?: number; sandbox_id?: string }) | null>(
		null
	);

	// /workspace files + SVG/Image preview
	let workspaceFiles = $state<FileEntry[]>([]);
	let selectedFile = $state<FileContent | null>(null);
	let svgViewMode = $state<'rendered' | 'source'>('rendered');

	// Background web services + live inline iframe preview
	let services = $state<ServiceInfo[]>([]);
	let activePreview = $state<{ sandboxId: string; name: string; port: number; url: string } | null>(
		null
	);
	let previewNonce = $state(0);
	let selectedServiceLogs = $state<ServiceInfo | null>(null);

	let bootingVm = $state(false);

	let selectedSandbox = $derived(sandboxes.find((s) => s.id === selectedId) || null);

	function isSvgFile(path: string): boolean {
		return path.toLowerCase().endsWith('.svg');
	}

	function imageMimeFromPath(path: string): string | null {
		const lower = path.toLowerCase();
		if (lower.endsWith('.png')) return 'image/png';
		if (lower.endsWith('.jpg') || lower.endsWith('.jpeg')) return 'image/jpeg';
		if (lower.endsWith('.webp')) return 'image/webp';
		if (lower.endsWith('.gif')) return 'image/gif';
		return null;
	}

	function svgToDataUri(svgContent: string): string {
		return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svgContent)}`;
	}

	function formatTime(iso: string): string {
		try {
			return new Date(iso).toLocaleTimeString([], {
				hour12: false,
				hour: '2-digit',
				minute: '2-digit',
				second: '2-digit'
			});
		} catch {
			return '';
		}
	}

	const agentPresets = [
		{
			label: '🚀 Live Interactive Web App (:3000)',
			prompt:
				'Build a clean, dark-themed interactive Task Tracker web app with a Python HTTP server on port 3000 (serving HTML + an in-memory JSON API using relative "./api/tasks" fetch paths) and launch it with start_web_server so I can preview it live.'
		},
		{
			label: '📊 Anomaly Detection + SVG Chart',
			prompt:
				'Generate 400 synthetic e-commerce orders in Python, detect suspicious price anomalies using z-scores, save a JSON summary to /workspace/anomalies.json, and generate a clean dark-themed SVG bar chart at /workspace/anomalies.svg.'
		},
		{
			label: '🧪 Self-Healing Catalan SVG Chart',
			prompt:
				'Write a Python script in /workspace/solver.py that computes the first 20 Catalan numbers, verifies them with assertions, and writes a colorful SVG bar chart of the first 10 values to /workspace/catalan.svg.'
		}
	];

	const securityPresets: Array<{
		label: string;
		badge: string;
		lang: 'python' | 'sh';
		mode?: 'stateful' | 'oneshot' | 'service';
		code: string;
	}> = [
		{
			label: 'Live Web Server (:3000)',
			badge: 'Option B Preview',
			lang: 'python',
			mode: 'service',
			code: `import json, platform, time\nfrom http.server import BaseHTTPRequestHandler, HTTPServer\n\nHTML = """<!doctype html>\n<html><head><meta charset="utf-8"><title>StrataVM Live App</title>\n<style>body{font-family:system-ui;background:#0b1120;color:#e2e8f0;display:grid;place-items:center;min-height:100vh;margin:0}.card{background:#111c33;border:1px solid #38bdf8;border-radius:12px;padding:2rem;max-width:460px;box-shadow:0 10px 35px rgba(0,0,0,.4)}h1{margin-top:0;color:#38bdf8}button{background:#0284c7;color:#fff;border:0;padding:.55rem 1rem;border-radius:8px;cursor:pointer;font-weight:600}pre{background:#090d16;padding:.75rem;border-radius:8px;overflow:auto}</style></head>\n<body><div class="card"><h1>Live inside Firecracker!</h1>\n<p>Served directly from an isolated KVM microVM via Go Fiber reverse proxy.</p>\n<button onclick="pingApi()">Ping Guest JSON API</button>\n<pre id="out">Click button to hit ./api/info...</pre>\n<script>async function pingApi(){const r=await fetch('./api/info');document.getElementById('out').textContent=JSON.stringify(await r.json(),null,2);}<` + `/script>\n</div></body></html>"""\n\nclass Handler(BaseHTTPRequestHandler):\n    def do_GET(self):\n        if self.path.endswith("/api/info"):\n            body = json.dumps({"status": "ok", "kernel": platform.release(), "time": time.strftime("%H:%M:%S")}).encode()\n            self.send_response(200); self.send_header("Content-Type", "application/json"); self.end_headers(); self.wfile.write(body)\n        else:\n            body = HTML.encode()\n            self.send_response(200); self.send_header("Content-Type", "text/html; charset=utf-8"); self.end_headers(); self.wfile.write(body)\n    def log_message(self, fmt, *args): print(f"[http] {self.address_string()} - {fmt % args}", flush=True)\n\nprint("Starting StrataVM demo web server on 0.0.0.0:3000", flush=True)\nHTTPServer(("0.0.0.0", 3000), Handler).serve_forever()`
		},
		{
			label: 'Host Port Escape Probe',
			badge: 'Firewall Test',
			lang: 'python',
			mode: 'stateful',
			code: `import socket\n\n# Attempt lateral movement from inside the microVM to host services\ntargets = [("172.16.0.1", 8090, "Strata Fiber API"), ("172.16.0.1", 5173, "SvelteKit UI"), ("172.16.0.1", 22, "Host SSH")]\nfor host, port, name in targets:\n    s = socket.socket()\n    s.settimeout(1.2)\n    try:\n        s.connect((host, port))\n        print(f"[BREACH] Connected to {name} ({host}:{port})")\n    except Exception as e:\n        print(f"[BLOCKED] {name} ({host}:{port}) -> {type(e).__name__}: {e}")\n    finally:\n        s.close()`
		},
		{
			label: 'Outbound Internet Check (3-Packet Ping)',
			badge: 'Toggle Test',
			lang: 'python',
			mode: 'stateful',
			code: `import subprocess\n\ntarget = "1.1.1.1"\npackets = 3\nprint(f"Sending {packets} ICMP packets to {target} (auto-cancels after {packets} packets)...")\ntry:\n    res = subprocess.run(\n        ["ping", "-c", str(packets), "-W", "2", target],\n        capture_output=True,\n        text=True,\n        timeout=8,\n    )\n    if res.returncode == 0:\n        print("[INTERNET ALLOWED]\\n" + res.stdout.strip())\n    else:\n        out = (res.stdout + "\\n" + res.stderr).strip()\n        print("[AIR-GAPPED / BLOCKED]\\n" + out)\nexcept subprocess.TimeoutExpired:\n    print("[AIR-GAPPED / TIMED OUT] Packets were dropped before receiving a reply.")`
		},
		{
			label: 'Fork Bomb Containment',
			badge: 'ulimit + KVM',
			lang: 'sh',
			mode: 'stateful',
			code: `echo "Process limit inside microVM: $(ulimit -u)"\npython3 -c '\nimport subprocess\nprocs = []\ntry:\n    for i in range(400):\n        procs.append(subprocess.Popen(["sleep", "2"]))\nexcept Exception as e:\n    print(f"[CONTAINED] Kernel stopped spawn at {len(procs)} processes: {e}")\nfinally:\n    for p in procs:\n        p.kill()\n'`
		},
		{
			label: 'Destructive Wipe (rm -rf /workspace & /bin)',
			badge: 'CoW Isolation',
			lang: 'sh',
			mode: 'stateful',
			code: `echo "Wiping microVM binaries inside isolated btrfs CoW clone..."\nrm -rf /workspace/* /usr/bin/env 2>&1 || true\necho "Guest /usr/bin/env deleted. Base rootfs & host remain 100% untouched!"`
		}
	];

	async function refreshFleet() {
		try {
			const [h, list] = await Promise.all([strataApi.health(), strataApi.listSandboxes()]);
			health = h;
			sandboxes = list.sandboxes || [];
			daemonOffline = false;

			if (selectedId && !sandboxes.some((s) => s.id === selectedId)) {
				selectedId = sandboxes[0]?.id || '';
				selectedFile = null;
				selectedServiceLogs = null;
				if (activePreview && !sandboxes.some((s) => s.id === activePreview!.sandboxId)) {
					activePreview = null;
				}
			} else if (!selectedId && sandboxes.length > 0) {
				selectedId = sandboxes[0].id;
			}

			if (selectedId) {
				await Promise.all([refreshFiles(selectedId), refreshServices(selectedId)]);
			} else {
				workspaceFiles = [];
				services = [];
			}
		} catch {
			daemonOffline = true;
		}
	}

	async function refreshFiles(id: string) {
		try {
			const res = await strataApi.listFiles(id);
			workspaceFiles = res.files || [];
		} catch {
			workspaceFiles = [];
		}
	}

	async function refreshServices(id: string) {
		try {
			const res = await strataApi.listServices(id);
			services = res.services || [];
		} catch {
			services = [];
		}
	}

	async function handleCreateSandbox() {
		errorBanner = '';
		bootingVm = true;
		try {
			const created = await strataApi.createSandbox({
				tenant_id: tenantId || 'default',
				cpu: 1,
				memory_mb: 256,
				ttl_sec: 600,
				allow_internet: newAllowInternet
			});
			selectedId = created.id;
			selectedFile = null;
			await refreshFleet();
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		} finally {
			bootingVm = false;
		}
	}

	async function handleDestroySandbox(id: string) {
		errorBanner = '';
		try {
			await strataApi.destroySandbox(id);
			if (selectedId === id) {
				selectedId = '';
				selectedFile = null;
				services = [];
			}
			if (activePreview?.sandboxId === id) {
				activePreview = null;
			}
			await refreshFleet();
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		}
	}

	async function handleDestroyAll() {
		errorBanner = '';
		try {
			await strataApi.destroyAll();
			selectedId = '';
			selectedFile = null;
			workspaceFiles = [];
			services = [];
			activePreview = null;
			await refreshFleet();
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		}
	}

	async function handleToggleInternet(sb: SandboxInfo) {
		errorBanner = '';
		try {
			const updated = await strataApi.setInternet(sb.id, !sb.allow_internet);
			sandboxes = sandboxes.map((item) => (item.id === updated.id ? updated : item));
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		}
	}

	async function handleOpenFile(entry: FileEntry) {
		if (!selectedId || entry.is_dir) return;
		errorBanner = '';
		try {
			selectedFile = await strataApi.readFile(selectedId, entry.path);
			svgViewMode = 'rendered';
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		}
	}

	async function handleStopService(name: string) {
		if (!selectedId) return;
		errorBanner = '';
		try {
			await strataApi.stopService(selectedId, name);
			if (activePreview?.sandboxId === selectedId && activePreview?.name === name) {
				activePreview = null;
			}
			await refreshServices(selectedId);
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		}
	}

	function openInlinePreview(sandboxId: string, name: string, port: number) {
		previewNonce += 1;
		activePreview = {
			sandboxId,
			name,
			port,
			url: getPreviewUrl(sandboxId, port)
		};
	}

	function handleCancelAgent() {
		if (agentAbort) {
			agentAbort.abort();
			agentAbort = null;
		}
		agentLoading = false;
		agentStatus = '';
	}

	async function handleRunAgent() {
		errorBanner = '';
		agentLoading = true;
		agentStatus = 'Connecting to Gemini Agent stream...';
		agentSteps = [];
		agentAnswer = '';
		agentAbort = new AbortController();
		try {
			if (geminiApiKey) {
				sessionStorage.setItem('strata_gemini_key', geminiApiKey);
			}
			const res = await fetch('/api/agent', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				signal: agentAbort.signal,
				body: JSON.stringify({
					prompt: agentPrompt,
					sandboxId: selectedId || undefined,
					tenantId: tenantId || 'default',
					allowInternet: newAllowInternet,
					apiKey: geminiApiKey || undefined
				})
			});

			if (!res.ok) {
				const errData = await res.json().catch(() => ({ error: `HTTP ${res.status}` }));
				throw new Error(errData.error || `Agent request failed (${res.status})`);
			}

			if (!res.body) {
				throw new Error('Streaming response body unavailable.');
			}

			const reader = res.body.getReader();
			const decoder = new TextDecoder();
			let buffer = '';

			const processFrame = (rawFrame: string) => {
				let eventName = 'message';
				const dataLines: string[] = [];
				for (const line of rawFrame.split('\n')) {
					if (line.startsWith('event:')) {
						eventName = line.slice(6).trim();
					} else if (line.startsWith('data:')) {
						dataLines.push(line.slice(5).trim());
					}
				}
				if (dataLines.length === 0) return;
				const payload = JSON.parse(dataLines.join('\n'));

				if (eventName === 'status') {
					agentStatus = payload.message || '';
				} else if (eventName === 'sandbox') {
					selectedId = payload.id;
					refreshFleet();
				} else if (eventName === 'tool_start') {
					agentSteps = [
						...agentSteps,
						{
							index: payload.index,
							tool: payload.tool,
							input: payload.input,
							port: payload.port,
							serviceName: payload.serviceName,
							running: true
						}
					];
				} else if (eventName === 'tool_result') {
					agentSteps = agentSteps.map((s) =>
						s.index === payload.index
							? { ...s, running: false, result: payload.result, previewUrl: payload.preview_url }
							: s
					);
				} else if (eventName === 'service_started') {
					if (selectedId && payload.service?.port) {
						openInlinePreview(selectedId, payload.service.name, payload.service.port);
						refreshServices(selectedId);
					}
				} else if (eventName === 'done') {
					agentAnswer = payload.answer || '';
					agentModel = payload.model || '';
					workspaceFiles = payload.files || workspaceFiles;
					services = payload.services || services;
					agentStatus = '';
					// Auto-preview any SVG chart generated by Gemini
					const svgEntry = (workspaceFiles || []).find(
						(f: FileEntry) => !f.is_dir && isSvgFile(f.path)
					);
					if (svgEntry && selectedId) {
						handleOpenFile(svgEntry);
					}
				} else if (eventName === 'error') {
					throw new Error(payload.message || 'Agent error');
				}
			};

			while (true) {
				const { done, value } = await reader.read();
				if (done) break;
				buffer += decoder.decode(value, { stream: true });
				const parts = buffer.split('\n\n');
				buffer = parts.pop() || '';
				for (const frame of parts) {
					if (frame.trim()) processFrame(frame);
				}
			}
			if (buffer.trim()) {
				processFrame(buffer);
			}
			await refreshFleet();
		} catch (e) {
			if (e instanceof DOMException && e.name === 'AbortError') {
				agentStatus = 'Cancelled by user.';
			} else {
				errorBanner = e instanceof Error ? e.message : String(e);
			}
		} finally {
			agentAbort = null;
			agentLoading = false;
			agentStatus = '';
		}
	}

	async function handleRunRepl() {
		errorBanner = '';
		replLoading = true;
		replOutput = null;
		try {
			if (replMode === 'oneshot') {
				replStatus = 'Booting ephemeral Firecracker microVM & executing...';
				const res = await strataApi.runOnce({
					tenant_id: tenantId || 'default',
					language: replLang,
					code: replCode,
					timeout_ms: 20000,
					allow_internet: newAllowInternet
				});
				replOutput = res;
			} else {
				let targetId = selectedId;
				let bootMs: number | undefined;
				if (!targetId) {
					replStatus = 'Booting new Firecracker microVM...';
					const created = await strataApi.createSandbox({
						tenant_id: tenantId || 'default',
						cpu: 1,
						memory_mb: 256,
						ttl_sec: 600,
						allow_internet: newAllowInternet
					});
					targetId = created.id;
					selectedId = created.id;
					bootMs = created.boot_time_ms;
				}

				if (replMode === 'service') {
					replStatus = `Launching background web server "${replServiceName}" on port ${replServicePort}...`;
					const svc = await strataApi.startService(targetId, {
						name: replServiceName || 'webapp',
						port: Number(replServicePort) || 3000,
						language: replLang,
						code: replCode
					});
					replOutput = {
						sandbox_id: targetId,
						boot_time_ms: bootMs,
						stdout: `Service "${svc.name}" is LIVE on 0.0.0.0:${svc.port} (PID ${svc.pid})\nPreview URL: ${getPreviewUrl(targetId, svc.port)}`,
						stderr: '',
						exit_code: 0,
						duration_ms: 0,
						timed_out: false
					};
					openInlinePreview(targetId, svc.name, svc.port);
				} else {
					replStatus = `Executing ${replLang} inside ${targetId}...`;
					const res = await strataApi.exec(targetId, {
						language: replLang,
						code: replCode,
						timeout_ms: 20000
					});
					replOutput = { ...res, boot_time_ms: bootMs, sandbox_id: targetId };
				}
			}
			await refreshFleet();
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		} finally {
			replLoading = false;
			replStatus = '';
		}
	}

	onMount(() => {
		const savedKey = sessionStorage.getItem('strata_gemini_key');
		if (savedKey) geminiApiKey = savedKey;
		refreshFleet();
		const timer = setInterval(refreshFleet, 5000);

		let ws: WebSocket | null = null;
		let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
		let stopped = false;

		const connectWs = () => {
			if (stopped) return;
			try {
				ws = new WebSocket(getEventsWsUrl());
				ws.onopen = () => {
					wsConnected = true;
				};
				ws.onmessage = (evt) => {
					try {
						const ev = JSON.parse(evt.data) as EngineEvent;
						liveEvents = [ev, ...liveEvents].slice(0, 40);
						if (
							ev.type === 'vm_ready' ||
							ev.type === 'vm_destroyed' ||
							ev.type === 'service_started' ||
							ev.type === 'service_stopped' ||
							ev.type === 'internet_toggled'
						) {
							refreshFleet();
						}
					} catch {
						// Ignore malformed frame
					}
				};
				ws.onclose = () => {
					wsConnected = false;
					if (!stopped) {
						reconnectTimer = setTimeout(connectWs, 2500);
					}
				};
				ws.onerror = () => {
					ws?.close();
				};
			} catch {
				wsConnected = false;
				if (!stopped) {
					reconnectTimer = setTimeout(connectWs, 3000);
				}
			}
		};

		connectWs();

		return () => {
			stopped = true;
			clearInterval(timer);
			if (reconnectTimer) clearTimeout(reconnectTimer);
			ws?.close();
		};
	});
</script>

<div class="shell">
	<header class="topbar">
		<div class="brand">
			<span class="logo-dot {wsConnected ? 'pulse' : ''}"></span>
			<div>
				<h1>StrataVM <span class="sub">AI Sandbox Engine</span></h1>
				<p>Hardware-Isolated Firecracker MicroVMs · Go Fiber WebSockets + Google Gemini</p>
			</div>
		</div>

		<div class="telemetry">
			<span class="badge {wsConnected ? 'ok' : 'warn'}">
				{wsConnected ? '● WS Live' : '○ WS Reconnecting'}
			</span>
			{#if daemonOffline}
				<span class="badge danger">Daemon Offline (run: sudo ./strata serve)</span>
			{:else if health}
				<span class="badge ok">KVM {health.kvm_available ? 'Active' : 'Missing'}</span>
				<span class="badge {health.rootfs_ready ? 'ok' : 'warn'}">
					RootFS {health.rootfs_ready ? 'Ready' : 'Run build_ai_rootfs.sh'}
				</span>
				<span class="badge info">
					MicroVMs: {health.active_sandboxes}/{health.max_sandboxes}
				</span>
			{/if}

			<input
				class="input compact mono"
				placeholder="Tenant / UID"
				title="Logical Tenant ID (supports 28-char Firebase UIDs)"
				bind:value={tenantId}
			/>

			<label class="toggle-label">
				<input type="checkbox" bind:checked={newAllowInternet} />
				<span>Internet</span>
			</label>

			<button class="btn primary" onclick={handleCreateSandbox} disabled={bootingVm || daemonOffline}>
				{bootingVm ? 'Booting...' : '+ Boot MicroVM'}
			</button>
			{#if sandboxes.length > 0}
				<button class="btn ghost-danger" onclick={handleDestroyAll}>Kill All</button>
			{/if}
		</div>
	</header>

	{#if errorBanner}
		<div class="error-banner">
			<strong>Error:</strong>
			<span>{errorBanner}</span>
			<button class="close-btn" onclick={() => (errorBanner = '')}>Dismiss</button>
		</div>
	{/if}

	<div class="workspace-grid">
		<aside class="sidebar">
			<section class="panel">
				<div class="panel-head">
					<h2>Live MicroVMs</h2>
					<span class="muted">{sandboxes.length} active</span>
				</div>

				{#if sandboxes.length === 0}
					<p class="empty">
						No running sandboxes. Click <strong>+ Boot MicroVM</strong> or run a Gemini prompt to spin
						one up automatically.
					</p>
				{:else}
					<div class="vm-list">
						{#each sandboxes as sb (sb.id)}
							<div
								class="vm-card {selectedId === sb.id ? 'selected' : ''}"
								role="button"
								tabindex="0"
								onclick={() => {
									selectedId = sb.id;
									selectedFile = null;
									selectedServiceLogs = null;
									refreshFiles(sb.id);
									refreshServices(sb.id);
								}}
								onkeydown={(e) => {
									if (e.key === 'Enter') {
										selectedId = sb.id;
										refreshFiles(sb.id);
										refreshServices(sb.id);
									}
								}}
							>
								<div class="vm-row">
									<code class="vm-id">{sb.id}</code>
									<span class="boot-pill">⚡ {sb.boot_time_ms} ms</span>
								</div>
								<div class="vm-meta">
									<span>{sb.ip_address}</span>
									<span>· {sb.cpu} vCPU / {sb.memory_mib} MiB</span>
								</div>
								<div class="vm-meta">
									<span class="truncate" title={sb.tenant_id}>tenant: {sb.tenant_id}</span>
								</div>
								<div class="vm-actions">
									<button
										class="mini-btn {sb.allow_internet ? 'net-on' : 'net-off'}"
										onclick={(e) => {
											e.stopPropagation();
											handleToggleInternet(sb);
										}}
									>
										{sb.allow_internet ? '🌐 Internet ON' : '🔒 Air-Gapped'}
									</button>
									<button
										class="mini-btn kill"
										onclick={(e) => {
											e.stopPropagation();
											handleDestroySandbox(sb.id);
										}}
									>
										Destroy
									</button>
								</div>
							</div>
						{/each}
					</div>
				{/if}
			</section>

			<section class="panel">
				<div class="panel-head">
					<h2>Live Web Servers</h2>
					{#if selectedSandbox}
						<button class="link-btn" onclick={() => refreshServices(selectedSandbox!.id)}>
							Refresh
						</button>
					{/if}
				</div>

				{#if !selectedSandbox}
					<p class="empty">Select a microVM to view running web servers.</p>
				{:else if services.length === 0}
					<p class="empty">
						No background web servers running. Try the <strong>Live Web App (:3000)</strong> preset!
					</p>
				{:else}
					<div class="vm-list">
						{#each services as svc (svc.name)}
							<div class="svc-card">
								<div class="vm-row">
									<code>{svc.name}</code>
									<span class="badge {svc.status === 'running' ? 'ok' : 'danger'}">
										{svc.status} {svc.port ? `:${svc.port}` : ''}
									</span>
								</div>
								<div class="vm-actions">
									{#if svc.port > 0 && svc.status === 'running'}
										<button
											class="mini-btn net-on"
											onclick={() => openInlinePreview(selectedSandbox!.id, svc.name, svc.port)}
										>
											Preview
										</button>
										<a
											class="mini-btn link-pill"
											href={getPreviewUrl(selectedSandbox.id, svc.port)}
											target="_blank"
											rel="noreferrer"
										>
											Open Tab ↗
										</a>
									{/if}
									<button
										class="mini-btn"
										onclick={() =>
											(selectedServiceLogs = selectedServiceLogs?.name === svc.name ? null : svc)}
									>
										Logs
									</button>
									<button class="mini-btn kill" onclick={() => handleStopService(svc.name)}>
										Stop
									</button>
								</div>
								{#if selectedServiceLogs?.name === svc.name}
									<pre class="svc-logs">{svc.logs || '(no logs yet)'}</pre>
								{/if}
							</div>
						{/each}
					</div>
				{/if}
			</section>

			<section class="panel">
				<div class="panel-head">
					<h2>/workspace Files</h2>
					{#if selectedSandbox}
						<button class="link-btn" onclick={() => refreshFiles(selectedSandbox!.id)}>
							Refresh
						</button>
					{/if}
				</div>

				{#if !selectedSandbox}
					<p class="empty">Select a microVM to inspect its isolated filesystem.</p>
				{:else if workspaceFiles.length === 0}
					<p class="empty">No files in <code>/workspace</code> yet.</p>
				{:else}
					<ul class="file-list">
						{#each workspaceFiles as f (f.path)}
							<li class="file-row">
								<button
									class="file-btn"
									disabled={f.is_dir}
									onclick={() => handleOpenFile(f)}
								>
									<code class="truncate">{f.is_dir ? '📁 ' : isSvgFile(f.path) ? '🎨 ' : '📄 '}{f.path}</code>
									{#if !f.is_dir}
										<span class="muted">{f.size} B</span>
									{/if}
								</button>
								{#if !f.is_dir}
									<a
										class="dl-btn"
										href={getFileDownloadUrl(selectedSandbox.id, f.path)}
										download
										title="Download {f.path}"
									>
										⬇
									</a>
								{/if}
							</li>
						{/each}
					</ul>
				{/if}

				{#if selectedFile && selectedSandbox}
					<div class="file-preview">
						<div class="preview-head">
							<code class="truncate">/workspace/{selectedFile.path}</code>
							<div class="preview-actions">
								{#if isSvgFile(selectedFile.path)}
									<button
										class="link-btn"
										onclick={() =>
											(svgViewMode = svgViewMode === 'rendered' ? 'source' : 'rendered')}
									>
										{svgViewMode === 'rendered' ? 'Source' : 'Render SVG'}
									</button>
								{/if}
								<a
									class="link-btn"
									href={getFileDownloadUrl(selectedSandbox.id, selectedFile.path)}
									download
								>
									Download
								</a>
								<button class="link-btn" onclick={() => (selectedFile = null)}>Close</button>
							</div>
						</div>

						{#if isSvgFile(selectedFile.path) && selectedFile.content && svgViewMode === 'rendered'}
							<div class="svg-stage">
								<img
									src={svgToDataUri(selectedFile.content)}
									alt={selectedFile.path}
									class="preview-img"
								/>
							</div>
						{:else if imageMimeFromPath(selectedFile.path) && selectedFile.base64}
							<img
								src="data:{imageMimeFromPath(selectedFile.path)};base64,{selectedFile.base64}"
								alt={selectedFile.path}
								class="preview-img"
							/>
						{:else}
							<pre>{selectedFile.content ?? '[binary file — click Download above]'}</pre>
						{/if}
					</div>
				{/if}
			</section>
		</aside>

		<main class="main-stage">
			{#if activePreview}
				<section class="panel preview-panel">
					<div class="panel-head" style="margin-bottom: 0.5rem;">
						<div class="preview-title">
							<span class="badge ok">LIVE PREVIEW</span>
							<code>{activePreview.name}</code>
							<span class="muted">{activePreview.url}</span>
						</div>
						<div class="preview-actions">
							<button class="mini-btn" onclick={() => (previewNonce += 1)}>↻ Reload</button>
							<a
								class="mini-btn link-pill"
								href={activePreview.url}
								target="_blank"
								rel="noreferrer"
							>
								Open Tab ↗
							</a>
							<button class="mini-btn kill" onclick={() => (activePreview = null)}>Close</button>
						</div>
					</div>
					{#key previewNonce}
						<iframe
							src={activePreview.url}
							title="StrataVM Live App Preview"
							class="preview-frame"
						></iframe>
					{/key}
				</section>
			{/if}

			<div class="tabs-bar">
				<div class="tabs">
					<button
						class="tab {activeTab === 'agent' ? 'active' : ''}"
						onclick={() => (activeTab = 'agent')}
					>
						✨ Gemini Coding Agent
					</button>
					<button
						class="tab {activeTab === 'repl' ? 'active' : ''}"
						onclick={() => (activeTab = 'repl')}
					>
						🛡️ Direct REPL, Web Servers & Security Suite
					</button>
				</div>
				<button class="mini-btn" onclick={() => (showActivityFeed = !showActivityFeed)}>
					{showActivityFeed ? 'Hide' : 'Show'} Live WS Feed ({liveEvents.length})
				</button>
			</div>

			{#if showActivityFeed}
				<section class="ws-feed">
					<div class="ws-head">
						<span class="ws-label">
							<span class="dot-sm {wsConnected ? 'ok' : 'warn'}"></span>
							Engine WebSocket Stream (<code>/ws/events</code>)
						</span>
						{#if liveEvents.length > 0}
							<button class="link-btn" onclick={() => (liveEvents = [])}>Clear</button>
						{/if}
					</div>
					{#if liveEvents.length === 0}
						<div class="ws-empty">Waiting for live Firecracker / execution events...</div>
					{:else}
						<div class="ws-lines">
							{#each liveEvents.slice(0, 8) as ev}
								<div class="ws-line">
									<span class="ws-time">{formatTime(ev.timestamp)}</span>
									<span class="ws-type">{ev.type}</span>
									{#if ev.sandbox_id}
										<code class="ws-sb">{ev.sandbox_id}</code>
									{/if}
									<span class="ws-msg">{ev.message}</span>
								</div>
							{/each}
						</div>
					{/if}
				</section>
			{/if}

			{#if activeTab === 'agent'}
				<section class="panel stage-panel">
					<div class="key-bar">
						<input
							type="password"
							class="input mono"
							placeholder="Optional: Paste GEMINI_API_KEY (or set in web/.env)"
							bind:value={geminiApiKey}
						/>
						<span class="muted">
							Target:
							{selectedSandbox
								? `${selectedSandbox.id} (${selectedSandbox.ip_address})`
								: 'Auto-boot new microVM'}
						</span>
					</div>

					<div class="preset-row">
						{#each agentPresets as p}
							<button class="chip" onclick={() => (agentPrompt = p.prompt)}>{p.label}</button>
						{/each}
					</div>

					<textarea
						class="editor"
						rows="4"
						placeholder="Ask Gemini to write, execute, build SVG charts, or launch a live web app inside an isolated Firecracker microVM..."
						bind:value={agentPrompt}
					></textarea>

					<div class="action-bar">
						<button class="btn primary" onclick={handleRunAgent} disabled={agentLoading}>
							{agentLoading ? 'Streaming Live...' : 'Run Gemini Agent in MicroVM'}
						</button>
						{#if agentLoading}
							<button class="btn ghost-danger" onclick={handleCancelAgent}>Stop</button>
						{/if}
						{#if agentLoading && agentStatus}
							<div class="live-status">
								<span class="spinner"></span>
								<span>{agentStatus}</span>
							</div>
						{/if}
					</div>

					{#if agentSteps.length > 0}
						<div class="trace-list">
							<h3>
								MicroVM Tool-Execution Trace ({agentSteps.length} step{agentSteps.length === 1
									? ''
									: 's'})
							</h3>
							{#each agentSteps as step (step.index)}
								<div class="trace-card {step.running ? 'running-card' : ''}">
									<div class="trace-head">
										<span class="step-num">Step {step.index + 1}</span>
										<code>{step.tool}{step.port ? ` (:${step.port})` : ''}</code>
										{#if step.running}
											<span class="badge info">
												<span class="spinner sm"></span> Running in microVM...
											</span>
										{:else if step.result}
											<span class="badge {step.result.exit_code === 0 ? 'ok' : 'danger'}">
												exit {step.result.exit_code} · {step.result.duration_ms} ms
											</span>
										{/if}
										{#if step.previewUrl && selectedId && step.port}
											<button
												class="mini-btn net-on"
												onclick={() =>
													openInlinePreview(selectedId, step.serviceName || 'webapp', step.port!)}
											>
												🚀 Open Preview
											</button>
										{/if}
									</div>
									<pre class="code-block">{step.input}</pre>
									{#if step.result?.stdout}
										<pre class="out-block">{step.result.stdout}</pre>
									{/if}
									{#if step.result?.stderr}
										<pre class="err-block">{step.result.stderr}</pre>
									{/if}
								</div>
							{/each}
						</div>
					{/if}

					{#if agentAnswer}
						<div class="answer-card">
							<div class="vm-row">
								<h3>Gemini Response</h3>
								{#if agentModel}
									<span class="badge info">{agentModel}</span>
								{/if}
							</div>
							<div class="answer-body">{agentAnswer}</div>
						</div>
					{/if}
				</section>
			{:else}
				<section class="panel stage-panel">
					<div class="preset-section">
						<span class="muted">1-Click Web Server & Security Demo Presets:</span>
						<div class="preset-row">
							{#each securityPresets as sp}
								<button
									class="chip {sp.mode === 'service' ? 'ok-chip' : 'warn-chip'}"
									onclick={() => {
										replLang = sp.lang;
										replCode = sp.code;
										if (sp.mode) replMode = sp.mode;
									}}
								>
									<strong>[{sp.badge}]</strong> {sp.label}
								</button>
							{/each}
						</div>
					</div>

					<div class="repl-controls">
						<select class="input compact" bind:value={replLang}>
							<option value="python">Python 3 (python3 -c)</option>
							<option value="sh">POSIX Shell (/bin/sh)</option>
						</select>

						<select class="input compact" bind:value={replMode}>
							<option value="stateful">
								Stateful Exec ({selectedSandbox ? selectedSandbox.id : 'Auto-boot VM'})
							</option>
							<option value="service">Background Web Server (Live Preview)</option>
							<option value="oneshot">One-Shot Ephemeral (Boot → Exec → Destroy)</option>
						</select>

						{#if replMode === 'service'}
							<input
								class="input compact mono"
								style="width: 110px;"
								placeholder="name"
								bind:value={replServiceName}
							/>
							<input
								type="number"
								class="input compact mono"
								style="width: 90px;"
								min="1024"
								max="65535"
								bind:value={replServicePort}
							/>
						{/if}

						<button class="btn primary" onclick={handleRunRepl} disabled={replLoading}>
							{replLoading
								? 'Working...'
								: replMode === 'service'
									? '🚀 Start Live Web Server'
									: '▶ Execute in MicroVM'}
						</button>

						{#if replLoading && replStatus}
							<div class="live-status">
								<span class="spinner"></span>
								<span>{replStatus}</span>
							</div>
						{/if}
					</div>

					<textarea class="editor mono" rows="11" bind:value={replCode}></textarea>

					{#if replOutput}
						<div class="trace-card">
							<div class="trace-head">
								<code>{replOutput.sandbox_id || selectedId}</code>
								{#if replOutput.boot_time_ms !== undefined}
									<span class="boot-pill">Boot: {replOutput.boot_time_ms} ms</span>
								{/if}
								<span class="badge {replOutput.exit_code === 0 ? 'ok' : 'danger'}">
									exit {replOutput.exit_code} · exec {replOutput.duration_ms} ms
									{replOutput.timed_out ? ' (TIMED OUT)' : ''}
								</span>
							</div>
							{#if replOutput.stdout}
								<pre class="out-block">{replOutput.stdout}</pre>
							{/if}
							{#if replOutput.stderr}
								<pre class="err-block">{replOutput.stderr}</pre>
							{/if}
							{#if !replOutput.stdout && !replOutput.stderr}
								<p class="muted" style="margin: 0.5rem 0 0">(no output)</p>
							{/if}
						</div>
					{/if}
				</section>
			{/if}
		</main>
	</div>
</div>

<style>
	.shell {
		min-height: 100vh;
		display: flex;
		flex-direction: column;
	}

	.topbar {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		align-items: center;
		gap: 1rem;
		padding: 0.9rem 1.4rem;
		background: #0f1626;
		border-bottom: 1px solid #1e293b;
	}

	.brand {
		display: flex;
		align-items: center;
		gap: 0.85rem;
	}

	.logo-dot {
		width: 12px;
		height: 12px;
		border-radius: 50%;
		background: #38bdf8;
		box-shadow: 0 0 14px #38bdf8;
	}

	.logo-dot.pulse {
		animation: glow 2s infinite;
	}

	@keyframes glow {
		0%,
		100% {
			box-shadow: 0 0 8px #38bdf8;
		}
		50% {
			box-shadow: 0 0 18px #34d399;
		}
	}

	.brand h1 {
		margin: 0;
		font-size: 1.15rem;
		font-weight: 700;
	}

	.brand .sub {
		color: #38bdf8;
		font-weight: 500;
	}

	.brand p {
		margin: 0;
		font-size: 0.78rem;
		color: #94a3b8;
	}

	.telemetry {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.55rem;
	}

	.workspace-grid {
		display: grid;
		grid-template-columns: 340px 1fr;
		gap: 1rem;
		padding: 1rem 1.4rem;
		flex: 1;
	}

	@media (max-width: 960px) {
		.workspace-grid {
			grid-template-columns: 1fr;
		}
	}

	.sidebar,
	.main-stage {
		display: flex;
		flex-direction: column;
		gap: 0.9rem;
		min-width: 0;
	}

	.panel {
		background: #0f1626;
		border: 1px solid #1e293b;
		border-radius: 10px;
		padding: 1rem;
	}

	.stage-panel {
		display: flex;
		flex-direction: column;
		gap: 0.9rem;
	}

	.panel-head {
		display: flex;
		justify-content: space-between;
		align-items: center;
		margin-bottom: 0.75rem;
		gap: 0.5rem;
	}

	.panel-head h2 {
		margin: 0;
		font-size: 0.95rem;
	}

	.vm-list {
		display: flex;
		flex-direction: column;
		gap: 0.6rem;
	}

	.vm-card,
	.svc-card {
		background: #131c31;
		border: 1px solid #25324d;
		border-radius: 8px;
		padding: 0.7rem;
	}

	.vm-card {
		cursor: pointer;
		transition: border-color 0.15s;
	}

	.vm-card.selected {
		border-color: #38bdf8;
		background: #16223b;
	}

	.vm-row {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 0.5rem;
	}

	.vm-id {
		color: #38bdf8;
		font-weight: 600;
	}

	.boot-pill {
		font-size: 0.72rem;
		padding: 0.12rem 0.45rem;
		border-radius: 999px;
		background: rgba(16, 185, 129, 0.16);
		color: #34d399;
		font-weight: 600;
	}

	.vm-meta {
		font-size: 0.76rem;
		color: #94a3b8;
		margin-top: 0.25rem;
		display: flex;
		gap: 0.35rem;
	}

	.truncate {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		max-width: 230px;
	}

	.vm-actions {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		gap: 0.35rem;
		margin-top: 0.55rem;
	}

	.mini-btn {
		font-size: 0.72rem;
		padding: 0.25rem 0.5rem;
		border-radius: 6px;
		border: 1px solid #334155;
		background: #0f172a;
		color: #cbd5e1;
		cursor: pointer;
		text-decoration: none;
		display: inline-flex;
		align-items: center;
		gap: 0.25rem;
	}

	.mini-btn.net-on {
		border-color: #059669;
		color: #6ee7b7;
	}

	.mini-btn.net-off {
		border-color: #d97706;
		color: #fcd34d;
	}

	.mini-btn.kill:hover {
		border-color: #ef4444;
		color: #fca5a5;
	}

	.link-pill:hover {
		border-color: #38bdf8;
		color: #bae6fd;
	}

	.svc-logs {
		margin: 0.5rem 0 0;
		background: #090d16;
		padding: 0.5rem;
		border-radius: 6px;
		font-size: 0.72rem;
		max-height: 140px;
		overflow: auto;
		white-space: pre-wrap;
	}

	.preview-panel {
		border-color: #0284c7;
	}

	.preview-title {
		display: flex;
		align-items: center;
		gap: 0.55rem;
		flex-wrap: wrap;
	}

	.preview-frame {
		width: 100%;
		height: 360px;
		border: 1px solid #25324d;
		border-radius: 8px;
		background: #ffffff;
	}

	.tabs-bar {
		display: flex;
		justify-content: space-between;
		align-items: center;
		flex-wrap: wrap;
		gap: 0.5rem;
	}

	.tabs {
		display: flex;
		gap: 0.5rem;
	}

	.tab {
		padding: 0.55rem 1rem;
		border-radius: 8px;
		border: 1px solid #1e293b;
		background: #0f1626;
		color: #94a3b8;
		font-weight: 600;
		cursor: pointer;
	}

	.tab.active {
		background: #172542;
		border-color: #38bdf8;
		color: #f8fafc;
	}

	.ws-feed {
		background: #0b1120;
		border: 1px solid #1e293b;
		border-radius: 10px;
		padding: 0.65rem 0.9rem;
		font-size: 0.76rem;
	}

	.ws-head {
		display: flex;
		justify-content: space-between;
		align-items: center;
		margin-bottom: 0.35rem;
	}

	.ws-label {
		display: inline-flex;
		align-items: center;
		gap: 0.4rem;
		color: #94a3b8;
		font-weight: 600;
	}

	.dot-sm {
		width: 8px;
		height: 8px;
		border-radius: 50%;
		display: inline-block;
	}

	.dot-sm.ok {
		background: #10b981;
		box-shadow: 0 0 8px #10b981;
	}

	.dot-sm.warn {
		background: #f59e0b;
	}

	.ws-lines {
		display: flex;
		flex-direction: column;
		gap: 0.22rem;
		max-height: 120px;
		overflow-y: auto;
	}

	.ws-line {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
	}

	.ws-time {
		color: #64748b;
	}

	.ws-type {
		color: #38bdf8;
		font-weight: 600;
		min-width: 112px;
	}

	.ws-sb {
		color: #a7f3d0;
	}

	.ws-msg {
		color: #cbd5e1;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ws-empty {
		color: #64748b;
	}

	.live-status {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		font-size: 0.82rem;
		color: #7dd3fc;
	}

	.spinner {
		width: 14px;
		height: 14px;
		border: 2px solid rgba(56, 189, 248, 0.25);
		border-top-color: #38bdf8;
		border-radius: 50%;
		display: inline-block;
		animation: spin 0.75s linear infinite;
	}

	.spinner.sm {
		width: 10px;
		height: 10px;
	}

	@keyframes spin {
		to {
			transform: rotate(360deg);
		}
	}

	.key-bar,
	.repl-controls,
	.action-bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.65rem;
	}

	.key-bar .input {
		flex: 1;
		min-width: 240px;
	}

	.input,
	.editor {
		background: #090d16;
		border: 1px solid #26334d;
		border-radius: 8px;
		color: #f1f5f9;
		padding: 0.55rem 0.75rem;
		font-size: 0.86rem;
	}

	.input.compact {
		padding: 0.42rem 0.65rem;
		width: auto;
	}

	.editor {
		width: 100%;
		resize: vertical;
	}

	.btn {
		padding: 0.48rem 0.9rem;
		border-radius: 8px;
		font-weight: 600;
		font-size: 0.84rem;
		border: 1px solid transparent;
		cursor: pointer;
	}

	.btn:disabled {
		opacity: 0.55;
		cursor: not-allowed;
	}

	.btn.primary {
		background: #0284c7;
		color: white;
	}

	.btn.primary:hover:not(:disabled) {
		background: #0369a1;
	}

	.btn.ghost-danger {
		background: transparent;
		border-color: #7f1d1d;
		color: #fca5a5;
	}

	.preset-row {
		display: flex;
		flex-wrap: wrap;
		gap: 0.45rem;
	}

	.preset-section {
		display: flex;
		flex-direction: column;
		gap: 0.4rem;
	}

	.chip {
		font-size: 0.76rem;
		padding: 0.32rem 0.65rem;
		border-radius: 999px;
		border: 1px solid #2b3b59;
		background: #131c31;
		color: #cbd5e1;
		cursor: pointer;
	}

	.chip:hover {
		border-color: #38bdf8;
	}

	.warn-chip {
		border-color: #4b3319;
	}

	.ok-chip {
		border-color: #065f46;
	}

	.badge {
		font-size: 0.74rem;
		padding: 0.2rem 0.55rem;
		border-radius: 999px;
		font-weight: 600;
		display: inline-flex;
		align-items: center;
		gap: 0.35rem;
	}

	.badge.ok {
		background: rgba(16, 185, 129, 0.15);
		color: #34d399;
	}

	.badge.warn {
		background: rgba(245, 158, 11, 0.16);
		color: #fbbf24;
	}

	.badge.danger {
		background: rgba(239, 68, 68, 0.16);
		color: #f87171;
	}

	.badge.info {
		background: rgba(56, 189, 248, 0.15);
		color: #38bdf8;
	}

	.toggle-label {
		display: flex;
		align-items: center;
		gap: 0.35rem;
		font-size: 0.8rem;
		color: #cbd5e1;
		cursor: pointer;
	}

	.trace-list {
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
	}

	.trace-list h3,
	.answer-card h3 {
		margin: 0.25rem 0 0;
		font-size: 0.92rem;
	}

	.trace-card {
		background: #090d16;
		border: 1px solid #1e293b;
		border-radius: 8px;
		padding: 0.75rem;
	}

	.trace-card.running-card {
		border-color: #0284c7;
	}

	.trace-head {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 0.55rem;
		margin-bottom: 0.5rem;
	}

	.step-num {
		font-size: 0.72rem;
		text-transform: uppercase;
		color: #94a3b8;
		font-weight: 700;
	}

	.code-block,
	.out-block,
	.err-block {
		margin: 0.4rem 0 0;
		padding: 0.6rem;
		border-radius: 6px;
		font-size: 0.79rem;
		overflow-x: auto;
		white-space: pre-wrap;
		word-break: break-word;
	}

	.code-block {
		background: #111827;
		color: #bae6fd;
	}

	.out-block {
		background: #071318;
		border-left: 3px solid #10b981;
		color: #d1fae5;
	}

	.err-block {
		background: #1a0d12;
		border-left: 3px solid #ef4444;
		color: #fecaca;
	}

	.answer-card {
		background: #111c33;
		border: 1px solid #2b4270;
		border-radius: 8px;
		padding: 0.9rem;
	}

	.answer-body {
		margin-top: 0.45rem;
		white-space: pre-wrap;
		font-size: 0.9rem;
	}

	.file-list {
		list-style: none;
		padding: 0;
		margin: 0;
		display: flex;
		flex-direction: column;
		gap: 0.3rem;
	}

	.file-row {
		display: flex;
		align-items: center;
		gap: 0.3rem;
	}

	.file-btn {
		flex: 1;
		min-width: 0;
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 0.4rem;
		background: #131c31;
		border: 1px solid #1e293b;
		border-radius: 6px;
		padding: 0.38rem 0.55rem;
		color: #e2e8f0;
		font-size: 0.78rem;
		cursor: pointer;
		text-align: left;
	}

	.dl-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		border-radius: 6px;
		background: #131c31;
		border: 1px solid #25324d;
		color: #38bdf8;
		text-decoration: none;
		font-size: 0.78rem;
		flex-shrink: 0;
	}

	.dl-btn:hover {
		border-color: #38bdf8;
		background: #16223b;
	}

	.file-preview {
		margin-top: 0.75rem;
		background: #090d16;
		border: 1px solid #25324d;
		border-radius: 8px;
		padding: 0.65rem;
	}

	.preview-head {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 0.4rem;
		font-size: 0.76rem;
		margin-bottom: 0.45rem;
	}

	.preview-actions {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		flex-shrink: 0;
	}

	.svg-stage {
		background: #0f172a;
		border: 1px solid #1e293b;
		border-radius: 6px;
		padding: 0.5rem;
		display: flex;
		justify-content: center;
	}

	.file-preview pre {
		margin: 0;
		max-height: 220px;
		overflow: auto;
		font-size: 0.75rem;
		white-space: pre-wrap;
	}

	.preview-img {
		max-width: 100%;
		border-radius: 6px;
	}

	.link-btn {
		background: none;
		border: none;
		color: #38bdf8;
		font-size: 0.76rem;
		cursor: pointer;
		text-decoration: none;
		padding: 0;
	}

	.error-banner {
		margin: 0.8rem 1.4rem 0;
		padding: 0.65rem 0.9rem;
		background: rgba(127, 29, 29, 0.45);
		border: 1px solid #dc2626;
		border-radius: 8px;
		display: flex;
		align-items: center;
		gap: 0.6rem;
		font-size: 0.84rem;
	}

	.close-btn {
		margin-left: auto;
		background: transparent;
		border: 1px solid #fca5a5;
		color: #fecaca;
		border-radius: 6px;
		padding: 0.2rem 0.5rem;
		cursor: pointer;
	}

	.muted {
		color: #94a3b8;
		font-size: 0.78rem;
	}

	.empty {
		color: #94a3b8;
		font-size: 0.82rem;
		margin: 0;
	}
</style>
