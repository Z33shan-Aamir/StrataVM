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
		'Build a clean, dark-themed interactive Task Tracker web app with a Python HTTP server on port 3000 (serving HTML + an in-memory JSON API using relative "./api/tasks" fetch paths) and launch it with start_web_server so I can preview it live.'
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

	let avgBootMs = $derived.by(() => {
		if (sandboxes.length === 0) return null;
		const total = sandboxes.reduce((acc, s) => acc + (s.boot_time_ms || 0), 0);
		return Math.round(total / sandboxes.length);
	});

	let airGappedCount = $derived(sandboxes.filter((s) => !s.allow_internet).length);
	let fleetUtilizationPct = $derived(
		health && health.max_sandboxes > 0
			? Math.min(100, Math.round((health.active_sandboxes / health.max_sandboxes) * 100))
			: 0
	);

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
			label: 'Live Web App (:3000)',
			tag: 'Preview',
			prompt:
				'Build a clean, dark-themed interactive Task Tracker web app with a Python HTTP server on port 3000 (serving HTML + an in-memory JSON API using relative "./api/tasks" fetch paths) and launch it with start_web_server so I can preview it live.'
		},
		{
			label: 'Anomaly Detection + SVG',
			tag: 'Data',
			prompt:
				'Generate 400 synthetic e-commerce orders in Python, detect suspicious price anomalies using z-scores, save a JSON summary to /workspace/anomalies.json, and generate a clean dark-themed SVG bar chart at /workspace/anomalies.svg.'
		},
		{
			label: 'Catalan Benchmark + SVG',
			tag: 'Verify',
			prompt:
				'Write a Python script in /workspace/solver.py that computes the first 20 Catalan numbers, verifies them with assertions, and writes a crisp dark-themed SVG bar chart of the first 10 values to /workspace/catalan.svg.'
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
			badge: 'Preview',
			lang: 'python',
			mode: 'service',
			code: `import json, platform, time\nfrom http.server import BaseHTTPRequestHandler, HTTPServer\n\nHTML = """<!doctype html>\n<html><head><meta charset="utf-8"><title>StrataVM Live App</title>\n<style>body{font-family:system-ui;background:#09090B;color:#f4f4f5;display:grid;place-items:center;min-height:100vh;margin:0}.card{background:#121215;border:1px solid rgba(255,255,255,.12);border-radius:14px;padding:2rem;max-width:460px;box-shadow:0 16px 40px rgba(0,0,0,.5)}h1{margin-top:0;font-size:1.35rem;letter-spacing:-0.02em}p{color:#a1a1aa;font-size:.9rem}button{background:#fafafa;color:#09090b;border:0;padding:.55rem 1rem;border-radius:8px;cursor:pointer;font-weight:600}pre{background:#09090b;border:1px solid rgba(255,255,255,.08);padding:.75rem;border-radius:8px;overflow:auto;color:#34d399;font-size:.82rem}</style></head>\n<body><div class="card"><h1>Live inside Firecracker KVM</h1>\n<p>Served directly from an isolated Linux microVM via Go Fiber reverse proxy.</p>\n<button onclick="pingApi()">Ping Guest JSON API</button>\n<pre id="out">Click button to call ./api/info...</pre>\n<script>async function pingApi(){const r=await fetch('./api/info');document.getElementById('out').textContent=JSON.stringify(await r.json(),null,2);}<` + `/script>\n</div></body></html>"""\n\nclass Handler(BaseHTTPRequestHandler):\n    def do_GET(self):\n        if self.path.endswith("/api/info"):\n            body = json.dumps({"status": "ok", "kernel": platform.release(), "time": time.strftime("%H:%M:%S")}).encode()\n            self.send_response(200); self.send_header("Content-Type", "application/json"); self.end_headers(); self.wfile.write(body)\n        else:\n            body = HTML.encode()\n            self.send_response(200); self.send_header("Content-Type", "text/html; charset=utf-8"); self.end_headers(); self.wfile.write(body)\n    def log_message(self, fmt, *args): print(f"[http] {self.address_string()} - {fmt % args}", flush=True)\n\nprint("Starting StrataVM demo web server on 0.0.0.0:3000", flush=True)\nHTTPServer(("0.0.0.0", 3000), Handler).serve_forever()`
		},
		{
			label: 'Host Port Escape Probe',
			badge: 'Firewall',
			lang: 'python',
			mode: 'stateful',
			code: `import socket\n\n# Attempt lateral movement from inside the microVM to host services\ntargets = [("172.16.0.1", 8090, "Strata Fiber API"), ("172.16.0.1", 5173, "SvelteKit UI"), ("172.16.0.1", 22, "Host SSH")]\nfor host, port, name in targets:\n    s = socket.socket()\n    s.settimeout(1.2)\n    try:\n        s.connect((host, port))\n        print(f"[BREACH] Connected to {name} ({host}:{port})")\n    except Exception as e:\n        print(f"[BLOCKED] {name} ({host}:{port}) -> {type(e).__name__}: {e}")\n    finally:\n        s.close()`
		},
		{
			label: 'Outbound Internet (3-Packet Ping)',
			badge: 'Air-Gap',
			lang: 'python',
			mode: 'stateful',
			code: `import subprocess\n\ntarget = "1.1.1.1"\npackets = 3\nprint(f"Sending {packets} ICMP packets to {target} (auto-cancels after {packets} packets)...")\ntry:\n    res = subprocess.run(\n        ["ping", "-c", str(packets), "-W", "2", target],\n        capture_output=True,\n        text=True,\n        timeout=8,\n    )\n    if res.returncode == 0:\n        print("[INTERNET ALLOWED]\\n" + res.stdout.strip())\n    else:\n        out = (res.stdout + "\\n" + res.stderr).strip()\n        print("[AIR-GAPPED / BLOCKED]\\n" + out)\nexcept subprocess.TimeoutExpired:\n    print("[AIR-GAPPED / TIMED OUT] Packets were dropped before receiving a reply.")`
		},
		{
			label: 'Fork Bomb Containment',
			badge: 'ulimit',
			lang: 'sh',
			mode: 'stateful',
			code: `echo "Process limit inside microVM: $(ulimit -u)"\npython3 -c '\nimport subprocess\nprocs = []\ntry:\n    for i in range(400):\n        procs.append(subprocess.Popen(["sleep", "2"]))\nexcept Exception as e:\n    print(f"[CONTAINED] Kernel stopped spawn at {len(procs)} processes: {e}")\nfinally:\n    for p in procs:\n        p.kill()\n'`
		},
		{
			label: 'Destructive Wipe (rm -rf)',
			badge: 'CoW',
			lang: 'sh',
			mode: 'stateful',
			code: `echo "Wiping microVM binaries inside isolated btrfs CoW clone..."\nrm -rf /workspace/* /usr/bin/env 2>&1 || true\necho "Guest /usr/bin/env deleted. Base rootfs & host remain 100% untouched!"`
		}
	];

	function jumpToStudio(tab: 'agent' | 'repl', presetIdx?: number) {
		activeTab = tab;
		if (tab === 'repl' && presetIdx !== undefined && securityPresets[presetIdx]) {
			const sp = securityPresets[presetIdx];
			replLang = sp.lang;
			replCode = sp.code;
			if (sp.mode) replMode = sp.mode;
		}
		if (tab === 'agent' && presetIdx !== undefined && agentPresets[presetIdx]) {
			agentPrompt = agentPresets[presetIdx].prompt;
		}
		document.getElementById('studio')?.scrollIntoView({ behavior: 'smooth' });
	}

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

