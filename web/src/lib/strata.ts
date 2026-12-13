import { env } from '$env/dynamic/public';

export interface HealthStatus {
	status: string;
	active_sandboxes: number;
	max_sandboxes: number;
	bridge: string;
	subnet: string;
	kvm_available: boolean;
	rootfs_ready: boolean;
	kernel_ready: boolean;
}

export interface SandboxInfo {
	id: string;
	name: string;
	tenant_id: string;
	status: string;
	ip_address: string;
	tap_device: string;
	bridge: string;
	cpu: number;
	memory_mib: number;
	allow_internet: boolean;
	boot_time_ms: number;
	pid: number;
	created_at: string;
	last_used_at: string;
	expires_at: string;
	ttl_sec: number;
}

export interface ExecResult {
	stdout: string;
	stderr: string;
	exit_code: number;
	duration_ms: number;
	timed_out: boolean;
}

export interface RunOnceResult extends ExecResult {
	sandbox_id: string;
	boot_time_ms: number;
}

export interface FileEntry {
	path: string;
	size: number;
	is_dir: boolean;
	mod_time: string;
}

export interface FileContent {
	path: string;
	content?: string;
	base64?: string;
	is_binary: boolean;
	size: number;
}

export interface ServiceInfo {
	name: string;
	port: number;
	pid: number;
	status: string;
	exit_code?: number;
	started_at: string;
	logs: string;
	preview_url?: string;
}

export interface EngineEvent {
	timestamp: string;
	type: string;
	sandbox_id?: string;
	message: string;
	meta?: Record<string, unknown>;
}

export function getPublicDaemonUrl(): string {
	return (env.PUBLIC_STRATA_API_URL || 'http://localhost:8090').replace(/\/+$/, '');
}

export function getPreviewUrl(id: string, port: number): string {
	return `${getPublicDaemonUrl()}/preview/${encodeURIComponent(id)}/${port}/`;
}

export function getFileDownloadUrl(id: string, filePath: string): string {
	return `/strata-api/sandboxes/${encodeURIComponent(id)}/files/download?path=${encodeURIComponent(filePath)}`;
}

export function getWorkspaceExportUrl(id: string): string {
	return `/strata-api/sandboxes/${encodeURIComponent(id)}/workspace/export`;
}

export function getEventsWsUrl(): string {
	const base = getPublicDaemonUrl();
	return base.replace(/^http/i, 'ws') + '/ws/events';
}

export function getStrataBaseUrl(): string {
	// In the browser, route through SvelteKit's same-origin proxy (/strata-api -> :8090/api)
	// so CORS/Private-Network-Access restrictions can never block UI requests.
	if (typeof window !== 'undefined') {
		return '/strata-api';
	}
	return (env.PUBLIC_STRATA_API_URL || 'http://localhost:8090').replace(/\/+$/, '');
}

async function strataFetch<T>(
	path: string,
	init: RequestInit = {},
	tenantId?: string,
	baseUrl = getStrataBaseUrl()
): Promise<T> {
	const headers = new Headers(init.headers || {});
	if (init.body && !headers.has('Content-Type')) {
		headers.set('Content-Type', 'application/json');
	}
	if (tenantId) {
		headers.set('X-Tenant-ID', tenantId);
	}

	const normalizedPath = baseUrl === '/strata-api' ? path.replace(/^\/api/, '') : path;
	const res = await fetch(`${baseUrl}${normalizedPath}`, { ...init, headers });
	const text = await res.text();
	let parsed: unknown = null;
	if (text) {
		try {
			parsed = JSON.parse(text);
		} catch {
			parsed = { error: text };
		}
	}

	if (!res.ok) {
		const msg =
			parsed && typeof parsed === 'object' && 'error' in parsed && typeof parsed.error === 'string'
				? parsed.error
				: `StrataVM HTTP ${res.status}`;
		throw new Error(msg);
	}
	return parsed as T;
}

