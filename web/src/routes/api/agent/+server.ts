import { json, type RequestHandler } from '@sveltejs/kit';
import { env as privateEnv } from '$env/dynamic/private';
import { env as publicEnv } from '$env/dynamic/public';
import { GoogleGenAI, Type, type Content, type FunctionDeclaration, type Part } from '@google/genai';
import { strataApi, type ExecResult, type FileEntry, type SandboxInfo } from '$lib/strata';

export interface AgentStep {
	tool: 'execute_python' | 'execute_shell';
	input: string;
	result: ExecResult;
}

const executePythonDecl: FunctionDeclaration = {
	name: 'execute_python',
	description:
		'Execute Python 3 code inside an isolated StrataVM Firecracker microVM (/workspace). Each call runs a fresh python3 process, while any files saved in /workspace persist across calls.',
	parameters: {
		type: Type.OBJECT,
		properties: {
			code: {
				type: Type.STRING,
				description: 'Complete Python 3 source code to run'
			}
		},
		required: ['code']
	}
};

const executeShellDecl: FunctionDeclaration = {
	name: 'execute_shell',
	description:
		'Execute a POSIX shell command (/bin/sh) inside the StrataVM Firecracker microVM (/workspace), e.g. for installing packages with pip, inspecting files, or running CLI utilities.',
	parameters: {
		type: Type.OBJECT,
		properties: {
			command: {
				type: Type.STRING,
				description: 'Shell command string to execute in /workspace'
			}
		},
		required: ['command']
	}
};

export const POST: RequestHandler = async ({ request }) => {
	try {
		const body = (await request.json()) as {
			prompt?: string;
			sandboxId?: string;
			tenantId?: string;
			allowInternet?: boolean;
			apiKey?: string;
			model?: string;
		};

		const prompt = (body.prompt || '').trim();
		if (!prompt) {
			return json({ error: 'Prompt is required.' }, { status: 400 });
		}

		const apiKey = (body.apiKey || privateEnv.GEMINI_API_KEY || '').trim();
		if (!apiKey) {
			return json(
				{
					error:
						'GEMINI_API_KEY is not configured. Set GEMINI_API_KEY in web/.env or paste an API key in the Studio header.'
				},
				{ status: 400 }
			);
		}

		const strataUrl = (publicEnv.PUBLIC_STRATA_API_URL || 'http://localhost:8090').replace(
			/\/+$/,
			''
		);
		const tenantId = (body.tenantId || 'default').trim();

		// Reuse existing stateful sandbox or boot a fresh Firecracker microVM automatically.
		let sandbox: SandboxInfo | null = null;
		if (body.sandboxId) {
			const list = await strataApi.listSandboxes(undefined, strataUrl);
			sandbox = list.sandboxes.find((s) => s.id === body.sandboxId) || null;
		}
		if (!sandbox) {
			sandbox = await strataApi.createSandbox(
				{
					tenant_id: tenantId,
					cpu: 1,
					memory_mb: 256,
					ttl_sec: 600,
					allow_internet: body.allowInternet ?? true
				},
				strataUrl
			);
		}

		const ai = new GoogleGenAI({ apiKey });
		const modelName =
			(body.model || privateEnv.GEMINI_MODEL || 'gemini-3.5-flash-lite').trim() ||
			'gemini-3.5-flash-lite';

		const contents: Content[] = [{ role: 'user', parts: [{ text: prompt }] }];
		const steps: AgentStep[] = [];
		let finalAnswer = '';

		const systemInstruction = [
			'You are an autonomous AI software & data engineer running inside StrataVM — a hardware-isolated Firecracker microVM.',
			'Always verify calculations, data processing, algorithms, or system tasks by actually executing code with execute_python or execute_shell inside /workspace.',
			'If a command fails with a non-zero exit_code, inspect stderr, fix your code, and re-run it before answering.',
			'Save useful output artifacts (JSON, CSV, SVG, Markdown, text reports) inside /workspace so the user can inspect them.'
		].join(' ');

		for (let turn = 0; turn < 6; turn++) {
			const response = await ai.models.generateContent({
				model: modelName,
				contents,
				config: {
					systemInstruction,
					tools: [{ functionDeclarations: [executePythonDecl, executeShellDecl] }],
					temperature: 0.2
				}
			});

			const candidateContent = response.candidates?.[0]?.content;
			if (candidateContent) {
				contents.push(candidateContent);
			}

			const calls = response.functionCalls;
			if (!calls || calls.length === 0) {
				finalAnswer = response.text || 'Task completed.';
				break;
			}

			const responseParts: Part[] = [];
			for (const call of calls) {
				const args = (call.args || {}) as Record<string, unknown>;
				let lang = 'python';
				let snippet = '';
				let toolName: 'execute_python' | 'execute_shell' = 'execute_python';

				if (call.name === 'execute_shell') {
					toolName = 'execute_shell';
					lang = 'sh';
					snippet = String(args.command || '');
				} else {
					toolName = 'execute_python';
					lang = 'python';
					snippet = String(args.code || '');
				}

				let execRes: ExecResult;
				try {
					execRes = await strataApi.exec(
						sandbox.id,
						{ language: lang, code: snippet, timeout_ms: 30000 },
						strataUrl
					);
				} catch (execErr) {
					execRes = {
						stdout: '',
						stderr: execErr instanceof Error ? execErr.message : String(execErr),
						exit_code: -1,
						duration_ms: 0,
						timed_out: false
					};
				}

				steps.push({
					tool: toolName,
					input: snippet,
					result: execRes
				});

				responseParts.push({
					functionResponse: {
						id: call.id,
						name: call.name || toolName,
						response: {
							stdout: execRes.stdout,
							stderr: execRes.stderr,
							exit_code: execRes.exit_code,
							duration_ms: execRes.duration_ms,
							timed_out: execRes.timed_out
						}
					}
				});
			}

			contents.push({ role: 'user', parts: responseParts });
		}

		if (!finalAnswer) {
			finalAnswer = 'Reached maximum tool-execution turns. Inspect the execution trace above.';
		}

		let files: FileEntry[] = [];
		try {
			const f = await strataApi.listFiles(sandbox.id, strataUrl);
			files = f.files || [];
		} catch {
			files = [];
		}

		return json({
			sandbox,
			model: modelName,
			steps,
			answer: finalAnswer,
			files
		});
	} catch (err) {
		const message = err instanceof Error ? err.message : String(err);
		return json({ error: message }, { status: 500 });
	}
};