<!-- Floating Glassmorphic Navigation Bar -->
<header class="sticky top-3 z-40 mx-auto max-w-[1440px] px-4 sm:px-6">
	<nav class="glass-nav flex flex-col gap-2.5 rounded-2xl px-4 py-2.5 sm:flex-row sm:flex-wrap sm:items-center sm:justify-between">
		<div class="flex items-center justify-between gap-3 sm:justify-start">
			<div class="flex items-center gap-3">
				<div
					class="flex h-8 w-8 items-center justify-center rounded-lg border border-white/10 bg-zinc-900 shadow-inner"
				>
					<span
						class="h-2.5 w-2.5 rounded-full {wsConnected
							? 'bg-emerald-400 live-dot'
							: 'bg-amber-400'}"
					></span>
				</div>
				<div class="flex items-baseline gap-2.5">
					<span class="text-sm font-bold tracking-[-0.03em] text-zinc-100">StrataVM</span>
					<span
						class="hidden rounded-md border border-white/[0.08] bg-white/[0.03] px-1.5 py-0.5 font-mono text-[10px] font-medium text-zinc-400 sm:inline"
					>
						FIRECRACKER · KVM
					</span>
				</div>
				<div class="ml-2 hidden items-center gap-1 md:flex">
					<a
						href="#overview"
						class="rounded-lg px-2.5 py-1 text-xs font-medium text-zinc-400 transition-colors hover:bg-white/[0.05] hover:text-zinc-100"
					>
						Overview
					</a>
					<a
						href="#studio"
						class="rounded-lg px-2.5 py-1 text-xs font-medium text-zinc-400 transition-colors hover:bg-white/[0.05] hover:text-zinc-100"
					>
						Studio
					</a>
				</div>
			</div>

			<span
				class="inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 font-mono text-[10px] font-medium sm:hidden {wsConnected
					? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
					: 'border-amber-500/25 bg-amber-500/10 text-amber-300'}"
			>
				<span class="h-1.5 w-1.5 rounded-full {wsConnected ? 'bg-emerald-400' : 'bg-amber-400'}"></span>
				{wsConnected ? 'WS LIVE' : 'OFFLINE'}
			</span>
		</div>

		<div class="flex flex-wrap items-center justify-between gap-2 sm:justify-end">
			<span
				class="hidden items-center gap-1.5 rounded-full border px-2.5 py-1 font-mono text-[11px] font-medium sm:inline-flex {wsConnected
					? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
					: 'border-amber-500/25 bg-amber-500/10 text-amber-300'}"
			>
				<span class="h-1.5 w-1.5 rounded-full {wsConnected ? 'bg-emerald-400' : 'bg-amber-400'}"></span>
				{wsConnected ? 'WS LIVE' : 'RECONNECTING'}
			</span>

			<div
				class="hidden items-center gap-1.5 rounded-lg border border-white/[0.08] bg-[#09090B]/80 px-2.5 py-1 sm:flex"
			>
				<span class="font-mono text-[10px] uppercase tracking-wider text-zinc-500">tenant</span>
				<input
					class="w-24 bg-transparent font-mono text-xs text-zinc-200 outline-none placeholder:text-zinc-600"
					placeholder="default"
					title="Logical Tenant ID (supports 28-char Firebase UIDs)"
					bind:value={tenantId}
				/>
			</div>

			<label
				class="tactile-btn flex cursor-pointer items-center gap-1.5 rounded-lg border border-white/[0.08] bg-white/[0.03] px-2.5 py-1.5 text-xs font-medium text-zinc-300 hover:border-white/15"
			>
				<input
					type="checkbox"
					class="h-3.5 w-3.5 accent-emerald-400"
					bind:checked={newAllowInternet}
				/>
				<span>Internet</span>
			</label>

			<div class="flex items-center gap-2">
				<button
					class="tactile-btn inline-flex items-center gap-1.5 rounded-lg bg-zinc-100 px-3.5 py-1.5 text-xs font-semibold text-zinc-950 shadow-sm hover:bg-white disabled:cursor-not-allowed disabled:opacity-50"
					onclick={handleCreateSandbox}
					disabled={bootingVm || daemonOffline}
				>
					{#if bootingVm}
						<span class="spin-ring h-3 w-3 rounded-full border-2 border-zinc-400 border-t-zinc-950"></span>
						Booting...
					{:else}
						+ Boot MicroVM
					{/if}
				</button>

				{#if sandboxes.length > 0}
					<button
						class="tactile-btn rounded-lg border border-red-500/25 bg-red-500/10 px-2.5 py-1.5 text-xs font-medium text-red-300 hover:border-red-500/45 hover:bg-red-500/20"
						onclick={handleDestroyAll}
					>
						Kill All
					</button>
				{/if}
			</div>
		</div>
	</nav>
</header>

<div class="mx-auto max-w-[1440px] space-y-6 px-4 pb-12 pt-6 sm:px-6">
	{#if daemonOffline}
		<div
			class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-red-500/35 bg-red-950/60 px-4 py-3 text-xs text-red-100 sm:text-sm"
		>
			<div class="flex items-center gap-2.5">
				<span class="h-2 w-2 shrink-0 rounded-full bg-red-400"></span>
				<span>
					<strong>StrataVM daemon offline.</strong> Start it in your terminal with
					<code class="rounded bg-black/50 px-1.5 py-0.5 text-xs text-red-100">sudo ./strata serve --port 8090</code>
				</span>
			</div>
			<button
				class="tactile-btn rounded-lg border border-red-400/35 px-2.5 py-1 text-xs font-medium text-red-100 hover:bg-red-500/25"
				onclick={refreshFleet}
			>
				Retry
			</button>
		</div>
	{/if}

	{#if errorBanner}
		<div
			class="stagger-in flex items-center justify-between gap-3 rounded-xl border border-red-500/30 bg-red-950/50 px-4 py-3 text-xs text-red-200"
		>
			<div><strong class="font-semibold text-red-100">Error:</strong> {errorBanner}</div>
			<button
				class="tactile-btn rounded-md border border-red-400/30 px-2.5 py-1 text-[11px] font-medium hover:bg-red-500/20"
				onclick={() => (errorBanner = '')}
			>
				Dismiss
			</button>
		</div>
	{/if}

	<!-- Asymmetric Bento-Grid Hero & Interactive Live Telemetry -->
	<section id="overview" class="grid grid-cols-1 gap-4 lg:grid-cols-12">
		<!-- Focal Hero Bento Card -->
		<div
			class="bento-card stagger-in relative overflow-hidden rounded-2xl p-6 sm:p-7 lg:col-span-7"
			style="--delay: 0ms;"
		>
			<div
				aria-hidden="true"
				class="pointer-events-none absolute -right-20 -top-24 h-64 w-64 rounded-full opacity-35 blur-3xl"
				style="background: radial-gradient(circle, rgba(56,189,248,0.4) 0%, transparent 70%);"
			></div>

			<div class="relative z-10 flex h-full flex-col justify-between gap-6">
				<div class="space-y-3">
					<div class="flex flex-wrap items-center gap-2">
						<span
							class="inline-flex items-center gap-1.5 rounded-full border border-sky-400/25 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[11px] font-medium text-sky-300"
						>
							KVM MICROVM ISOLATION
						</span>
						<span
							class="rounded-full border border-white/[0.08] bg-white/[0.03] px-2.5 py-0.5 font-mono text-[11px] text-zinc-400"
						>
							btrfs CoW &lt;1ms clone
						</span>
					</div>

					<h1
						class="max-w-xl text-3xl font-extrabold tracking-[-0.04em] text-zinc-50 sm:text-[2.35rem] sm:leading-[1.08]"
					>
						Disposable Linux microVMs for autonomous AI agents.
					</h1>

					<p class="max-w-xl text-sm leading-relaxed text-zinc-400">
						Boot real Firecracker kernels in ~200ms, let Gemini write and run untrusted Python or
						live web servers inside hardware-isolated sandboxes, and flip network access live with
						zero risk to your host.
					</p>
				</div>

				<div class="flex flex-wrap items-center gap-2.5">
					<button
						class="tactile-btn rounded-xl bg-zinc-100 px-4 py-2 text-xs font-semibold text-zinc-950 shadow-sm hover:bg-white"
						onclick={() => jumpToStudio('agent', 0)}
					>
						Build Live Web App →
					</button>
					<button
						class="tactile-btn rounded-xl border border-white/[0.1] bg-white/[0.04] px-4 py-2 text-xs font-medium text-zinc-200 hover:border-white/20 hover:bg-white/[0.08]"
						onclick={() => jumpToStudio('repl', 1)}
					>
						Run Security Torture Tests
					</button>
					<button
						class="tactile-btn rounded-xl border border-white/[0.08] bg-transparent px-3.5 py-2 font-mono text-xs text-zinc-400 hover:border-white/15 hover:text-zinc-200"
						onclick={() => jumpToStudio('agent', 1)}
					>
						SVG Data Demo
					</button>
				</div>
			</div>
		</div>

		<!-- Asymmetric Interactive Metric Bento Stack -->
		<div class="grid grid-cols-2 gap-4 lg:col-span-5">
			<!-- Metric 1: Wide Active Fleet Card -->
			<div
				class="bento-card bento-card-interactive stagger-in col-span-2 rounded-2xl p-5"
				style="--delay: 70ms;"
			>
				<div class="flex flex-wrap items-start justify-between gap-2">
					<div>
						<span class="whitespace-nowrap font-mono text-[11px] uppercase tracking-wider text-zinc-500">
							Active MicroVM Fleet
						</span>
						<div class="mt-1.5 flex items-baseline gap-2">
							<span class="font-mono text-3xl font-semibold tracking-tight text-zinc-50">
								{health ? health.active_sandboxes : sandboxes.length}
							</span>
							<span class="font-mono text-sm text-zinc-500">
								/ {health ? health.max_sandboxes : 10} slots
							</span>
						</div>
					</div>

					<div class="flex flex-wrap gap-1.5">
						<span
							class="rounded-md border px-2 py-0.5 font-mono text-[10px] font-medium {health?.kvm_available
								? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
								: 'border-white/[0.08] bg-white/[0.03] text-zinc-400'}"
						>
							/dev/kvm {health ? (health.kvm_available ? 'OK' : 'NO') : '—'}
						</span>
						<span
							class="rounded-md border px-2 py-0.5 font-mono text-[10px] font-medium {!health
								? 'border-white/[0.08] bg-white/[0.03] text-zinc-400'
								: health.rootfs_ready
									? 'border-sky-500/25 bg-sky-500/10 text-sky-300'
									: 'border-amber-500/25 bg-amber-500/10 text-amber-300'}"
						>
							rootfs {!health ? '—' : health.rootfs_ready ? 'READY' : 'MISSING'}
						</span>
					</div>
				</div>

				<div class="mt-4 space-y-1.5">
					<div class="h-1.5 w-full overflow-hidden rounded-full bg-white/[0.06]">
						<div
							class="h-full rounded-full bg-gradient-to-r from-sky-400 to-emerald-400 transition-all duration-500"
							style="width: {Math.max(fleetUtilizationPct, sandboxes.length > 0 ? 10 : 0)}%;"
						></div>
					</div>
					<div class="flex items-center justify-between font-mono text-[11px] text-zinc-500">
						<span>{health?.bridge || 'br-strata'} · {health?.subnet || '172.16.0.1/16'}</span>
						<span>{fleetUtilizationPct}% capacity</span>
					</div>
				</div>
			</div>

			<!-- Metric 2: Boot Latency -->
			<div
				class="bento-card bento-card-interactive stagger-in rounded-2xl p-5"
				style="--delay: 140ms;"
			>
				<span class="font-mono text-[11px] uppercase tracking-wider text-zinc-500">
					Avg Cold Boot
				</span>
				<div class="mt-2 flex items-baseline gap-1.5">
					<span class="font-mono text-2xl font-semibold tracking-tight text-emerald-300">
						{avgBootMs !== null ? `${avgBootMs}` : '—'}
					</span>
					<span class="font-mono text-xs text-zinc-500">ms</span>
				</div>
				<p class="mt-2 font-mono text-[11px] text-zinc-500">
					{avgBootMs !== null ? 'Linux 4.14 + guest-agent' : 'Boot a VM to measure'}
				</p>
			</div>

			<!-- Metric 3: Network Boundary -->
			<div
				class="bento-card bento-card-interactive stagger-in rounded-2xl p-5"
				style="--delay: 200ms;"
			>
				<span class="font-mono text-[11px] uppercase tracking-wider text-zinc-500">
					Host Firewall
				</span>
				<div class="mt-2 flex items-baseline gap-1.5">
					<span class="font-mono text-2xl font-semibold tracking-tight text-zinc-100">
						STRATA
					</span>
					<span class="rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] text-emerald-300">
						DROP
					</span>
				</div>
				<p class="mt-2 font-mono text-[11px] text-zinc-500">
					{airGappedCount} air-gapped · L2 isolated
				</p>
			</div>
		</div>
	</section>

	<!-- Asymmetric Studio Workspace -->
	<section id="studio" class="grid grid-cols-1 gap-5 xl:grid-cols-12">
		<!-- Left Sidebar Rail (Fleet + Live Services + /workspace Files) -->
		<aside class="space-y-4 xl:col-span-4">
			<!-- Live MicroVM Fleet Card -->
			<div class="bento-card stagger-in rounded-2xl p-4" style="--delay: 240ms;">
				<div class="mb-3 flex items-center justify-between">
					<h2 class="text-sm font-semibold tracking-[-0.02em] text-zinc-100">Live MicroVMs</h2>
					<span class="font-mono text-[11px] text-zinc-500">{sandboxes.length} running</span>
				</div>

				{#if sandboxes.length === 0}
					<div
						class="rounded-xl border border-dashed border-white/[0.08] bg-[#09090B]/60 p-4 text-center text-xs text-zinc-500"
					>
						No running sandboxes. Click <strong class="text-zinc-300">+ Boot MicroVM</strong> or run
						a Gemini prompt to auto-provision one.
					</div>
				{:else}
					<div class="space-y-2.5">
						{#each sandboxes as sb (sb.id)}
							<div
								class="tactile-btn cursor-pointer rounded-xl border p-3.5 {selectedId === sb.id
									? 'border-sky-400/40 bg-sky-500/[0.07] shadow-[0_0_24px_rgba(56,189,248,0.08)]'
									: 'border-white/[0.07] bg-[#09090B]/65 hover:border-white/[0.15]'}"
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
								<div class="flex items-center justify-between gap-2">
									<code class="text-xs font-semibold text-sky-300">{sb.id}</code>
									<span
										class="rounded-full border border-emerald-500/20 bg-emerald-500/10 px-2 py-0.5 font-mono text-[10px] font-medium text-emerald-300"
									>
										{sb.boot_time_ms} ms
									</span>
								</div>

								<div class="mt-1.5 flex items-center justify-between font-mono text-[11px] text-zinc-400">
									<span>{sb.ip_address}</span>
									<span>{sb.cpu} vCPU · {sb.memory_mib} MiB</span>
								</div>

								<div class="mt-1 truncate font-mono text-[10px] text-zinc-500" title={sb.tenant_id}>
									tenant: {sb.tenant_id}
								</div>

								<div class="mt-3 flex items-center justify-between gap-2">
									<button
										class="tactile-btn rounded-lg border px-2.5 py-1 font-mono text-[11px] font-medium {sb.allow_internet
											? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-300 hover:bg-emerald-500/20'
											: 'border-amber-500/30 bg-amber-500/10 text-amber-300 hover:bg-amber-500/20'}"
										onclick={(e) => {
											e.stopPropagation();
											handleToggleInternet(sb);
										}}
									>
										{sb.allow_internet ? '● Internet ON' : '■ Air-Gapped'}
									</button>
									<button
										class="tactile-btn rounded-lg border border-white/[0.08] bg-white/[0.03] px-2.5 py-1 text-[11px] font-medium text-zinc-400 hover:border-red-500/40 hover:bg-red-500/10 hover:text-red-300"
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
			</div>

			<!-- Live Background Web Servers -->
			<div class="bento-card stagger-in rounded-2xl p-4" style="--delay: 290ms;">
				<div class="mb-3 flex items-center justify-between">
					<h2 class="text-sm font-semibold tracking-[-0.02em] text-zinc-100">Live Web Servers</h2>
					{#if selectedSandbox}
						<button
							class="font-mono text-[11px] text-sky-400 hover:text-sky-300"
							onclick={() => refreshServices(selectedSandbox!.id)}
						>
							Refresh
						</button>
					{/if}
				</div>

				{#if !selectedSandbox}
					<p class="text-xs text-zinc-500">Select a microVM to view live web servers.</p>
				{:else if services.length === 0}
					<p class="text-xs text-zinc-500">
						No background servers yet. Launch one with the <span class="text-zinc-300">Live Web App (:3000)</span> preset.
					</p>
				{:else}
					<div class="space-y-2.5">
						{#each services as svc (svc.name)}
							<div class="rounded-xl border border-white/[0.08] bg-[#09090B]/70 p-3">
								<div class="flex items-center justify-between gap-2">
									<code class="text-xs font-semibold text-zinc-100">{svc.name}</code>
									<span
										class="rounded-full border px-2 py-0.5 font-mono text-[10px] font-medium {svc.status === 'running'
											? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
											: 'border-red-500/25 bg-red-500/10 text-red-300'}"
									>
										{svc.status}{svc.port ? ` :${svc.port}` : ''}
									</span>
								</div>
								<div class="mt-2.5 flex flex-wrap items-center gap-1.5">
									{#if svc.port > 0 && svc.status === 'running'}
										<button
											class="tactile-btn rounded-md border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1 text-[11px] font-medium text-emerald-300 hover:bg-emerald-500/20"
											onclick={() => openInlinePreview(selectedSandbox!.id, svc.name, svc.port)}
										>
											Preview
										</button>
										<a
											class="tactile-btn rounded-md border border-white/[0.08] bg-white/[0.03] px-2.5 py-1 text-[11px] text-zinc-300 hover:border-sky-400/40 hover:text-sky-200"
											href={getPreviewUrl(selectedSandbox.id, svc.port)}
											target="_blank"
											rel="noreferrer"
										>
											Open Tab ↗
										</a>
									{/if}
									<button
										class="tactile-btn rounded-md border border-white/[0.08] bg-white/[0.03] px-2 py-1 text-[11px] text-zinc-400 hover:text-zinc-200"
										onclick={() =>
											(selectedServiceLogs = selectedServiceLogs?.name === svc.name ? null : svc)}
									>
										Logs
									</button>
									<button
										class="tactile-btn ml-auto rounded-md border border-white/[0.08] px-2 py-1 text-[11px] text-zinc-400 hover:border-red-500/40 hover:text-red-300"
										onclick={() => handleStopService(svc.name)}
									>
										Stop
									</button>
								</div>
								{#if selectedServiceLogs?.name === svc.name}
									<pre
										class="mt-2.5 max-h-36 overflow-auto rounded-lg border border-white/[0.06] bg-black/60 p-2.5 font-mono text-[11px] whitespace-pre-wrap text-zinc-300"
									>{svc.logs || '(no logs yet)'}</pre>
								{/if}
							</div>
						{/each}
					</div>
				{/if}
			</div>

			<!-- /workspace Files + SVG/Image Renderer + 1-Click Downloads -->
			<div class="bento-card stagger-in rounded-2xl p-4" style="--delay: 340ms;">
				<div class="mb-3 flex items-center justify-between">
					<h2 class="font-mono text-xs font-semibold text-zinc-200">/workspace Files</h2>
					{#if selectedSandbox}
						<button
							class="font-mono text-[11px] text-sky-400 hover:text-sky-300"
							onclick={() => refreshFiles(selectedSandbox!.id)}
						>
							Refresh
						</button>
					{/if}
				</div>

				{#if !selectedSandbox}
					<p class="text-xs text-zinc-500">Select a microVM to inspect generated artifacts.</p>
				{:else if workspaceFiles.length === 0}
					<p class="text-xs text-zinc-500">No files in <code class="text-zinc-400">/workspace</code> yet.</p>
				{:else}
					<ul class="space-y-1.5">
						{#each workspaceFiles as f (f.path)}
							<li class="flex items-center gap-1.5">
								<button
									class="tactile-btn flex min-w-0 flex-1 items-center justify-between gap-2 rounded-lg border border-white/[0.07] bg-[#09090B]/70 px-2.5 py-1.5 text-left text-xs text-zinc-200 hover:border-white/[0.18] disabled:opacity-50"
									disabled={f.is_dir}
									onclick={() => handleOpenFile(f)}
								>
									<code class="truncate text-[11px]">
										{f.is_dir ? 'DIR ' : isSvgFile(f.path) ? 'SVG ' : ''}{f.path}
									</code>
									{#if !f.is_dir}
										<span class="shrink-0 font-mono text-[10px] text-zinc-500">{f.size} B</span>
									{/if}
								</button>
								{#if !f.is_dir}
									<a
										class="tactile-btn flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-white/[0.08] bg-white/[0.03] font-mono text-xs text-sky-300 hover:border-sky-400/40 hover:bg-sky-500/10"
										href={getFileDownloadUrl(selectedSandbox.id, f.path)}
										download
										title="Download {f.path}"
									>
										↓
									</a>
								{/if}
							</li>
						{/each}
					</ul>
				{/if}

				{#if selectedFile && selectedSandbox}
					<div class="mt-3 rounded-xl border border-white/[0.1] bg-[#09090B] p-3">
						<div class="mb-2 flex items-center justify-between gap-2">
							<code class="truncate text-[11px] text-zinc-300">/workspace/{selectedFile.path}</code>
							<div class="flex shrink-0 items-center gap-2">
								{#if isSvgFile(selectedFile.path)}
									<button
										class="font-mono text-[11px] text-sky-400 hover:text-sky-300"
										onclick={() =>
											(svgViewMode = svgViewMode === 'rendered' ? 'source' : 'rendered')}
									>
										{svgViewMode === 'rendered' ? 'Source' : 'Render'}
									</button>
								{/if}
								<a
									class="font-mono text-[11px] text-emerald-400 hover:text-emerald-300"
									href={getFileDownloadUrl(selectedSandbox.id, selectedFile.path)}
									download
								>
									Download
								</a>
								<button
									class="font-mono text-[11px] text-zinc-500 hover:text-zinc-300"
									onclick={() => (selectedFile = null)}
								>
									✕
								</button>
							</div>
						</div>

						{#if isSvgFile(selectedFile.path) && selectedFile.content && svgViewMode === 'rendered'}
							<div
								class="flex justify-center rounded-lg border border-white/[0.06] bg-[#121215] p-2.5"
							>
								<img
									src={svgToDataUri(selectedFile.content)}
									alt={selectedFile.path}
									class="max-h-72 max-w-full rounded"
								/>
							</div>
						{:else if imageMimeFromPath(selectedFile.path) && selectedFile.base64}
							<img
								src="data:{imageMimeFromPath(selectedFile.path)};base64,{selectedFile.base64}"
								alt={selectedFile.path}
								class="max-h-72 max-w-full rounded-lg"
							/>
						{:else}
							<pre
								class="max-h-56 overflow-auto font-mono text-[11px] whitespace-pre-wrap text-zinc-300"
							>{selectedFile.content ?? '[binary file — click Download above]'}</pre>
						{/if}
					</div>
				{/if}
			</div>
		</aside>

		<!-- Main Stage Rail (Live Preview + WS Feed + Gemini Agent / REPL) -->
		<main class="space-y-4 xl:col-span-8">
			{#if activePreview}
				<section class="bento-card stagger-in overflow-hidden rounded-2xl border-sky-500/30">
					<div
						class="flex flex-wrap items-center justify-between gap-2 border-b border-white/[0.08] bg-white/[0.02] px-4 py-2.5"
					>
						<div class="flex flex-wrap items-center gap-2">
							<span class="h-2 w-2 rounded-full bg-emerald-400 live-dot"></span>
							<span class="font-mono text-[11px] font-semibold uppercase tracking-wider text-emerald-300">
								Live Preview
							</span>
							<code class="rounded bg-white/[0.05] px-2 py-0.5 text-[11px] text-zinc-200">
								{activePreview.name}
							</code>
							<span class="hidden font-mono text-[11px] text-zinc-500 sm:inline">
								{activePreview.url}
							</span>
						</div>
						<div class="flex items-center gap-1.5">
							<button
								class="tactile-btn rounded-md border border-white/[0.08] bg-white/[0.03] px-2.5 py-1 text-[11px] text-zinc-300 hover:border-white/20"
								onclick={() => (previewNonce += 1)}
							>
								↻ Reload
							</button>
							<a
								class="tactile-btn rounded-md border border-white/[0.08] bg-white/[0.03] px-2.5 py-1 text-[11px] text-sky-300 hover:border-sky-400/40"
								href={activePreview.url}
								target="_blank"
								rel="noreferrer"
							>
								Open Tab ↗
							</a>
							<button
								class="tactile-btn rounded-md border border-white/[0.08] px-2 py-1 text-[11px] text-zinc-400 hover:border-red-500/40 hover:text-red-300"
								onclick={() => (activePreview = null)}
							>
								Close
							</button>
						</div>
					</div>
					{#key previewNonce}
						<iframe
							src={activePreview.url}
							title="StrataVM Live App Preview"
							class="h-[380px] w-full bg-[#09090B]"
						></iframe>
					{/key}
				</section>
			{/if}

			<!-- Segmented Switcher + WebSocket Stream Toggle -->
			<div class="stagger-in flex flex-wrap items-center justify-between gap-3" style="--delay: 260ms;">
				<div class="inline-flex rounded-xl border border-white/[0.08] bg-[#121215] p-1">
					<button
						class="tactile-btn rounded-lg px-3.5 py-1.5 text-xs font-semibold {activeTab === 'agent'
							? 'bg-zinc-100 text-zinc-950 shadow-sm'
							: 'text-zinc-400 hover:text-zinc-200'}"
						onclick={() => (activeTab = 'agent')}
					>
						Gemini Coding Agent
					</button>
					<button
						class="tactile-btn rounded-lg px-3.5 py-1.5 text-xs font-semibold {activeTab === 'repl'
							? 'bg-zinc-100 text-zinc-950 shadow-sm'
							: 'text-zinc-400 hover:text-zinc-200'}"
						onclick={() => (activeTab = 'repl')}
					>
						REPL, Web Servers & Security Suite
					</button>
				</div>

				<button
					class="tactile-btn inline-flex items-center gap-2 rounded-lg border border-white/[0.08] bg-[#121215] px-3 py-1.5 font-mono text-[11px] text-zinc-400 hover:border-white/[0.16] hover:text-zinc-200"
					onclick={() => (showActivityFeed = !showActivityFeed)}
				>
					<span class="h-1.5 w-1.5 rounded-full {wsConnected ? 'bg-emerald-400' : 'bg-amber-400'}"></span>
					{showActivityFeed ? 'Hide' : 'Show'} WS Stream ({liveEvents.length})
				</button>
			</div>

			<!-- Real-Time Go Fiber WebSocket Activity Strip -->
			{#if showActivityFeed}
				<section
					class="stagger-in rounded-2xl border border-white/[0.08] bg-[#0C0C0F] px-4 py-3"
					style="--delay: 300ms;"
				>
					<div class="mb-2 flex items-center justify-between">
						<span class="flex items-center gap-2 font-mono text-[11px] font-medium text-zinc-400">
							<span class="h-1.5 w-1.5 rounded-full {wsConnected ? 'bg-emerald-400' : 'bg-amber-400'}"></span>
							Engine WebSocket Telemetry <code class="text-zinc-500">/ws/events</code>
						</span>
						{#if liveEvents.length > 0}
							<button
								class="font-mono text-[11px] text-zinc-500 hover:text-zinc-300"
								onclick={() => (liveEvents = [])}
							>
								Clear
							</button>
						{/if}
					</div>
					{#if liveEvents.length === 0}
						<p class="font-mono text-[11px] text-zinc-600">
							Waiting for Firecracker microVM boot, exec, firewall, or service events...
						</p>
					{:else}
						<div class="max-h-28 space-y-1 overflow-y-auto font-mono text-[11px]">
							{#each liveEvents.slice(0, 8) as ev}
								<div class="flex items-center gap-2.5">
									<span class="shrink-0 text-zinc-600">{formatTime(ev.timestamp)}</span>
									<span class="w-28 shrink-0 font-medium text-sky-400">{ev.type}</span>
									{#if ev.sandbox_id}
										<code class="shrink-0 text-emerald-300">{ev.sandbox_id}</code>
									{/if}
									<span class="truncate text-zinc-300">{ev.message}</span>
								</div>
							{/each}
						</div>
					{/if}
				</section>
			{/if}

			{#if activeTab === 'agent'}
				<section class="bento-card stagger-in space-y-4 rounded-2xl p-5" style="--delay: 340ms;">
					<div class="flex flex-wrap items-center gap-3">
						<input
							type="password"
							class="min-w-[240px] flex-1 rounded-xl border border-white/[0.08] bg-[#09090B] px-3.5 py-2 font-mono text-xs text-zinc-200 outline-none placeholder:text-zinc-600 focus:border-sky-400/50"
							placeholder="Optional: Paste GEMINI_API_KEY (or configure in web/.env)"
							bind:value={geminiApiKey}
						/>
						<span
							class="rounded-lg border border-white/[0.07] bg-[#09090B]/80 px-3 py-2 font-mono text-[11px] text-zinc-400"
						>
							target:
							<strong class="text-zinc-200">
								{selectedSandbox ? `${selectedSandbox.id}` : 'auto-boot'}
							</strong>
						</span>
					</div>

					<div class="flex flex-wrap gap-2">
						{#each agentPresets as p}
							<button
								class="tactile-btn inline-flex items-center gap-1.5 rounded-full border border-white/[0.08] bg-white/[0.03] px-3 py-1 text-xs text-zinc-300 hover:border-sky-400/40 hover:bg-sky-500/10 hover:text-zinc-100"
								onclick={() => (agentPrompt = p.prompt)}
							>
								<span class="font-mono text-[10px] uppercase text-sky-400">{p.tag}</span>
								<span>{p.label}</span>
							</button>
						{/each}
					</div>

					<textarea
						class="w-full resize-y rounded-xl border border-white/[0.08] bg-[#09090B] p-3.5 text-sm text-zinc-100 outline-none placeholder:text-zinc-600 focus:border-sky-400/50"
						rows="4"
						placeholder="Ask Gemini to write & verify code, generate SVG charts, or launch a live web server inside a Firecracker microVM..."
						bind:value={agentPrompt}
					></textarea>

					<div class="flex flex-wrap items-center gap-3">
						<button
							class="tactile-btn inline-flex items-center gap-2 rounded-xl bg-zinc-100 px-4 py-2 text-xs font-semibold text-zinc-950 shadow-sm hover:bg-white disabled:cursor-not-allowed disabled:opacity-55"
							onclick={handleRunAgent}
							disabled={agentLoading}
						>
							{#if agentLoading}
								<span class="spin-ring h-3.5 w-3.5 rounded-full border-2 border-zinc-400 border-t-zinc-950"></span>
								Streaming Live...
							{:else}
								Run Gemini Agent in MicroVM
							{/if}
						</button>

						{#if agentLoading}
							<button
								class="tactile-btn rounded-xl border border-red-500/30 bg-red-500/10 px-3.5 py-2 text-xs font-medium text-red-300 hover:bg-red-500/20"
								onclick={handleCancelAgent}
							>
								Stop
							</button>
						{/if}

						{#if agentLoading && agentStatus}
							<div class="flex items-center gap-2 font-mono text-xs text-sky-300">
								<span class="h-1.5 w-1.5 rounded-full bg-sky-400 live-dot"></span>
								<span>{agentStatus}</span>
							</div>
						{/if}
					</div>

					{#if agentSteps.length > 0}
						<div class="space-y-3 pt-1">
							<div class="flex items-center justify-between">
								<h3 class="text-xs font-semibold uppercase tracking-wider text-zinc-400">
									MicroVM Tool-Execution Trace
								</h3>
								<span class="font-mono text-[11px] text-zinc-500">
									{agentSteps.length} step{agentSteps.length === 1 ? '' : 's'}
								</span>
							</div>

							{#each agentSteps as step (step.index)}
								<div
									class="rounded-xl border p-3.5 transition-all {step.running
										? 'border-sky-500/40 bg-sky-500/[0.04]'
										: 'border-white/[0.08] bg-[#09090B]'}"
								>
									<div class="mb-2 flex flex-wrap items-center gap-2">
										<span class="font-mono text-[10px] font-semibold uppercase text-zinc-500">
											Step {step.index + 1}
										</span>
										<code class="rounded bg-white/[0.05] px-2 py-0.5 text-xs text-sky-300">
											{step.tool}{step.port ? ` :${step.port}` : ''}
										</code>

										{#if step.running}
											<span
												class="inline-flex items-center gap-1.5 rounded-full border border-sky-500/25 bg-sky-500/10 px-2.5 py-0.5 font-mono text-[10px] text-sky-300"
											>
												<span class="spin-ring h-2.5 w-2.5 rounded-full border border-sky-400/30 border-t-sky-300"></span>
												Executing in microVM
											</span>
										{:else if step.result}
											<span
												class="rounded-full border px-2 py-0.5 font-mono text-[10px] font-medium {step.result.exit_code === 0
													? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
													: 'border-red-500/25 bg-red-500/10 text-red-300'}"
											>
												exit {step.result.exit_code} · {step.result.duration_ms} ms
											</span>
										{/if}

										{#if step.previewUrl && selectedId && step.port}
											<button
												class="tactile-btn ml-auto rounded-md border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1 text-[11px] font-medium text-emerald-300 hover:bg-emerald-500/20"
												onclick={() =>
													openInlinePreview(selectedId, step.serviceName || 'webapp', step.port!)}
											>
												Open Live Preview →
											</button>
										{/if}
									</div>

									<pre
										class="overflow-x-auto rounded-lg border border-white/[0.05] bg-[#121215] p-3 font-mono text-[11px] whitespace-pre-wrap break-words text-sky-100/90"
									>{step.input}</pre>

									{#if step.result?.stdout}
										<pre
											class="mt-2 overflow-x-auto rounded-lg border-l-2 border-emerald-400 bg-emerald-950/25 p-3 font-mono text-[11px] whitespace-pre-wrap break-words text-emerald-200"
										>{step.result.stdout}</pre>
									{/if}
									{#if step.result?.stderr}
										<pre
											class="mt-2 overflow-x-auto rounded-lg border-l-2 border-red-400 bg-red-950/30 p-3 font-mono text-[11px] whitespace-pre-wrap break-words text-red-200"
										>{step.result.stderr}</pre>
									{/if}
								</div>
							{/each}
						</div>
					{/if}

					{#if agentAnswer}
						<div class="rounded-xl border border-sky-500/25 bg-sky-500/[0.05] p-4">
							<div class="mb-2 flex items-center justify-between">
								<h3 class="text-xs font-semibold uppercase tracking-wider text-sky-300">
									Gemini Summary
								</h3>
								{#if agentModel}
									<span
										class="rounded-md border border-white/[0.08] bg-black/40 px-2 py-0.5 font-mono text-[10px] text-zinc-400"
									>
										{agentModel}
									</span>
								{/if}
							</div>
							<div class="whitespace-pre-wrap text-sm leading-relaxed text-zinc-200">
								{agentAnswer}
							</div>
						</div>
					{/if}
				</section>
			{:else}
				<section class="bento-card stagger-in space-y-4 rounded-2xl p-5" style="--delay: 340ms;">
					<div class="space-y-2">
						<span class="font-mono text-[11px] uppercase tracking-wider text-zinc-500">
							1-Click Web Server & Adversarial Security Presets
						</span>
						<div class="flex flex-wrap gap-2">
							{#each securityPresets as sp}
								<button
									class="tactile-btn inline-flex items-center gap-1.5 rounded-full border px-3 py-1 text-xs text-zinc-300 {sp.mode === 'service'
										? 'border-emerald-500/25 bg-emerald-500/[0.07] hover:border-emerald-400/50'
										: 'border-white/[0.08] bg-white/[0.03] hover:border-amber-400/40'}"
									onclick={() => {
										replLang = sp.lang;
										replCode = sp.code;
										if (sp.mode) replMode = sp.mode;
									}}
								>
									<span
										class="font-mono text-[10px] uppercase {sp.mode === 'service'
											? 'text-emerald-400'
											: 'text-amber-400'}"
									>
										{sp.badge}
									</span>
									<span>{sp.label}</span>
								</button>
							{/each}
						</div>
					</div>

					<div class="flex flex-wrap items-center gap-2.5">
						<select
							class="rounded-xl border border-white/[0.08] bg-[#09090B] px-3 py-2 text-xs text-zinc-200 outline-none focus:border-sky-400/50"
							bind:value={replLang}
						>
							<option value="python">Python 3 (python3 -c)</option>
							<option value="sh">POSIX Shell (/bin/sh)</option>
						</select>

						<select
							class="rounded-xl border border-white/[0.08] bg-[#09090B] px-3 py-2 text-xs text-zinc-200 outline-none focus:border-sky-400/50"
							bind:value={replMode}
						>
							<option value="stateful">
								Stateful ({selectedSandbox ? selectedSandbox.id : 'Auto-boot VM'})
							</option>
							<option value="service">Background Web Server (Live Preview)</option>
							<option value="oneshot">One-Shot Ephemeral (Boot → Exec → Destroy)</option>
						</select>

						{#if replMode === 'service'}
							<input
								class="w-28 rounded-xl border border-white/[0.08] bg-[#09090B] px-3 py-2 font-mono text-xs text-zinc-200 outline-none focus:border-sky-400/50"
								placeholder="name"
								bind:value={replServiceName}
							/>
							<input
								type="number"
								class="w-24 rounded-xl border border-white/[0.08] bg-[#09090B] px-3 py-2 font-mono text-xs text-zinc-200 outline-none focus:border-sky-400/50"
								min="1024"
								max="65535"
								bind:value={replServicePort}
							/>
						{/if}

						<button
							class="tactile-btn inline-flex items-center gap-2 rounded-xl bg-zinc-100 px-4 py-2 text-xs font-semibold text-zinc-950 shadow-sm hover:bg-white disabled:cursor-not-allowed disabled:opacity-55"
							onclick={handleRunRepl}
							disabled={replLoading}
						>
							{#if replLoading}
								<span class="spin-ring h-3.5 w-3.5 rounded-full border-2 border-zinc-400 border-t-zinc-950"></span>
								Working...
							{:else if replMode === 'service'}
								Start Live Web Server →
							{:else}
								▶ Execute in MicroVM
							{/if}
						</button>

						{#if replLoading && replStatus}
							<span class="font-mono text-xs text-sky-300">{replStatus}</span>
						{/if}
					</div>

					<textarea
						class="w-full resize-y rounded-xl border border-white/[0.08] bg-[#09090B] p-3.5 font-mono text-xs leading-relaxed text-zinc-100 outline-none focus:border-sky-400/50"
						rows="11"
						bind:value={replCode}
					></textarea>

					{#if replOutput}
						<div class="rounded-xl border border-white/[0.08] bg-[#09090B] p-3.5">
							<div class="mb-2 flex flex-wrap items-center gap-2">
								<code class="text-xs font-semibold text-sky-300">
									{replOutput.sandbox_id || selectedId}
								</code>
								{#if replOutput.boot_time_ms !== undefined}
									<span
										class="rounded-full border border-emerald-500/20 bg-emerald-500/10 px-2 py-0.5 font-mono text-[10px] text-emerald-300"
									>
										boot {replOutput.boot_time_ms} ms
									</span>
								{/if}
								<span
									class="rounded-full border px-2 py-0.5 font-mono text-[10px] font-medium {replOutput.exit_code === 0
										? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-300'
										: 'border-red-500/25 bg-red-500/10 text-red-300'}"
								>
									exit {replOutput.exit_code} · exec {replOutput.duration_ms} ms
									{replOutput.timed_out ? ' (TIMED OUT)' : ''}
								</span>
							</div>
							{#if replOutput.stdout}
								<pre
									class="overflow-x-auto rounded-lg border-l-2 border-emerald-400 bg-emerald-950/25 p-3 font-mono text-xs whitespace-pre-wrap break-words text-emerald-200"
								>{replOutput.stdout}</pre>
							{/if}
							{#if replOutput.stderr}
								<pre
									class="mt-2 overflow-x-auto rounded-lg border-l-2 border-red-400 bg-red-950/30 p-3 font-mono text-xs whitespace-pre-wrap break-words text-red-200"
								>{replOutput.stderr}</pre>
							{/if}
							{#if !replOutput.stdout && !replOutput.stderr}
								<p class="font-mono text-xs text-zinc-500">(no output)</p>
							{/if}
						</div>
					{/if}
				</section>
			{/if}
		</main>
	</section>
</div>
