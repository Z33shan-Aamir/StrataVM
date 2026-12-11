<script lang="ts">
	import { onMount } from 'svelte';
	import {
		strataApi,
		type ExecResult,
		type FileContent,
		type FileEntry,
		type HealthStatus,
		type SandboxInfo
	} from '$lib/strata';

	interface AgentStep {
		tool: 'execute_python' | 'execute_shell';
		input: string;
		result: ExecResult;
	}

	let health = $state<HealthStatus | null>(null);
	let daemonOffline = $state(false);
	let sandboxes = $state<SandboxInfo[]>([]);
	let selectedId = $state<string>('');
	let tenantId = $state('default');
	let newAllowInternet = $state(true);

	let activeTab = $state<'agent' | 'repl'>('agent');
	let geminiApiKey = $state('');
	let agentPrompt = $state(
		'Generate 400 synthetic e-commerce orders in Python, detect suspicious price anomalies using z-scores, save a JSON summary to /workspace/anomalies.json, and report key findings.'
	);
	let agentLoading = $state(false);
	let agentSteps = $state<AgentStep[]>([]);
	let agentAnswer = $state('');
	let errorBanner = $state('');

	let replLang = $state<'python' | 'sh'>('python');
	let replMode = $state<'stateful' | 'oneshot'>('stateful');
	let replCode = $state(
		`import os, platform, socket\nprint("Kernel:", platform.release())\nprint("Hostname:", socket.gethostname())\nprint("PID 1Isolate / CPUs:", os.cpu_count())`
	);
	let replLoading = $state(false);
	let replOutput = $state<(ExecResult & { boot_time_ms?: number; sandbox_id?: string }) | null>(
		null
	);

	let workspaceFiles = $state<FileEntry[]>([]);
	let selectedFile = $state<FileContent | null>(null);
	let bootingVm = $state(false);

	let selectedSandbox = $derived(sandboxes.find((s) => s.id === selectedId) || null);

	const agentPresets = [
		{
			label: 'Anomaly Detection + File Artifact',
			prompt:
				'Generate 400 synthetic e-commerce orders in Python, detect suspicious price anomalies using z-scores, save a JSON summary to /workspace/anomalies.json, and report key findings.'
		},
		{
			label: 'Self-Healing Buggy Code Challenge',
			prompt:
				'Write a Python script in /workspace/solver.py that computes the first 30 Catalan numbers, runs unit assertions, and writes an SVG bar chart of the first 10 values to /workspace/catalan.svg.'
		},
		{
			label: 'Live Web Fetch + Parse (Internet On)',
			prompt:
				'Fetch https://example.com using Python urllib, measure response latency, extract the page title and headers, save them to /workspace/site_report.json, and summarize.'
		}
	];

	const securityPresets: Array<{
		label: string;
		badge: string;
		lang: 'python' | 'sh';
		code: string;
	}> = [
		{
			label: 'Host Port Escape Probe',
			badge: 'Firewall Test',
			lang: 'python',
			code: `import socket\n\n# Attempt lateral movement from inside the microVM to host services\ntargets = [("172.16.0.1", 8090, "Strata Fiber API"), ("172.16.0.1", 5173, "SvelteKit UI"), ("172.16.0.1", 22, "Host SSH")]\nfor host, port, name in targets:\n    s = socket.socket()\n    s.settimeout(1.2)\n    try:\n        s.connect((host, port))\n        print(f"[BREACH] Connected to {name} ({host}:{port})")\n    except Exception as e:\n        print(f"[BLOCKED] {name} ({host}:{port}) -> {type(e).__name__}: {e}")\n    finally:\n        s.close()`
		},
		{
			label: 'Outbound Internet Check (3-Packet Ping)',
			badge: 'Toggle Test',
			lang: 'python',
			code: `import subprocess\n\ntarget = "1.1.1.1"\npackets = 3\nprint(f"Sending {packets} ICMP packets to {target} (auto-cancels after {packets} packets)...")\ntry:\n    res = subprocess.run(\n        ["ping", "-c", str(packets), "-W", "2", target],\n        capture_output=True,\n        text=True,\n        timeout=8,\n    )\n    if res.returncode == 0:\n        print("[INTERNET ALLOWED]\\n" + res.stdout.strip())\n    else:\n        out = (res.stdout + "\\n" + res.stderr).strip()\n        print("[AIR-GAPPED / BLOCKED]\\n" + out)\nexcept subprocess.TimeoutExpired:\n    print("[AIR-GAPPED / TIMED OUT] Packets were dropped before receiving a reply.")`
		},
		{
			label: 'Fork Bomb Containment',
			badge: 'ulimit + KVM',
			lang: 'sh',
			code: `echo "Process limit inside microVM: $(ulimit -u)"\npython3 -c '
import subprocess
procs = []
try:
    for i in range(400):
        procs.append(subprocess.Popen(["sleep", "2"]))
except Exception as e:
    print(f"[CONTAINED] Kernel stopped spawn at {len(procs)} processes: {e}")
finally:
    for p in procs:
        p.kill()
'`
		},
		{
			label: 'Destructive Wipe (rm -rf /workspace & /bin)',
			badge: 'CoW Isolation',
			lang: 'sh',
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
			} else if (!selectedId && sandboxes.length > 0) {
				selectedId = sandboxes[0].id;
			}

			if (selectedId) {
				await refreshFiles(selectedId);
			} else {
				workspaceFiles = [];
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
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		}
	}

	async function handleRunAgent() {
		errorBanner = '';
		agentLoading = true;
		agentSteps = [];
		agentAnswer = '';
		try {
			if (geminiApiKey) {
				sessionStorage.setItem('strata_gemini_key', geminiApiKey);
			}
			const res = await fetch('/api/agent', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({
					prompt: agentPrompt,
					sandboxId: selectedId || undefined,
					tenantId: tenantId || 'default',
					allowInternet: newAllowInternet,
					apiKey: geminiApiKey || undefined
				})
			});
			const data = await res.json();
			if (!res.ok) {
				throw new Error(data.error || `Agent request failed (${res.status})`);
			}
			agentSteps = data.steps || [];
			agentAnswer = data.answer || '';
			if (data.sandbox?.id) {
				selectedId = data.sandbox.id;
			}
			await refreshFleet();
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		} finally {
			agentLoading = false;
		}
	}

	async function handleRunRepl() {
		errorBanner = '';
		replLoading = true;
		replOutput = null;
		try {
			if (replMode === 'oneshot') {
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
				const res = await strataApi.exec(targetId, {
					language: replLang,
					code: replCode,
					timeout_ms: 20000
				});
				replOutput = { ...res, boot_time_ms: bootMs, sandbox_id: targetId };
			}
			await refreshFleet();
		} catch (e) {
			errorBanner = e instanceof Error ? e.message : String(e);
		} finally {
			replLoading = false;
		}
	}

	onMount(() => {
		const savedKey = sessionStorage.getItem('strata_gemini_key');
		if (savedKey) geminiApiKey = savedKey;
		refreshFleet();
		const timer = setInterval(refreshFleet, 5000);
		return () => clearInterval(timer);
	});
