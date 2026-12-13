<script lang="ts">
	import { onMount } from 'svelte';
	import {
		getEventsWsUrl,
		getFileDownloadUrl,
		getPreviewUrl,
		getWorkspaceExportUrl,
		strataApi,
		type EngineEvent,
		type ExecResult,
		type FileContent,
		type FileEntry,
		type HealthStatus,
		type SandboxInfo,
		type ServiceInfo
	} from '$lib/strata';
	import { renderMarkdown } from '$lib/markdown';

	interface AgentStep {
		index: number;
		tool: 'execute_code' | 'execute_python' | 'execute_shell' | 'start_web_server';
		language?: string;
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
	let navSection = $state<'overview' | 'studio'>('studio');

	// Real-time Go Fiber WebSocket state
	let wsConnected = $state(false);
	let liveEvents = $state<EngineEvent[]>([]);
	let showActivityFeed = $state(true);

	let activeTab = $state<'repl' | 'agent'>('repl');
	let geminiApiKey = $state('');
	let agentPrompt = $state(
		'Implement a prime sieve up to 200,000 in Python, Node.js, Go, and C++20 using execute_code, run all four inside this Firecracker microVM, verify they find the exact same prime count, compare their execution times in ms, and save a dark-themed SVG bar chart to /workspace/polyglot_benchmark.svg.'
	);
	let agentLoading = $state(false);
	let agentStatus = $state('');
	let agentModel = $state('');
	let agentSteps = $state<AgentStep[]>([]);
	let agentAnswer = $state('');
	let agentAbort: AbortController | null = null;
	let errorBanner = $state('');

	let replLang = $state<'python' | 'node' | 'cpp' | 'c' | 'go' | 'bash' | 'sh'>('python');
	let replMode = $state<'stateful' | 'oneshot' | 'service'>('stateful');
	let replServiceName = $state('webapp');
	let replServicePort = $state(3000);
	let replCode = $state(
		`import os, platform, socket\n\nprint("Kernel:", platform.release())\nprint("Hostname:", socket.gethostname())\nprint("CPUs:", os.cpu_count())\nprint("Isolation:", "Firecracker KVM / L2")`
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
	let importingWorkspace = $state(false);

	let selectedSandbox = $derived(sandboxes.find((s) => s.id === selectedId) || null);
	let agentAnswerHtml = $derived(renderMarkdown(agentAnswer));

	let avgBootMs = $derived.by(() => {
		if (sandboxes.length === 0) return null;
		const total = sandboxes.reduce((acc, s) => acc + (s.boot_time_ms || 0), 0);
		return Math.round(total / sandboxes.length);
	});

	let lastBootMs = $derived(sandboxes.length > 0 ? sandboxes[0].boot_time_ms : null);
	let airGappedCount = $derived(sandboxes.filter((s) => !s.allow_internet).length);
	let bridgedCount = $derived(sandboxes.filter((s) => s.allow_internet).length);
	let fleetUtilizationPct = $derived(
		health && health.max_sandboxes > 0
			? Math.min(100, Math.round((health.active_sandboxes / health.max_sandboxes) * 100))
			: 0
	);

	let editorFilename = $derived.by(() => {
		switch (replLang) {
			case 'node':
				return '/workspace/server.js';
			case 'cpp':
				return '/workspace/main.cpp';
			case 'c':
				return '/workspace/main.c';
			case 'go':
				return '/workspace/race_bench.go';
			case 'bash':
			case 'sh':
				return '/workspace/firewall_probe.sh';
			default:
				return '/workspace/inspect_kernel.py';
		}
	});

	let editorCmdPreview = $derived.by(() => {
		switch (replLang) {
			case 'node':
				return 'node /workspace/server.js';
			case 'cpp':
				return 'g++ -O2 -std=c++20 main.cpp -o app && ./app';
			case 'c':
				return 'gcc -O2 main.c -o app && ./app';
			case 'go':
				return 'go build -o app race_bench.go && ./app';
			case 'bash':
				return 'bash /workspace/firewall_probe.sh';
			case 'sh':
				return 'sh /workspace/firewall_probe.sh';
			default:
				return 'python3 /workspace/inspect_kernel.py';
		}
	});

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

	function fileIconName(entry: FileEntry): string {
		if (entry.is_dir) return 'folder';
		const p = entry.path.toLowerCase();
		if (p.endsWith('.svg') || p.endsWith('.png') || p.endsWith('.jpg')) return 'palette';
		if (p.endsWith('.sh')) return 'shield';
		if (
			p.endsWith('.py') ||
			p.endsWith('.js') ||
			p.endsWith('.ts') ||
			p.endsWith('.go') ||
			p.endsWith('.cpp') ||
			p.endsWith('.c')
		)
			return 'code';
		return 'description';
	}

	function formatBytes(bytes: number): string {
		if (bytes < 1024) return `${bytes} B`;
		if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
		return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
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

	function eventColorClass(type: string): string {
		if (type === 'connected' || type.includes('service')) return 'text-dark-tertiary';
		if (type === 'vm_ready' || type === 'tap_created') return 'text-status-ok';
		if (type.includes('failed') || type === 'vm_destroyed') return 'text-dark-error';
		return 'text-dark-primary';
	}

	const agentPresets = [
		{
			label: '4-Language Race + SVG',
			tag: 'POLYGLOT',
			prompt:
				'Implement a prime sieve up to 200,000 in Python, Node.js, Go, and C++20 using execute_code, run all four inside this Firecracker microVM, verify they find the exact same prime count, compare their execution times in ms, and save a dark-themed SVG bar chart to /workspace/polyglot_benchmark.svg.'
		},
		{
			label: 'Live Node.js Web App (:3000)',
			tag: 'NODE',
			prompt:
				'Build a sleek dark-themed interactive Task Tracker web app using Node.js (built-in http module binding 0.0.0.0:3000, with relative "./api/tasks" fetch paths) and launch it with start_web_server so I can preview it live.'
		},
		{
			label: 'Anomaly Detection + SVG',
			tag: 'PYTHON',
			prompt:
				'Generate 400 synthetic e-commerce orders in Python, detect suspicious price anomalies using z-scores, save a JSON summary to /workspace/anomalies.json, and generate a clean dark-themed SVG bar chart at /workspace/anomalies.svg.'
		}
	];

	const securityPresets: Array<{
		id: string;
		label: string;
		badge: string;
		badgeColor: string;
		lang: 'python' | 'node' | 'cpp' | 'c' | 'go' | 'bash' | 'sh';
		mode: 'stateful' | 'oneshot' | 'service';
		code: string;
	}> = [
		{
			id: 'node',
			label: 'Live Node.js Server (:3000)',
			badge: 'NODE',
			badgeColor: 'text-status-ok',
			lang: 'node',
			mode: 'service',
			code: `const http = require('http');\nconst os = require('os');\n\nconst HTML = \`<!doctype html>\n<html><head><meta charset="utf-8"><title>StrataVM Node.js Live App</title>\n<style>body{font-family:system-ui;background:#0D0E12;color:#E3E2E7;display:grid;place-items:center;min-height:100vh;margin:0}.card{background:#1A1B20;border:1px solid #424936;border-radius:8px;padding:2rem;max-width:460px}h1{margin-top:0;font-size:1.3rem;color:#9EE939}p{color:#C1CAB0;font-size:.88rem}button{background:#9EE939;color:#1F3700;border:0;padding:.5rem 1rem;border-radius:6px;cursor:pointer;font-weight:600}pre{background:#0D0E12;border:1px solid #424936;padding:.75rem;border-radius:6px;overflow:auto;color:#A1DBFF;font-size:.8rem}</style></head>\n<body><div class="card"><h1>Node.js inside Firecracker KVM</h1>\n<p>Served live from an isolated Linux microVM via Go Fiber reverse proxy.</p>\n<button onclick="pingApi()">Ping Node JSON API</button>\n<pre id="out">Click button to call ./api/info...</pre>\n<script>async function pingApi(){const r=await fetch('./api/info');document.getElementById('out').textContent=JSON.stringify(await r.json(),null,2);}<` + `/script>\n</div></body></html>\`;\n\nconst server = http.createServer((req, res) => {\n  if (req.url.endsWith('/api/info')) {\n    res.writeHead(200, { 'Content-Type': 'application/json' });\n    res.end(JSON.stringify({ runtime: 'Node.js ' + process.version, kernel: os.release(), arch: os.arch(), time: new Date().toISOString() }));\n    return;\n  }\n  res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });\n  res.end(HTML);\n});\nserver.listen(3000, '0.0.0.0', () => console.log('Node.js server listening on 0.0.0.0:3000'));`
		},
		{
			id: 'cpp',
			label: 'Native Speed + Benchmark',
			badge: 'C++20',
			badgeColor: 'text-brand-amber',
			lang: 'cpp',
			mode: 'stateful',
			code: `#include <chrono>\n#include <iostream>\n#include <vector>\n\nint main() {\n    const int N = 200000;\n    auto t0 = std::chrono::steady_clock::now();\n    std::vector<bool> prime(N + 1, true);\n    int count = 0;\n    for (int p = 2; p <= N; ++p) {\n        if (prime[p]) {\n            ++count;\n            for (long long m = 1LL * p * p; m <= N; m += p) prime[m] = false;\n        }\n    }\n    auto ms = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();\n    std::cout << "[C++20 g++ -O2] Found " << count << " primes up to " << N << " in " << ms << " ms\\n";\n    return 0;\n}`
		},
		{
			id: 'go',
			label: 'Compiled Concurrency',
			badge: 'GO',
			badgeColor: 'text-dark-tertiary',
			lang: 'go',
			mode: 'stateful',
			code: `package main\n\nimport (\n\t"fmt"\n\t"runtime"\n\t"sync"\n\t"time"\n)\n\nfunc main() {\n\tstart := time.Now()\n\tvar wg sync.WaitGroup\n\tfor i := 0; i < 4; i++ {\n\t\twg.Add(1)\n\t\tgo func(id int) {\n\t\t\tdefer wg.Done()\n\t\t\tfmt.Printf("worker %d ready\\n", id)\n\t\t}(i)\n\t}\n\twg.Wait()\n\tfmt.Printf("[%s] Completed in %.2f ms\\n", runtime.Version(), float64(time.Since(start).Microseconds())/1000.0)\n}`
		},
		{
			id: 'firewall',
			label: 'Host Port Escape Probe',
			badge: 'FIREWALL',
			badgeColor: 'text-brand-amber',
			lang: 'python',
			mode: 'stateful',
			code: `import socket\n\n# Attempt lateral movement from inside the microVM to host services\ntargets = [("172.16.0.1", 8090, "Strata Fiber API"), ("172.16.0.1", 5173, "SvelteKit UI"), ("172.16.0.1", 22, "Host SSH")]\nfor host, port, name in targets:\n    s = socket.socket()\n    s.settimeout(1.2)\n    try:\n        s.connect((host, port))\n        print(f"[BREACH] Connected to {name} ({host}:{port})")\n    except Exception as e:\n        print(f"[BLOCKED] {name} ({host}:{port}) -> {type(e).__name__}: {e}")\n    finally:\n        s.close()`
		},
		{
			id: 'airgap',
			label: 'Outbound 3-Packet Ping',
			badge: 'AIR-GAP',
			badgeColor: 'text-dark-tertiary',
			lang: 'python',
			mode: 'stateful',
			code: `import subprocess\n\ntarget = "1.1.1.1"\npackets = 3\nprint(f"Sending {packets} ICMP packets to {target} (auto-cancels after {packets} packets)...")\ntry:\n    res = subprocess.run(\n        ["ping", "-c", str(packets), "-W", "2", target],\n        capture_output=True,\n        text=True,\n        timeout=8,\n    )\n    if res.returncode == 0:\n        print("[INTERNET ALLOWED]\\n" + res.stdout.strip())\n    else:\n        out = (res.stdout + "\\n" + res.stderr).strip()\n        print("[AIR-GAPPED / BLOCKED]\\n" + out)\nexcept subprocess.TimeoutExpired:\n    print("[AIR-GAPPED / TIMED OUT] Packets were dropped before receiving a reply.")`
		},
		{
			id: 'forkbomb',
			label: 'Fork Bomb Containment',
			badge: 'ULIMIT',
			badgeColor: 'text-dark-error',
			lang: 'bash',
			mode: 'stateful',
			code: `echo "Process limit inside microVM: $(ulimit -u)"\npython3 -c '\nimport subprocess\nprocs = []\ntry:\n    for i in range(700):\n        procs.append(subprocess.Popen(["sleep", "2"]))\nexcept Exception as e:\n    print(f"[CONTAINED] Kernel stopped spawn at {len(procs)} processes: {e}")\nfinally:\n    for p in procs:\n        p.kill()\n'`
		},
		{
			id: 'wipe',
			label: 'Destructive Wipe (rm -rf)',
			badge: 'COW',
			badgeColor: 'text-dark-error',
			lang: 'sh',
			mode: 'stateful',
			code: `echo "Wiping microVM binaries inside isolated btrfs CoW clone..."\nrm -rf /workspace/* /usr/bin/env 2>&1 || true\necho "Guest /usr/bin/env deleted. Base rootfs & host remain 100% untouched!"`
		}
	];

	function triggerQuickLaunch(kind: 'race' | 'node' | 'firewall') {
		if (kind === 'race') {
			activeTab = 'agent';
			agentPrompt = agentPresets[0].prompt;
		} else if (kind === 'node') {
			activeTab = 'repl';
			const p = securityPresets[0];
			replLang = p.lang;
			replMode = p.mode;
			replCode = p.code;
		} else {
			activeTab = 'repl';
			const p = securityPresets[3];
			replLang = p.lang;
			replMode = p.mode;
			replCode = p.code;
		}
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
				memory_mb: 512,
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

	async function handleImportWorkspace(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		input.value = '';
		if (!file || !selectedId) return;
		errorBanner = '';
		importingWorkspace = true;
		try {
			await strataApi.importWorkspace(selectedId, file);
			await refreshFiles(selectedId);
		} catch (err) {
			errorBanner = err instanceof Error ? err.message : String(err);
		} finally {
			importingWorkspace = false;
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
							language: payload.language,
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
				replStatus = 'Booting ephemeral microVM...';
				const res = await strataApi.runOnce({
					tenant_id: tenantId || 'default',
					language: replLang,
					code: replCode,
					timeout_ms: 30000,
					allow_internet: newAllowInternet
				});
				replOutput = res;
			} else {
				let targetId = selectedId;
				let bootMs: number | undefined;
				if (!targetId) {
					replStatus = 'Booting Firecracker microVM...';
					const created = await strataApi.createSandbox({
						tenant_id: tenantId || 'default',
						cpu: 1,
						memory_mb: 512,
						ttl_sec: 600,
						allow_internet: newAllowInternet
					});
					targetId = created.id;
					selectedId = created.id;
					bootMs = created.boot_time_ms;
				}

				if (replMode === 'service') {
					replStatus = `Starting "${replServiceName}" on :${replServicePort}...`;
					const svc = await strataApi.startService(targetId, {
						name: replServiceName || 'webapp',
						port: Number(replServicePort) || 3000,
						language: replLang,
						code: replCode
					});
					replOutput = {
						sandbox_id: targetId,
						boot_time_ms: bootMs,
						stdout: `Service "${svc.name}" running on 0.0.0.0:${svc.port} (PID ${svc.pid})\n[strata-proxy] Exposed at ${getPreviewUrl(targetId, svc.port)}`,
						stderr: '',
						exit_code: 0,
						duration_ms: 0,
						timed_out: false
					};
					openInlinePreview(targetId, svc.name, svc.port);
				} else {
					replStatus = `Executing ${replLang} in ${targetId}...`;
					const res = await strataApi.exec(targetId, {
						language: replLang,
						code: replCode,
						timeout_ms: 30000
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

{#snippet icon(name: string, cls: string = 'h-4 w-4 shrink-0')}
	{#if name === 'check_circle'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<circle cx="12" cy="12" r="9" />
			<path d="m8.5 12.5 2.3 2.3 4.7-4.8" />
		</svg>
	{:else if name === 'wifi_off'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<path d="m2 2 20 20" />
			<path d="M8.5 16.5a5 5 0 0 1 7 0" />
			<path d="M2 8.82a15 15 0 0 1 4.17-2.65" />
			<path d="M10.66 5c4.01-.36 8.14.9 11.34 3.76" />
			<path d="M16.85 11.25a10 10 0 0 1 2.22 1.68" />
			<path d="M5 12.86a10 10 0 0 1 5.17-2.89" />
			<line x1="12" x2="12.01" y1="20" y2="20" />
		</svg>
	{:else if name === 'add'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<path d="M12 5v14M5 12h14" />
		</svg>
	{:else if name === 'bolt'}
		<svg class={cls} viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
			<path d="M13 2 4.5 13.5h6L9.5 22 19.5 10h-6.2L13 2Z" />
		</svg>
	{:else if name === 'play_arrow'}
		<svg class={cls} viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
			<path d="M8 5.5v13l10.5-6.5L8 5.5Z" />
		</svg>
	{:else if name === 'rocket_launch'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<path d="M4.5 16.5c-1.5 1.26-2 5-2 5s3.74-.5 5-2c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09Z" />
			<path d="m12 15-3-3a22 22 0 0 1 2-3.95A12.88 12.88 0 0 1 22 2c0 2.72-.78 7.5-6 11a22.35 22.35 0 0 1-4 2Z" />
		</svg>
	{:else if name === 'warning'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3Z" />
			<path d="M12 9v4M12 17h.01" />
		</svg>
	{:else if name === 'open_in_new'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<path d="M15 3h6v6M10 14 21 3M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6" />
		</svg>
	{:else if name === 'download'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4M7 10l5 5 5-5M12 15V3" />
		</svg>
	{:else if name === 'code'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<polyline points="16 18 22 12 16 6" />
			<polyline points="8 6 2 12 8 18" />
		</svg>
	{:else if name === 'shield'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10Z" />
		</svg>
	{:else if name === 'palette'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<rect width="18" height="18" x="3" y="3" rx="2" ry="2" />
			<circle cx="9" cy="9" r="2" />
			<path d="m21 15-3.086-3.086a2 2 0 0 0-2.828 0L6 21" />
		</svg>
	{:else if name === 'folder'}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z" />
		</svg>
	{:else}
		<svg class={cls} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
			<path d="M14.5 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7.5L14.5 2Z" />
			<polyline points="14 2 14 8 20 8" />
		</svg>
	{/if}
{/snippet}

<div class="mx-auto flex min-h-screen max-w-[1440px] flex-col">
	<!-- Top Command Bar -->
	<header
		class="sticky top-0 z-30 flex flex-wrap items-center justify-between gap-gutter-md border-b border-dark-outline-variant bg-dark-surface px-page-margin py-gutter-md"
	>
		<div class="flex flex-wrap items-center gap-gutter-lg">
			<!-- Brand -->
			<div class="flex items-center gap-gutter-sm">
				<div
					class="flex h-8 w-8 items-center justify-center rounded border border-dark-outline-variant bg-dark-surface-container-high"
				>
					<span
						class="h-2.5 w-2.5 rounded-full {daemonOffline ? 'bg-brand-amber' : 'bg-brand-amber'}"
						aria-hidden="true"
					></span>
				</div>
				<div class="flex items-center gap-gutter-sm">
					<span class="font-headline text-headline-md text-dark-on-surface">StrataVM</span>
					<span
						class="hidden rounded-sm border border-dark-outline-variant bg-dark-surface-container px-gutter-sm py-0.5 font-mono text-mono-sm text-dark-on-surface-variant sm:inline"
					>
						FIRECRACKER · KVM
					</span>
				</div>
			</div>

			<!-- Primary Nav -->
			<nav
				aria-label="Primary"
				class="hidden items-center gap-gutter-xs rounded-md border border-dark-outline-variant bg-dark-surface-container-lowest p-gutter-xs sm:flex"
			>
				<button
					type="button"
					onclick={() => {
						navSection = 'overview';
						document.getElementById('telemetry-strip')?.scrollIntoView({ behavior: 'smooth' });
					}}
					class="rounded px-gutter-md py-gutter-xs font-label text-label-lg transition-colors duration-state-change {navSection ===
					'overview'
						? 'bg-dark-surface-container-high text-dark-on-surface'
						: 'text-dark-on-surface-variant hover:text-dark-on-surface'}"
				>
					Overview
				</button>
				<button
					type="button"
					onclick={() => {
						navSection = 'studio';
						document.getElementById('workbench-grid')?.scrollIntoView({ behavior: 'smooth' });
					}}
					class="rounded px-gutter-md py-gutter-xs font-label text-label-lg transition-colors duration-state-change {navSection ===
					'studio'
						? 'bg-dark-surface-container-high text-dark-on-surface'
						: 'text-dark-on-surface-variant hover:text-dark-on-surface'}"
				>
					Studio
				</button>
			</nav>
		</div>

		<!-- Global Telemetry & Primary Action -->
		<div class="flex flex-wrap items-center gap-gutter-sm">
			<span
				role="status"
				class="inline-flex items-center gap-gutter-sm rounded border border-dark-outline-variant bg-dark-surface-container-low px-gutter-md py-gutter-xs font-mono text-mono-sm {wsConnected
					? 'text-status-ok'
					: 'text-brand-amber'}"
			>
				<span
					class="h-2 w-2 rounded-full {wsConnected ? 'bg-status-ok' : 'bg-brand-amber'}"
					aria-hidden="true"
				></span>
				<span>{wsConnected ? 'WS CONNECTED' : 'WS OFFLINE'}</span>
			</span>

			<div
				class="hidden items-center gap-gutter-xs rounded border border-dark-outline-variant bg-dark-surface-container-low px-gutter-md py-gutter-xs font-mono text-mono-sm text-dark-on-surface-variant md:inline-flex"
			>
				<span>TENANT</span>
				<input
					aria-label="Logical Tenant ID"
					class="w-20 bg-transparent font-mono text-mono-sm text-dark-on-surface outline-none focus:text-dark-primary"
					bind:value={tenantId}
				/>
			</div>

			<button
				type="button"
				aria-pressed={newAllowInternet}
				onclick={() => (newAllowInternet = !newAllowInternet)}
				class="inline-flex items-center gap-gutter-xs rounded border border-dark-outline-variant px-gutter-md py-gutter-xs font-label text-label-lg transition-colors duration-state-change {newAllowInternet
					? 'bg-dark-secondary-container text-dark-secondary hover:bg-dark-surface-container-high'
					: 'bg-dark-surface-container-low text-brand-amber hover:bg-dark-surface-container-high'}"
			>
				{@render icon(newAllowInternet ? 'check_circle' : 'wifi_off', 'h-4 w-4 shrink-0')}
				<span>{newAllowInternet ? 'Internet' : 'Air-Gap'}</span>
			</button>

			<button
				type="button"
				onclick={handleCreateSandbox}
				disabled={bootingVm || daemonOffline}
				class="inline-flex items-center justify-center gap-gutter-sm rounded bg-dark-primary px-gutter-lg py-gutter-sm font-label text-label-lg text-dark-on-primary transition-colors duration-state-change hover:bg-dark-primary-container focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-dark-primary disabled:cursor-not-allowed disabled:opacity-50"
			>
				{#if bootingVm}
					<span class="spin-ring h-3.5 w-3.5 rounded-full border-2 border-dark-on-primary/30 border-t-dark-on-primary"></span>
					<span>Booting...</span>
				{:else}
					{@render icon('add', 'h-4 w-4 shrink-0')}
					<span>Boot MicroVM</span>
				{/if}
			</button>

			{#if sandboxes.length > 0}
				<button
					type="button"
					onclick={handleDestroyAll}
					class="inline-flex items-center justify-center rounded border border-dark-outline-variant bg-dark-error-container px-gutter-md py-gutter-sm font-label text-label-lg text-dark-on-error-container transition-colors duration-state-change hover:opacity-90"
				>
					Kill All
				</button>
			{/if}
		</div>
	</header>

	<!-- Main Content -->
	<main class="flex flex-1 flex-col gap-gutter-lg px-page-margin py-gutter-lg">
		{#if daemonOffline}
			<div
				class="flex flex-wrap items-center justify-between gap-gutter-md rounded-md border border-dark-error/40 bg-dark-error-container/60 px-gutter-lg py-gutter-sm text-body-md text-dark-on-error-container"
			>
				<div class="flex items-center gap-gutter-sm">
					{@render icon('warning', 'h-4 w-4 shrink-0')}
					<span>
						<strong>StrataVM daemon offline.</strong> Start it with
						<code class="rounded-sm bg-dark-surface-container-lowest px-gutter-sm py-0.5 font-mono text-mono-sm">
							sudo ./strata serve --port 8090
						</code>
					</span>
				</div>
				<button
					type="button"
					onclick={refreshFleet}
					class="rounded border border-dark-error/40 bg-dark-surface-container-low px-gutter-md py-gutter-xs font-label text-label-sm text-dark-on-surface hover:border-dark-primary"
				>
					RETRY
				</button>
			</div>
		{/if}

		{#if errorBanner}
			<div
				class="flex items-center justify-between gap-gutter-md rounded-md border border-dark-error/40 bg-dark-error-container/60 px-gutter-lg py-gutter-sm text-body-md text-dark-on-error-container"
			>
				<div><strong>Error:</strong> {errorBanner}</div>
				<button
					type="button"
					onclick={() => (errorBanner = '')}
					class="rounded border border-dark-error/40 bg-dark-surface-container-low px-gutter-md py-gutter-xs font-label text-label-sm text-dark-on-surface"
				>
					DISMISS
				</button>
			</div>
		{/if}

		<!-- Compact Fleet Telemetry & Quick Launch Strip -->
		<section
			id="telemetry-strip"
			aria-label="Fleet telemetry and quick benchmarks"
			class="grid grid-cols-1 items-stretch gap-gutter-md sm:grid-cols-2 lg:grid-cols-4"
		>
			<!-- Fleet Capacity -->
			<article
				class="flex h-full flex-col justify-between gap-gutter-sm rounded-md border border-dark-outline-variant bg-dark-surface-container-low p-gutter-md"
			>
				<header class="flex items-center justify-between gap-gutter-sm">
					<h2 class="font-label text-label-sm uppercase text-dark-on-surface-variant">
						Active MicroVM Fleet
					</h2>
					<span
						class="rounded-sm px-gutter-sm py-0.5 font-mono text-mono-sm {health?.kvm_available
							? 'bg-dark-secondary-container text-dark-secondary'
							: 'bg-dark-surface-container-high text-dark-on-surface-variant'}"
					>
						/dev/kvm {health ? (health.kvm_available ? 'OK' : 'NO') : '—'}
					</span>
				</header>
				<div class="flex items-baseline justify-between gap-gutter-sm">
					<p class="font-headline text-headline-lg tabular-nums text-dark-on-surface">
						{health ? health.active_sandboxes : sandboxes.length}
						<span class="font-mono text-body-md text-dark-on-surface-variant">
							/ {health ? health.max_sandboxes : 10} slots
						</span>
					</p>
					<span class="font-mono text-mono-sm tabular-nums text-dark-on-surface-variant">
						{health?.subnet || '172.16.0.1/16'}
					</span>
				</div>
				<div class="h-1.5 w-full overflow-hidden rounded-full bg-dark-surface-container-highest">
					<div
						class="h-full rounded-full bg-dark-primary transition-all duration-300"
						style="width: {Math.max(fleetUtilizationPct, sandboxes.length > 0 ? 10 : 0)}%;"
					></div>
				</div>
			</article>

			<!-- Avg Cold Boot -->
			<article
				class="flex h-full flex-col justify-between gap-gutter-sm rounded-md border border-dark-outline-variant bg-dark-surface-container-low p-gutter-md"
			>
				<header class="flex items-center justify-between gap-gutter-sm">
					<h2 class="font-label text-label-sm uppercase text-dark-on-surface-variant">
						Avg Cold Boot
					</h2>
					{@render icon('bolt', 'h-4 w-4 shrink-0 text-dark-primary')}
				</header>
				<p class="font-headline text-headline-lg tabular-nums text-dark-on-surface">
					{avgBootMs !== null ? avgBootMs : '—'}
					<span class="font-mono text-body-md text-dark-on-surface-variant">ms</span>
				</p>
				<p class="font-mono text-mono-sm tabular-nums text-dark-on-surface-variant">
					{lastBootMs !== null ? `Last: ${lastBootMs} ms` : 'Boot VM to measure'} · rootfs
					{!health ? '—' : health.rootfs_ready ? 'READY' : 'MISSING'}
				</p>
			</article>

			<!-- Host Firewall -->
			<article
				class="flex h-full flex-col justify-between gap-gutter-sm rounded-md border border-dark-outline-variant bg-dark-surface-container-low p-gutter-md"
			>
				<header class="flex items-center justify-between gap-gutter-sm">
					<h2 class="font-label text-label-sm uppercase text-dark-on-surface-variant">
						Host Firewall
					</h2>
					<span
						class="rounded-sm bg-dark-secondary-container px-gutter-sm py-0.5 font-mono text-mono-sm text-dark-secondary"
					>
						DROP
					</span>
				</header>
				<p class="font-headline text-headline-md text-dark-on-surface">STRATA · L2 Isolated</p>
				<p class="font-mono text-mono-sm tabular-nums text-dark-on-surface-variant">
					{airGappedCount} air-gapped · {bridgedCount} bridged
				</p>
			</article>

			<!-- Quick Actions -->
			<article
				class="flex h-full flex-col justify-between gap-gutter-sm rounded-md border border-dark-outline-variant bg-dark-surface-container-low p-gutter-md"
			>
				<header class="flex items-center justify-between gap-gutter-sm">
					<h2 class="font-label text-label-sm uppercase text-dark-on-surface-variant">
						Quick Launch
					</h2>
					<span class="font-mono text-mono-sm text-dark-on-surface-variant">6 runtimes</span>
				</header>
				<div class="flex flex-wrap items-center gap-gutter-xs">
					<button
						type="button"
						onclick={() => triggerQuickLaunch('race')}
						class="rounded border border-dark-outline-variant bg-dark-surface-container-high px-gutter-sm py-gutter-xs font-label text-label-sm text-dark-on-surface transition-colors duration-state-change hover:border-dark-primary"
					>
						4-Language Race
					</button>
					<button
						type="button"
						onclick={() => triggerQuickLaunch('node')}
						class="rounded border border-dark-outline-variant bg-dark-surface-container-high px-gutter-sm py-gutter-xs font-label text-label-sm text-dark-on-surface transition-colors duration-state-change hover:border-dark-primary"
					>
						Node.js App
					</button>
					<button
						type="button"
						onclick={() => triggerQuickLaunch('firewall')}
						class="rounded border border-dark-outline-variant bg-dark-surface-container-high px-gutter-sm py-gutter-xs font-label text-label-sm text-dark-on-surface transition-colors duration-state-change hover:border-dark-primary"
					>
						Security Suite
					</button>
				</div>
			</article>
		</section>

		<!-- Two-Column IDE Studio -->
		<div
			id="workbench-grid"
			class="grid flex-1 grid-cols-1 items-start gap-gutter-lg lg:grid-cols-12"
		>
			<!-- Left Resource Rail -->
			<aside aria-label="Sandbox resources" class="flex flex-col gap-gutter-md lg:col-span-3">
				<!-- Live MicroVMs -->
				<section
					class="flex flex-col gap-gutter-sm rounded-md border border-dark-outline-variant bg-dark-surface-container-low p-gutter-md"
				>
					<header class="flex items-center justify-between gap-gutter-sm">
						<h2 class="font-title text-title-md text-dark-on-surface">Live MicroVMs</h2>
						<span
							role="status"
							class="inline-flex items-center justify-center rounded-sm border border-dark-outline-variant bg-dark-surface-container-high px-gutter-sm py-0.5 font-mono text-mono-sm tabular-nums text-status-ok"
						>
							{sandboxes.length} running
						</span>
					</header>

					{#if sandboxes.length === 0}
						<p class="py-gutter-sm font-body text-body-sm text-dark-on-surface-variant">
							No active sandboxes. Click <strong class="text-dark-on-surface">Boot MicroVM</strong> or
							execute code to auto-provision one.
						</p>
					{:else}
						<div class="flex flex-col gap-gutter-xs">
							{#each sandboxes as sb (sb.id)}
								<div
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
									class="flex cursor-pointer flex-col gap-gutter-xs rounded border p-gutter-sm text-left transition-colors duration-state-change {selectedId ===
									sb.id
										? 'border-dark-primary bg-dark-surface-container-high'
										: 'border-dark-outline-variant bg-dark-surface-container hover:border-dark-outline'}"
								>
									<div class="flex w-full items-center justify-between gap-gutter-sm">
										<span class="flex items-center gap-gutter-xs font-mono text-mono-md text-dark-on-surface">
											<span
												class="h-2 w-2 rounded-full {sb.allow_internet
													? 'bg-status-ok'
													: 'bg-brand-amber'}"
												aria-hidden="true"
											></span>
											{sb.id}
										</span>
										<span
											class="font-mono text-mono-sm tabular-nums {sb.allow_internet
												? 'text-dark-primary'
												: 'text-brand-amber'}"
										>
											{sb.allow_internet ? `${sb.boot_time_ms} ms` : 'AIR-GAP'}
										</span>
									</div>

									<div class="flex items-center justify-between gap-gutter-xs">
										<span class="truncate font-mono text-mono-sm tabular-nums text-dark-on-surface-variant">
											{sb.ip_address} · {sb.cpu}vCPU/{sb.memory_mib}M
										</span>

										<div class="flex shrink-0 items-center gap-gutter-xs">
											<button
												type="button"
												title={sb.allow_internet ? 'Switch to Air-Gapped' : 'Enable Internet'}
												onclick={(e) => {
													e.stopPropagation();
													handleToggleInternet(sb);
												}}
												class="rounded-sm border border-dark-outline-variant bg-dark-surface-container-low px-1.5 py-0.5 font-mono text-mono-sm text-dark-on-surface-variant hover:border-dark-primary hover:text-dark-on-surface"
											>
												{sb.allow_internet ? 'NET' : 'GAP'}
											</button>
											<button
												type="button"
												title="Destroy {sb.id}"
												onclick={(e) => {
													e.stopPropagation();
													handleDestroySandbox(sb.id);
												}}
												class="rounded-sm border border-dark-outline-variant bg-dark-surface-container-low px-1.5 py-0.5 font-mono text-mono-sm text-dark-on-surface-variant hover:border-dark-error hover:text-dark-error"
											>
												✕
											</button>
										</div>
									</div>
								</div>
							{/each}
						</div>
					{/if}
				</section>

				<!-- Live Web Servers -->
				<section
					class="flex flex-col gap-gutter-sm rounded-md border border-dark-outline-variant bg-dark-surface-container-low p-gutter-md"
				>
					<header class="flex items-center justify-between gap-gutter-sm">
						<h2 class="font-title text-title-md text-dark-on-surface">Live Web Servers</h2>
						<span class="font-mono text-mono-sm text-dark-tertiary">
							{services.length} active
						</span>
					</header>

					{#if !selectedSandbox}
						<p class="font-body text-body-sm text-dark-on-surface-variant">
							Select a microVM to view running servers.
						</p>
					{:else if services.length === 0}
						<p class="font-body text-body-sm text-dark-on-surface-variant">
							No active servers. Run the <strong class="text-dark-on-surface">NODE</strong> preset to
							expose <code class="font-mono text-dark-on-surface">:3000</code>.
						</p>
					{:else}
						<div class="flex flex-col gap-gutter-xs">
							{#each services as svc (svc.name)}
								<div
									class="flex flex-col gap-gutter-xs rounded border border-dark-outline-variant bg-dark-surface-container p-gutter-sm transition-colors duration-state-change hover:border-dark-tertiary"
								>
									<div class="flex items-center justify-between gap-gutter-sm">
										<div class="flex flex-col gap-0.5">
											<span class="font-mono text-mono-md text-dark-on-surface">
												{svc.name} ({svc.port ? `:${svc.port}` : svc.status})
											</span>
											<span class="font-mono text-mono-sm text-dark-on-surface-variant">
												{selectedSandbox.id} · {svc.status.toUpperCase()}
											</span>
										</div>
										{#if svc.port > 0 && svc.status === 'running'}
											<a
												href={getPreviewUrl(selectedSandbox.id, svc.port)}
												target="_blank"
												rel="noreferrer"
												title="Open in new tab"
												class="text-dark-tertiary hover:text-dark-on-surface"
											>
												{@render icon('open_in_new', 'h-4 w-4 shrink-0')}
											</a>
										{/if}
									</div>

									<div class="flex items-center gap-gutter-xs pt-0.5">
										{#if svc.port > 0 && svc.status === 'running'}
											<button
												type="button"
												onclick={() => openInlinePreview(selectedSandbox!.id, svc.name, svc.port)}
												class="rounded-sm border border-dark-outline-variant bg-dark-surface-container-high px-gutter-sm py-0.5 font-mono text-mono-sm text-dark-primary hover:border-dark-primary"
											>
												Preview
											</button>
										{/if}
										<button
											type="button"
											onclick={() =>
												(selectedServiceLogs = selectedServiceLogs?.name === svc.name ? null : svc)}
											class="rounded-sm border border-dark-outline-variant bg-dark-surface-container-low px-gutter-sm py-0.5 font-mono text-mono-sm text-dark-on-surface-variant hover:text-dark-on-surface"
										>
											Logs
										</button>
										<button
											type="button"
											onclick={() => handleStopService(svc.name)}
											class="ml-auto rounded-sm border border-dark-outline-variant bg-dark-surface-container-low px-gutter-sm py-0.5 font-mono text-mono-sm text-dark-error hover:border-dark-error"
										>
											Stop
										</button>
									</div>

									{#if selectedServiceLogs?.name === svc.name}
										<pre
											class="mt-1 max-h-32 overflow-auto rounded-sm border border-dark-outline-variant bg-dark-surface-container-lowest p-gutter-sm font-mono text-mono-sm whitespace-pre-wrap text-dark-on-surface-variant"
										>{svc.logs || '(no logs yet)'}</pre>
									{/if}
								</div>
							{/each}
						</div>
					{/if}
				</section>

				<!-- /workspace Files -->
				<section
					class="flex flex-col gap-gutter-sm rounded-md border border-dark-outline-variant bg-dark-surface-container-low p-gutter-md"
				>
					<header class="flex items-center justify-between gap-gutter-sm">
						<h2 class="font-title text-title-md text-dark-on-surface">/workspace Files</h2>
						<span class="font-mono text-mono-sm text-dark-on-surface-variant">
							{selectedSandbox ? selectedSandbox.id : 'none'}
						</span>
					</header>

					{#if selectedSandbox}
						<div class="flex items-center gap-gutter-xs">
							<label
								class="inline-flex flex-1 cursor-pointer items-center justify-center gap-gutter-xs rounded border border-dark-outline-variant bg-dark-surface-container px-gutter-sm py-gutter-xs font-mono text-mono-sm text-dark-on-surface transition-colors duration-state-change hover:border-dark-primary"
							>
								<input
									type="file"
									accept=".tar.gz,.tgz,application/gzip"
									class="sr-only"
									disabled={importingWorkspace}
									onchange={handleImportWorkspace}
								/>
								<span>{importingWorkspace ? 'Importing...' : 'Import .tar.gz'}</span>
							</label>
							<a
								href={getWorkspaceExportUrl(selectedSandbox.id)}
								download
								class="inline-flex flex-1 items-center justify-center gap-gutter-xs rounded border border-dark-primary/50 bg-dark-secondary-container px-gutter-sm py-gutter-xs font-mono text-mono-sm text-dark-primary transition-colors duration-state-change hover:border-dark-primary"
							>
								{@render icon('download', 'h-3.5 w-3.5 shrink-0')}
								<span>Export .tar.gz</span>
							</a>
						</div>
					{/if}

					{#if !selectedSandbox}
						<p class="font-body text-body-sm text-dark-on-surface-variant">
							Select a microVM to browse <code class="font-mono text-dark-on-surface">/workspace</code>.
						</p>
					{:else if workspaceFiles.length === 0}
						<p class="font-body text-body-sm text-dark-on-surface-variant">
							No files generated in <code class="font-mono text-dark-on-surface">/workspace</code> yet.
						</p>
					{:else}
						<ul class="flex flex-col gap-gutter-xs font-mono text-mono-sm">
							{#each workspaceFiles as f (f.path)}
								<li
									class="flex items-center justify-between gap-gutter-xs rounded px-gutter-sm py-gutter-xs {selectedFile?.path ===
									f.path
										? 'bg-dark-surface-container-high text-dark-on-surface'
										: 'text-dark-on-surface-variant hover:bg-dark-surface-container'}"
								>
									<button
										type="button"
										disabled={f.is_dir}
										onclick={() => handleOpenFile(f)}
										class="flex min-w-0 flex-1 items-center justify-between gap-gutter-xs text-left disabled:cursor-default"
									>
										<span class="flex min-w-0 items-center gap-gutter-xs">
											{@render icon(
												fileIconName(f),
												`h-3.5 w-3.5 shrink-0 ${isSvgFile(f.path) || f.path.endsWith('.py') ? 'text-dark-primary' : ''}`
											)}
											<span class="truncate">{f.path}</span>
										</span>
										{#if !f.is_dir}
											<span class="shrink-0 tabular-nums">{formatBytes(f.size)}</span>
										{/if}
									</button>
									{#if !f.is_dir}
										<a
											href={getFileDownloadUrl(selectedSandbox.id, f.path)}
											download
											title="Download {f.path}"
											class="shrink-0 text-dark-tertiary hover:text-dark-primary"
										>
											{@render icon('download', 'h-3.5 w-3.5 shrink-0')}
										</a>
									{/if}
								</li>
							{/each}
						</ul>
					{/if}

					{#if selectedFile && selectedSandbox}
						<div
							class="mt-1 flex flex-col gap-gutter-xs rounded border border-dark-outline-variant bg-dark-surface-container-lowest p-gutter-sm"
						>
							<div class="flex items-center justify-between gap-gutter-xs font-mono text-mono-sm">
								<span class="truncate text-dark-on-surface">{selectedFile.path}</span>
								<div class="flex shrink-0 items-center gap-gutter-sm">
									{#if isSvgFile(selectedFile.path)}
										<button
											type="button"
											onclick={() =>
												(svgViewMode = svgViewMode === 'rendered' ? 'source' : 'rendered')}
											class="text-dark-tertiary hover:text-dark-primary"
										>
											{svgViewMode === 'rendered' ? 'Source' : 'Render'}
										</button>
									{/if}
									<a
										href={getFileDownloadUrl(selectedSandbox.id, selectedFile.path)}
										download
										class="text-dark-primary hover:underline"
									>
										Download
									</a>
									<button
										type="button"
										onclick={() => (selectedFile = null)}
										class="text-dark-on-surface-variant hover:text-dark-on-surface"
									>
										✕
									</button>
								</div>
							</div>

							{#if isSvgFile(selectedFile.path) && selectedFile.content && svgViewMode === 'rendered'}
								<div
									class="flex justify-center rounded-sm border border-dark-outline-variant bg-dark-surface-container-low p-gutter-sm"
								>
									<img
										src={svgToDataUri(selectedFile.content)}
										alt={selectedFile.path}
										class="max-h-64 max-w-full rounded-sm"
									/>
								</div>
							{:else if imageMimeFromPath(selectedFile.path) && selectedFile.base64}
								<img
									src="data:{imageMimeFromPath(selectedFile.path)};base64,{selectedFile.base64}"
									alt={selectedFile.path}
									class="max-h-64 max-w-full rounded-sm"
								/>
							{:else}
								<pre
									class="max-h-52 overflow-auto font-mono text-mono-sm whitespace-pre-wrap text-dark-on-surface"
								>{selectedFile.content ?? '[binary file — click Download above]'}</pre>
							{/if}
						</div>
					{/if}
				</section>
			</aside>

			<!-- Right Main Studio Workbench -->
			<section aria-label="Execution workbench" class="flex flex-col gap-gutter-md lg:col-span-9">
				<!-- Collapsible Live Web App Preview Iframe -->
				{#if activePreview}
					<div
						class="overflow-hidden rounded-md border border-dark-tertiary bg-dark-surface-container-low"
					>
						<div
							class="flex flex-wrap items-center justify-between gap-gutter-sm border-b border-dark-outline-variant bg-dark-surface-container px-gutter-md py-gutter-sm"
						>
							<div class="flex items-center gap-gutter-sm font-mono text-mono-sm">
								<span class="h-2 w-2 rounded-full bg-status-ok" aria-hidden="true"></span>
								<span class="text-dark-primary">LIVE PREVIEW</span>
								<span class="text-dark-on-surface">{activePreview.name}</span>
								<span class="hidden text-dark-on-surface-variant sm:inline">
									{activePreview.url}
								</span>
							</div>
							<div class="flex items-center gap-gutter-xs font-mono text-mono-sm">
								<button
									type="button"
									onclick={() => (previewNonce += 1)}
									class="rounded border border-dark-outline-variant bg-dark-surface-container-low px-gutter-sm py-0.5 text-dark-on-surface hover:border-dark-primary"
								>
									Reload
								</button>
								<a
									href={activePreview.url}
									target="_blank"
									rel="noreferrer"
									class="rounded border border-dark-outline-variant bg-dark-surface-container-low px-gutter-sm py-0.5 text-dark-tertiary hover:border-dark-tertiary"
								>
									Open Tab ↗
								</a>
								<button
									type="button"
									onclick={() => (activePreview = null)}
									class="rounded border border-dark-outline-variant bg-dark-surface-container-low px-gutter-sm py-0.5 text-dark-on-surface-variant hover:text-dark-error"
								>
									Close
								</button>
							</div>
						</div>
						{#key previewNonce}
							<iframe
								src={activePreview.url}
								title="StrataVM Live App Preview"
								class="h-[360px] w-full bg-dark-surface-container-lowest"
							></iframe>
						{/key}
					</div>
				{/if}

				<!-- Workbench Mode Tabs & Telemetry Toggle -->
				<div class="flex flex-wrap items-center justify-between gap-gutter-md">
					<div
						role="tablist"
						aria-label="Workbench modes"
						class="inline-flex items-center gap-gutter-xs rounded-md border border-dark-outline-variant bg-dark-surface-container-low p-gutter-xs"
					>
						<button
							role="tab"
							type="button"
							aria-selected={activeTab === 'repl'}
							onclick={() => (activeTab = 'repl')}
							class="rounded px-gutter-md py-gutter-xs font-label text-label-lg transition-colors duration-state-change {activeTab ===
							'repl'
								? 'bg-dark-surface-container-high text-dark-on-surface'
								: 'text-dark-on-surface-variant hover:text-dark-on-surface'}"
						>
							REPL, Web Servers &amp; Security Suite
						</button>
						<button
							role="tab"
							type="button"
							aria-selected={activeTab === 'agent'}
							onclick={() => (activeTab = 'agent')}
							class="rounded px-gutter-md py-gutter-xs font-label text-label-lg transition-colors duration-state-change {activeTab ===
							'agent'
								? 'bg-dark-surface-container-high text-dark-on-surface'
								: 'text-dark-on-surface-variant hover:text-dark-on-surface'}"
						>
							Gemini Coding Agent
						</button>
					</div>

					<button
						type="button"
						onclick={() => (showActivityFeed = !showActivityFeed)}
						class="inline-flex items-center gap-gutter-sm rounded border border-dark-outline-variant bg-dark-surface-container-low px-gutter-md py-gutter-xs font-mono text-mono-sm text-dark-on-surface-variant transition-colors duration-state-change hover:text-dark-on-surface"
					>
						<span
							class="h-2 w-2 rounded-full {wsConnected ? 'bg-status-ok' : 'bg-brand-amber'}"
							aria-hidden="true"
						></span>
						<span>WS Stream ({liveEvents.length})</span>
					</button>
				</div>

				{#if activeTab === 'repl'}
					<!-- REPL & Security Panel -->
					<div
						role="tabpanel"
						class="flex flex-col overflow-hidden rounded-md border border-dark-outline-variant bg-dark-surface-container-low"
					>
						<!-- 1-Click Presets -->
						<div class="flex flex-col gap-gutter-sm border-b border-dark-outline-variant p-gutter-md">
							<span class="font-label text-label-sm uppercase text-dark-on-surface-variant">
								1-Click Web Server &amp; Adversarial Security Presets
							</span>
							<div class="flex flex-wrap items-center gap-gutter-xs">
								{#each securityPresets as sp (sp.id)}
									<button
										type="button"
										onclick={() => {
											replLang = sp.lang;
											replMode = sp.mode;
											replCode = sp.code;
										}}
										class="inline-flex items-center gap-gutter-xs rounded border border-dark-outline-variant bg-dark-surface-container px-gutter-sm py-gutter-xs font-body text-body-sm text-dark-on-surface transition-colors duration-state-change hover:border-dark-primary"
									>
										<span class="font-mono text-mono-sm {sp.badgeColor}">{sp.badge}</span>
										<span>{sp.label}</span>
									</button>
								{/each}
							</div>
						</div>

						<!-- Execution Toolbar -->
						<div
							class="flex flex-wrap items-center justify-between gap-gutter-sm border-b border-dark-outline-variant bg-dark-surface-container px-gutter-md py-gutter-sm"
						>
							<div class="flex flex-wrap items-center gap-gutter-sm">
								<label class="inline-flex items-center gap-gutter-xs">
									<span class="sr-only">Runtime</span>
									<select
										bind:value={replLang}
										class="stitch-select rounded border border-dark-outline-variant bg-dark-surface-container-low py-gutter-xs pl-gutter-md font-body text-body-md text-dark-on-surface outline-none focus:border-dark-primary"
									>
										<option value="python">Python 3.12</option>
										<option value="node">Node.js</option>
										<option value="cpp">C++20 (g++)</option>
										<option value="c">C (gcc)</option>
										<option value="go">Go</option>
										<option value="bash">Bash</option>
										<option value="sh">POSIX sh</option>
									</select>
								</label>

								<label class="inline-flex items-center gap-gutter-xs">
									<span class="sr-only">Execution Mode</span>
									<select
										bind:value={replMode}
										class="stitch-select rounded border border-dark-outline-variant bg-dark-surface-container-low py-gutter-xs pl-gutter-md font-body text-body-md text-dark-on-surface outline-none focus:border-dark-primary"
									>
										<option value="stateful">Stateful (Auto-boot VM)</option>
										<option value="service">Background Web Server (:port)</option>
										<option value="oneshot">Ephemeral (Destroy on exit)</option>
									</select>
								</label>

								{#if replMode === 'service'}
									<input
										aria-label="Service name"
										class="w-24 rounded border border-dark-outline-variant bg-dark-surface-container-low px-gutter-sm py-gutter-xs font-mono text-mono-sm text-dark-on-surface outline-none focus:border-dark-primary"
										placeholder="webapp"
										bind:value={replServiceName}
									/>
									<input
										aria-label="Service port"
										type="number"
										min="1024"
										max="65535"
										class="w-20 rounded border border-dark-outline-variant bg-dark-surface-container-low px-gutter-sm py-gutter-xs font-mono text-mono-sm text-dark-on-surface outline-none focus:border-dark-primary"
										bind:value={replServicePort}
									/>
								{/if}

								<span class="px-gutter-sm font-mono text-mono-sm text-dark-on-surface-variant">
									Target:
									<span class="text-dark-on-surface">
										{replMode === 'oneshot' ? 'ephemeral' : selectedId || 'auto-boot'}
									</span>
								</span>
							</div>

							<button
								type="button"
								onclick={handleRunRepl}
								disabled={replLoading}
								class="inline-flex items-center justify-center gap-gutter-sm rounded bg-dark-primary px-gutter-lg py-gutter-xs font-label text-label-lg text-dark-on-primary transition-colors duration-state-change hover:bg-dark-primary-container focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-dark-primary disabled:cursor-not-allowed disabled:opacity-50"
							>
								{#if replLoading}
									<span class="spin-ring h-3.5 w-3.5 rounded-full border-2 border-dark-on-primary/30 border-t-dark-on-primary"></span>
									<span>{replStatus || 'Running...'}</span>
								{:else}
									{@render icon(replMode === 'service' ? 'rocket_launch' : 'play_arrow', 'h-4 w-4 shrink-0')}
									<span>
										{replMode === 'service' ? 'Start Web Server' : 'Execute in MicroVM'}
									</span>
								{/if}
							</button>
						</div>

						<!-- Split Code Editor + Live Output -->
						<div
							class="grid grid-cols-1 divide-y divide-dark-outline-variant xl:grid-cols-12 xl:divide-x xl:divide-y-0"
						>
							<!-- Code Editor -->
							<div
								class="flex min-h-80 flex-col gap-gutter-sm bg-dark-surface-container-lowest p-gutter-md xl:col-span-7"
							>
								<div
									class="flex items-center justify-between font-mono text-mono-sm text-dark-on-surface-variant"
								>
									<span>{editorFilename}</span>
									<span>UTF-8 · LF</span>
								</div>
								<textarea
									aria-label="MicroVM code editor"
									rows="12"
									spellcheck="false"
									bind:value={replCode}
									class="w-full flex-1 resize-none border-0 bg-dark-surface-container-lowest p-0 font-mono text-mono-md leading-relaxed text-dark-on-surface outline-none focus:ring-0"
								></textarea>
							</div>

							<!-- Live Execution Output -->
							<div
								class="flex min-h-80 flex-col gap-gutter-sm bg-dark-surface-container-lowest p-gutter-md xl:col-span-5"
							>
								<div class="flex items-center justify-between gap-gutter-sm">
									<span class="font-label text-label-sm uppercase text-dark-on-surface-variant">
										MicroVM Output (stdout)
									</span>
									{#if replOutput}
										<span
											class="font-mono text-mono-sm tabular-nums {replOutput.exit_code === 0
												? 'text-status-ok'
												: 'text-dark-error'}"
										>
											exit {replOutput.exit_code} · {replOutput.duration_ms} ms{replOutput.boot_time_ms !==
											undefined
												? ` (boot ${replOutput.boot_time_ms} ms)`
												: ''}
										</span>
									{:else}
										<span class="font-mono text-mono-sm text-dark-on-surface-variant">ready</span>
									{/if}
								</div>

								<div class="flex-1 overflow-auto font-mono text-mono-sm leading-relaxed">
									<div class="mb-1 text-dark-on-surface-variant">$ {editorCmdPreview}</div>
									{#if replLoading}
										<div class="text-dark-tertiary">{replStatus || 'Executing inside KVM...'}</div>
									{:else if replOutput}
										{#if replOutput.stdout}
											<pre class="whitespace-pre-wrap break-words text-dark-on-surface">{replOutput.stdout}</pre>
										{/if}
										{#if replOutput.stderr}
											<pre class="mt-1 whitespace-pre-wrap break-words text-dark-error">{replOutput.stderr}</pre>
										{/if}
										{#if !replOutput.stdout && !replOutput.stderr}
											<span class="text-dark-on-surface-variant">(completed with no stdout)</span>
										{/if}
									{:else}
										<span class="text-dark-on-surface-variant">
											Click "Execute in MicroVM" to compile &amp; run inside Firecracker.
										</span>
									{/if}
								</div>
							</div>
						</div>

						<!-- Collapsible WebSocket Telemetry Drawer -->
						{#if showActivityFeed}
							<div
								class="flex flex-col gap-gutter-xs border-t border-dark-outline-variant bg-dark-surface-container px-gutter-md py-gutter-sm"
							>
								<div class="flex items-center justify-between">
									<span
										class="flex items-center gap-gutter-xs font-mono text-mono-sm text-dark-on-surface-variant"
									>
										<span
											class="h-2 w-2 rounded-full {wsConnected ? 'bg-status-ok' : 'bg-brand-amber'}"
											aria-hidden="true"
										></span>
										Engine WebSocket Telemetry · /ws/events
									</span>
									{#if liveEvents.length > 0}
										<button
											type="button"
											onclick={() => (liveEvents = [])}
											class="font-mono text-mono-sm text-dark-on-surface-variant hover:text-dark-on-surface"
										>
											Clear
										</button>
									{/if}
								</div>

								{#if liveEvents.length === 0}
									<div class="font-mono text-mono-sm text-dark-on-surface-variant">
										Waiting for live Firecracker microVM boot, exec, firewall, or service events...
									</div>
								{:else}
									<div
										class="flex max-h-28 flex-col gap-0.5 overflow-y-auto font-mono text-mono-sm tabular-nums"
									>
										{#each liveEvents.slice(0, 10) as ev}
											<div class="flex items-center gap-gutter-md">
												<span class="shrink-0 text-dark-on-surface-variant">
													{formatTime(ev.timestamp)}
												</span>
												<span class="w-28 shrink-0 {eventColorClass(ev.type)}">{ev.type}</span>
												{#if ev.sandbox_id}
													<span class="shrink-0 text-dark-secondary">{ev.sandbox_id}</span>
												{/if}
												<span class="truncate text-dark-on-surface">{ev.message}</span>
											</div>
										{/each}
									</div>
								{/if}
							</div>
						{/if}
					</div>
				{:else}
					<!-- Gemini Autonomous Coding Agent Panel -->
					<div
						role="tabpanel"
						class="flex flex-col overflow-hidden rounded-md border border-dark-outline-variant bg-dark-surface-container-low"
					>
						<div class="flex flex-col gap-gutter-md p-gutter-lg">
							<div class="flex flex-wrap items-center justify-between gap-gutter-sm">
								<div>
									<h3 class="font-headline text-headline-md text-dark-on-surface">
										Gemini Autonomous Agent
									</h3>
									<p class="font-body text-body-md text-dark-on-surface-variant">
										Give Gemini a polyglot task to compile, benchmark, chart, or serve live inside a
										disposable Firecracker microVM.
									</p>
								</div>
								<div class="flex items-center gap-gutter-sm">
									<input
										type="password"
										aria-label="Optional Gemini API Key"
										placeholder="GEMINI_API_KEY (optional if in .env)"
										bind:value={geminiApiKey}
										class="w-56 rounded border border-dark-outline-variant bg-dark-surface-container-lowest px-gutter-sm py-gutter-xs font-mono text-mono-sm text-dark-on-surface outline-none focus:border-dark-primary"
									/>
									<span class="font-mono text-mono-sm text-dark-tertiary">
										Sandbox: {selectedSandbox ? selectedSandbox.id : 'auto-boot'}
									</span>
								</div>
							</div>

							<!-- Agent Presets -->
							<div class="flex flex-wrap items-center gap-gutter-xs">
								{#each agentPresets as p}
									<button
										type="button"
										onclick={() => (agentPrompt = p.prompt)}
										class="inline-flex items-center gap-gutter-xs rounded border border-dark-outline-variant bg-dark-surface-container px-gutter-sm py-gutter-xs font-body text-body-sm text-dark-on-surface transition-colors duration-state-change hover:border-dark-primary"
									>
										<span class="font-mono text-mono-sm text-dark-primary">{p.tag}</span>
										<span>{p.label}</span>
									</button>
								{/each}
							</div>

							<!-- Prompt Input + Run / Stop -->
							<div class="flex flex-col gap-gutter-sm">
								<textarea
									rows="3"
									bind:value={agentPrompt}
									placeholder="Build a Go or Node.js HTTP server on :3000, run a 4-language benchmark, or generate an SVG chart..."
									class="w-full rounded border border-dark-outline-variant bg-dark-surface-container-lowest px-gutter-md py-gutter-sm font-body text-body-md text-dark-on-surface outline-none focus:border-dark-primary"
								></textarea>

								<div class="flex flex-wrap items-center gap-gutter-sm">
									<button
										type="button"
										onclick={handleRunAgent}
										disabled={agentLoading}
										class="inline-flex items-center gap-gutter-sm rounded bg-dark-primary px-gutter-lg py-gutter-sm font-label text-label-lg text-dark-on-primary transition-colors duration-state-change hover:bg-dark-primary-container disabled:cursor-not-allowed disabled:opacity-50"
									>
										{#if agentLoading}
											<span class="spin-ring h-3.5 w-3.5 rounded-full border-2 border-dark-on-primary/30 border-t-dark-on-primary"></span>
											<span>Running Agent...</span>
										{:else}
											{@render icon('play_arrow', 'h-4 w-4 shrink-0')}
											<span>Run Agent</span>
										{/if}
									</button>

									{#if agentLoading}
										<button
											type="button"
											onclick={handleCancelAgent}
											class="rounded border border-dark-outline-variant bg-dark-error-container px-gutter-md py-gutter-sm font-label text-label-lg text-dark-on-error-container"
										>
											Stop
										</button>
									{/if}

									{#if agentLoading && agentStatus}
										<span class="font-mono text-mono-sm text-dark-tertiary">{agentStatus}</span>
									{/if}
								</div>
							</div>

							<!-- Live Tool Execution Trace -->
							{#if agentSteps.length > 0}
								<div class="flex flex-col gap-gutter-sm pt-gutter-xs">
									<div class="flex items-center justify-between">
										<span class="font-label text-label-sm uppercase text-dark-on-surface-variant">
											MicroVM Tool-Execution Trace ({agentSteps.length})
										</span>
									</div>

									{#each agentSteps as step (step.index)}
										<div
											class="flex flex-col gap-gutter-xs rounded border p-gutter-md {step.running
												? 'border-dark-primary bg-dark-surface-container'
												: 'border-dark-outline-variant bg-dark-surface-container-lowest'}"
										>
											<div class="flex flex-wrap items-center justify-between gap-gutter-sm">
												<div class="flex items-center gap-gutter-sm font-mono text-mono-sm">
													<span class="text-dark-on-surface-variant">STEP {step.index + 1}</span>
													<span class="text-dark-primary">
														{step.tool}{step.language ? ` (${step.language})` : ''}{step.port
															? ` :${step.port}`
															: ''}
													</span>
												</div>
												<div class="flex items-center gap-gutter-sm">
													{#if step.running}
														<span class="font-mono text-mono-sm text-dark-tertiary">
															executing...
														</span>
													{:else if step.result}
														<span
															class="font-mono text-mono-sm tabular-nums {step.result.exit_code ===
															0
																? 'text-status-ok'
																: 'text-dark-error'}"
														>
															exit {step.result.exit_code} · {step.result.duration_ms} ms
														</span>
													{/if}
													{#if step.previewUrl && selectedId && step.port}
														<button
															type="button"
															onclick={() =>
																openInlinePreview(
																	selectedId,
																	step.serviceName || 'webapp',
																	step.port!
																)}
															class="rounded-sm bg-dark-primary px-gutter-sm py-0.5 font-mono text-mono-sm text-dark-on-primary"
														>
															Open Preview
														</button>
													{/if}
												</div>
											</div>

											<pre
												class="overflow-x-auto rounded-sm border border-dark-outline-variant bg-dark-surface-container-low p-gutter-sm font-mono text-mono-sm whitespace-pre-wrap break-words text-dark-on-surface"
											>{step.input}</pre>

											{#if step.result?.stdout}
												<pre
													class="overflow-x-auto rounded-sm border-l-2 border-status-ok bg-dark-surface-container p-gutter-sm font-mono text-mono-sm whitespace-pre-wrap break-words text-dark-on-surface"
												>{step.result.stdout}</pre>
											{/if}
											{#if step.result?.stderr}
												<pre
													class="overflow-x-auto rounded-sm border-l-2 border-dark-error bg-dark-surface-container p-gutter-sm font-mono text-mono-sm whitespace-pre-wrap break-words text-dark-error"
												>{step.result.stderr}</pre>
											{/if}
										</div>
									{/each}
								</div>
							{/if}

							{#if agentAnswer}
								<div
									class="rounded border border-dark-primary/50 bg-dark-surface-container p-gutter-md"
								>
									<div class="mb-gutter-xs flex items-center justify-between">
										<span class="font-label text-label-sm uppercase text-dark-primary">
											Gemini Summary
										</span>
										{#if agentModel}
											<span class="font-mono text-mono-sm text-dark-on-surface-variant">
												{agentModel}
											</span>
										{/if}
									</div>
									<!-- Safe: renderMarkdown HTML-escapes all text before emitting tags -->
									<div class="md-content font-body text-body-md text-dark-on-surface">
										{@html agentAnswerHtml}
									</div>
								</div>
							{/if}
						</div>

						{#if showActivityFeed}
							<div
								class="flex flex-col gap-gutter-xs border-t border-dark-outline-variant bg-dark-surface-container px-gutter-md py-gutter-sm"
							>
								<div class="flex items-center justify-between">
									<span
										class="flex items-center gap-gutter-xs font-mono text-mono-sm text-dark-on-surface-variant"
									>
										<span
											class="h-2 w-2 rounded-full {wsConnected ? 'bg-status-ok' : 'bg-brand-amber'}"
											aria-hidden="true"
										></span>
										Engine WebSocket Telemetry · /ws/events
									</span>
									{#if liveEvents.length > 0}
										<button
											type="button"
											onclick={() => (liveEvents = [])}
											class="font-mono text-mono-sm text-dark-on-surface-variant hover:text-dark-on-surface"
										>
											Clear
										</button>
									{/if}
								</div>
								{#if liveEvents.length === 0}
									<div class="font-mono text-mono-sm text-dark-on-surface-variant">
										Waiting for live Firecracker events...
									</div>
								{:else}
									<div
										class="flex max-h-28 flex-col gap-0.5 overflow-y-auto font-mono text-mono-sm tabular-nums"
									>
										{#each liveEvents.slice(0, 10) as ev}
											<div class="flex items-center gap-gutter-md">
												<span class="shrink-0 text-dark-on-surface-variant">
													{formatTime(ev.timestamp)}
												</span>
												<span class="w-28 shrink-0 {eventColorClass(ev.type)}">{ev.type}</span>
												{#if ev.sandbox_id}
													<span class="shrink-0 text-dark-secondary">{ev.sandbox_id}</span>
												{/if}
												<span class="truncate text-dark-on-surface">{ev.message}</span>
											</div>
										{/each}
									</div>
								{/if}
							</div>
						{/if}
					</div>
				{/if}
			</section>
		</div>
	</main>
</div>