export const strataApi = {
	health: (baseUrl?: string) => strataFetch<HealthStatus>('/api/health', {}, undefined, baseUrl),

	listSandboxes: (tenantId?: string, baseUrl?: string) => {
		const qs = tenantId ? `?tenant_id=${encodeURIComponent(tenantId)}` : '';
		return strataFetch<{ sandboxes: SandboxInfo[]; count: number }>(
			`/api/sandboxes${qs}`,
			{},
			tenantId,
			baseUrl
		);
	},

	createSandbox: (
		opts: {
			tenant_id?: string;
			cpu?: number;
			memory_mb?: number;
			ttl_sec?: number;
			allow_internet?: boolean;
		},
		baseUrl?: string
	) =>
		strataFetch<SandboxInfo>(
			'/api/sandboxes',
			{
				method: 'POST',
				body: JSON.stringify(opts)
			},
			opts.tenant_id,
			baseUrl
		),

	destroySandbox: (id: string, baseUrl?: string) =>
		strataFetch<{ deleted: string }>(
			`/api/sandboxes/${encodeURIComponent(id)}`,
			{ method: 'DELETE' },
			undefined,
			baseUrl
		),

	destroyAll: (baseUrl?: string) =>
		strataFetch<{ destroyed: number }>(
			'/api/sandboxes',
			{ method: 'DELETE' },
			undefined,
			baseUrl
		),

	setInternet: (id: string, allowInternet: boolean, baseUrl?: string) =>
		strataFetch<SandboxInfo>(
			`/api/sandboxes/${encodeURIComponent(id)}/internet`,
			{
				method: 'POST',
				body: JSON.stringify({ allow_internet: allowInternet })
			},
			undefined,
			baseUrl
		),

	exec: (
		id: string,
		payload: { language: string; code: string; timeout_ms?: number },
		baseUrl?: string
	) =>
		strataFetch<ExecResult>(
			`/api/sandboxes/${encodeURIComponent(id)}/exec`,
			{
				method: 'POST',
				body: JSON.stringify(payload)
			},
			undefined,
			baseUrl
		),

	runOnce: (
		payload: {
			tenant_id?: string;
			language: string;
			code: string;
			timeout_ms?: number;
			allow_internet?: boolean;
		},
		baseUrl?: string
	) =>
		strataFetch<RunOnceResult>(
			'/api/run',
			{
				method: 'POST',
				body: JSON.stringify(payload)
			},
			payload.tenant_id,
			baseUrl
		),

	listFiles: (id: string, baseUrl?: string) =>
		strataFetch<{ files: FileEntry[] }>(
			`/api/sandboxes/${encodeURIComponent(id)}/files`,
			{},
			undefined,
			baseUrl
		),

	readFile: (id: string, filePath: string, baseUrl?: string) =>
		strataFetch<FileContent>(
			`/api/sandboxes/${encodeURIComponent(id)}/files/content?path=${encodeURIComponent(filePath)}`,
			{},
			undefined,
			baseUrl
		),

	listServices: (id: string, baseUrl?: string) =>
		strataFetch<{ services: ServiceInfo[] }>(
			`/api/sandboxes/${encodeURIComponent(id)}/services`,
			{},
			undefined,
			baseUrl
		),

	startService: (
		id: string,
		payload: { name: string; port: number; language: string; code: string },
		baseUrl?: string
	) =>
		strataFetch<ServiceInfo>(
			`/api/sandboxes/${encodeURIComponent(id)}/services`,
			{
				method: 'POST',
				body: JSON.stringify(payload)
			},
			undefined,
			baseUrl
		),

	stopService: (id: string, name: string, baseUrl?: string) =>
		strataFetch<{ stopped: string }>(
			`/api/sandboxes/${encodeURIComponent(id)}/services/${encodeURIComponent(name)}`,
			{ method: 'DELETE' },
			undefined,
			baseUrl
		),

	importWorkspace: async (
		id: string,
		file: File
	): Promise<{ imported_files: number; bytes: number }> => {
		const res = await fetch(`/strata-api/sandboxes/${encodeURIComponent(id)}/workspace/import`, {
			method: 'POST',
			headers: { 'Content-Type': 'application/gzip' },
			body: await file.arrayBuffer()
		});
		const text = await res.text();
		let data: unknown = null;
		try {
			data = text ? JSON.parse(text) : null;
		} catch {
			data = text;
		}
		if (!res.ok) {
			const msg =
				typeof data === 'object' && data && 'error' in data
					? String((data as { error: unknown }).error)
					: `HTTP ${res.status}`;
			throw new Error(msg);
		}
		return data as { imported_files: number; bytes: number };
	}
};