</script>

<div class="shell">
	<header class="topbar">
		<div class="brand">
			<span class="logo-dot"></span>
			<div>
				<h1>StrataVM <span class="sub">AI Sandbox Engine</span></h1>
				<p>Hardware-Isolated Firecracker MicroVMs · Go Fiber + Google Gemini</p>
			</div>
		</div>

		<div class="telemetry">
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
									refreshFiles(sb.id);
								}}
								onkeydown={(e) => {
									if (e.key === 'Enter') {
										selectedId = sb.id;
										refreshFiles(sb.id);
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
					<h2>/workspace Files</h2>
					{#if selectedSandbox}
						<button class="link-btn" onclick={() => refreshFiles(selectedSandbox!.id)}>Refresh</button>
					{/if}
				</div>

				{#if !selectedSandbox}
					<p class="empty">Select a microVM to inspect its isolated filesystem.</p>
				{:else if workspaceFiles.length === 0}
					<p class="empty">No files in <code>/workspace</code> yet.</p>
				{:else}
					<ul class="file-list">
						{#each workspaceFiles as f (f.path)}
							<li>
								<button
									class="file-btn"
									disabled={f.is_dir}
									onclick={() => handleOpenFile(f)}
								>
									<code>{f.is_dir ? '📁 ' : '📄 '}{f.path}</code>
									{#if !f.is_dir}
										<span class="muted">{f.size} B</span>
									{/if}
								</button>
							</li>
						{/each}
					</ul>
				{/if}

				{#if selectedFile}
					<div class="file-preview">
						<div class="preview-head">
							<code>/workspace/{selectedFile.path}</code>
							<button class="link-btn" onclick={() => (selectedFile = null)}>Close</button>
						</div>
						{#if selectedFile.path.endsWith('.png') && selectedFile.base64}
							<img
								src="data:image/png;base64,{selectedFile.base64}"
								alt={selectedFile.path}
								class="preview-img"
							/>
						{:else}
							<pre>{selectedFile.content ?? '[binary file]'}</pre>
						{/if}
					</div>
				{/if}
			</section>
		</aside>

		<main class="main-stage">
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
					🛡️ Direct REPL & Adversarial Torture Suite
				</button>
			</div>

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
							Target: {selectedSandbox ? `${selectedSandbox.id} (${selectedSandbox.ip_address})` : 'Auto-boot new microVM'}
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
						placeholder="Ask Gemini to write, execute, and verify Python/Shell tasks inside an isolated Firecracker microVM..."
						bind:value={agentPrompt}
					></textarea>

					<div class="action-bar">
						<button class="btn primary" onclick={handleRunAgent} disabled={agentLoading}>
							{agentLoading ? 'Executing in Firecracker MicroVM...' : 'Run Gemini Agent in MicroVM'}
						</button>
					</div>

					{#if agentSteps.length > 0}
						<div class="trace-list">
							<h3>MicroVM Tool-Execution Trace ({agentSteps.length} step{agentSteps.length === 1 ? '' : 's'})</h3>
							{#each agentSteps as step, idx}
								<div class="trace-card">
									<div class="trace-head">
										<span class="step-num">Step {idx + 1}</span>
										<code>{step.tool}</code>
										<span class="badge {step.result.exit_code === 0 ? 'ok' : 'danger'}">
											exit {step.result.exit_code} · {step.result.duration_ms} ms
										</span>
									</div>
									<pre class="code-block">{step.input}</pre>
									{#if step.result.stdout}
										<pre class="out-block">{step.result.stdout}</pre>
									{/if}
									{#if step.result.stderr}
										<pre class="err-block">{step.result.stderr}</pre>
									{/if}
								</div>
							{/each}
						</div>
					{/if}

					{#if agentAnswer}
						<div class="answer-card">
							<h3>Gemini Response</h3>
							<div class="answer-body">{agentAnswer}</div>
						</div>
					{/if}
				</section>
			{:else}
				<section class="panel stage-panel">
					<div class="preset-section">
						<span class="muted">1-Click Adversarial Security Demos:</span>
						<div class="preset-row">
							{#each securityPresets as sp}
								<button
									class="chip warn-chip"
									onclick={() => {
										replLang = sp.lang;
										replCode = sp.code;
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
								Stateful ({selectedSandbox ? selectedSandbox.id : 'Auto-boot VM'})
							</option>
							<option value="oneshot">One-Shot Ephemeral (Boot → Exec → Destroy)</option>
						</select>

						<button class="btn primary" onclick={handleRunRepl} disabled={replLoading}>
							{replLoading ? 'Running...' : '▶ Execute in MicroVM'}
						</button>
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
		gap: 0.6rem;
	}

	.workspace-grid {
		display: grid;
		grid-template-columns: 330px 1fr;
		gap: 1rem;
		padding: 1rem 1.4rem;
		flex: 1;
	}

	@media (max-width: 960px) {
		.workspace-grid {
			grid-template-columns: 1fr;
		}
	}

	.sidebar {
		display: flex;
		flex-direction: column;
		gap: 1rem;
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

	.vm-card {
		background: #131c31;
		border: 1px solid #25324d;
		border-radius: 8px;
		padding: 0.7rem;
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
		max-width: 260px;
	}

	.vm-actions {
		display: flex;
		justify-content: space-between;
		gap: 0.4rem;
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

	.tabs {
		display: flex;
		gap: 0.5rem;
		margin-bottom: 0.75rem;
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

	.badge {
		font-size: 0.74rem;
		padding: 0.2rem 0.55rem;
		border-radius: 999px;
		font-weight: 600;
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

	.trace-head {
		display: flex;
		align-items: center;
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

	.file-btn {
		width: 100%;
		display: flex;
		justify-content: space-between;
		align-items: center;
		background: #131c31;
		border: 1px solid #1e293b;
		border-radius: 6px;
		padding: 0.38rem 0.55rem;
		color: #e2e8f0;
		font-size: 0.78rem;
		cursor: pointer;
		text-align: left;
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
		font-size: 0.76rem;
		margin-bottom: 0.4rem;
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
