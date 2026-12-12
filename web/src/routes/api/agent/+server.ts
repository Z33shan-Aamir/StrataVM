import type { RequestHandler } from '@sveltejs/kit';
import { env as privateEnv } from '$env/dynamic/private';
import { env as publicEnv } from '$env/dynamic/public';
import { GoogleGenAI, Type, type Content, type FunctionDeclaration, type Part } from '@google/genai';
import {
	strataApi,
	type ExecResult,
	type FileEntry,
	type SandboxInfo,
	type ServiceInfo
} from '$lib/strata';

const executeCodeDecl: FunctionDeclaration = {
	name: 'execute_code',
	description:
		'Compile and/or execute a short-lived code snippet inside the isolated StrataVM Firecracker microVM (/workspace). Supports polyglot runtimes: "python" (Python 3.12), "node" (Node.js JavaScript), "cpp" (C++20 via g++ -O2), "c" (gcc -O2), "go" (Go compiled), "bash", and "sh". Files saved in /workspace persist across calls. Do NOT use this for long-running web servers (use start_web_server instead).',
	parameters: {
		type: Type.OBJECT,
		properties: {
			language: {
				type: Type.STRING,
				description: 'Runtime language: "python", "node", "cpp", "c", "go", "bash", or "sh"'
			},
			code: {
				type: Type.STRING,
				description: 'Complete source code to compile and execute'
			}
		},
		required: ['language', 'code']
	}
};

const executeShellDecl: FunctionDeclaration = {
	name: 'execute_shell',
	description:
		'Execute a short-lived Bash/POSIX shell command inside /workspace (e.g., pip install, npm install, inspect files, run tests).',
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

const startWebServerDecl: FunctionDeclaration = {
	name: 'start_web_server',
	description:
		'Start a persistent background web server inside the Firecracker microVM so the user can open and interact with it via a live preview URL. Supports "python", "node", "go", "cpp", or "sh". The server MUST bind to host 0.0.0.0 (NOT 127.0.0.1) on the requested port (e.g., 3000; never 8080). Use relative URLs (like "./api/items" instead of "/api/items") in HTML/JS fetch calls so reverse proxy previews work cleanly.',
	parameters: {
		type: Type.OBJECT,
		properties: {
			name: {
				type: Type.STRING,
				description: 'Short service name (e.g., "webapp" or "api")'
			},
			port: {
				type: Type.INTEGER,
				description: 'TCP port between 1024 and 65535 (excluding 8080), e.g., 3000'
			},
			language: {
				type: Type.STRING,
				description: '"python", "node", "go", "cpp", or "sh"'
			},
			code: {
				type: Type.STRING,
				description: 'Full server source code binding to 0.0.0.0 on the specified port'
			}
		},
		required: ['name', 'port', 'language', 'code']
	}
};

export const POST: RequestHandler = async ({ request }) => {
	let body: {
		prompt?: string;
		sandboxId?: string;
		tenantId?: string;
		allowInternet?: boolean;
		apiKey?: string;
		model?: string;
	};

	try {
		body = await request.json();
	} catch {
		return new Response(JSON.stringify({ error: 'Invalid JSON request body.' }), {
			status: 400,
			headers: { 'content-type': 'application/json' }
		});
	}

	const prompt = (body.prompt || '').trim();
	if (!prompt) {
		return new Response(JSON.stringify({ error: 'Prompt is required.' }), {
			status: 400,
			headers: { 'content-type': 'application/json' }
		});
	}

	const apiKey = (body.apiKey || privateEnv.GEMINI_API_KEY || '').trim();
	if (!apiKey) {
		return new Response(
			JSON.stringify({
				error:
					'GEMINI_API_KEY is not configured. Set GEMINI_API_KEY in web/.env or paste an API key in the Studio header.'
			}),
			{ status: 400, headers: { 'content-type': 'application/json' } }
		);
	}

	const strataUrl = (publicEnv.PUBLIC_STRATA_API_URL || 'http://localhost:8090').replace(
		/\/+$/,
		''
	);
	const tenantId = (body.tenantId || 'default').trim();
	const modelName =
		(body.model || privateEnv.GEMINI_MODEL || 'gemini-3.5-flash-lite').trim() ||
		'gemini-3.5-flash-lite';
	const parsedMaxTurns = Number.parseInt(privateEnv.GEMINI_MAX_TURNS || '15', 10);
	const maxTurns = Number.isFinite(parsedMaxTurns)
		? Math.min(Math.max(parsedMaxTurns, 1), 30)
		: 15;

	const encoder = new TextEncoder();

	const stream = new ReadableStream({
		async start(controller) {
			const send = (event: string, data: unknown) => {
				try {
					controller.enqueue(encoder.encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`));
				} catch {
					// Client disconnected
				}
			};

			try {
				let sandbox: SandboxInfo | null = null;
				if (body.sandboxId) {
					send('status', { message: `Attaching to microVM ${body.sandboxId}...` });
					const list = await strataApi.listSandboxes(undefined, strataUrl);
					sandbox = list.sandboxes.find((s) => s.id === body.sandboxId) || null;
				}
				if (!sandbox) {
					send('status', { message: 'Booting fresh Firecracker microVM (btrfs CoW clone)...' });
					sandbox = await strataApi.createSandbox(
						{
							tenant_id: tenantId,
							cpu: 1,
							memory_mb: 512,
							ttl_sec: 600,
							allow_internet: body.allowInternet ?? true
						},
						strataUrl
					);
				}

				send('sandbox', sandbox);
				send('status', {
					message: `MicroVM ${sandbox.id} ready (${sandbox.boot_time_ms} ms). Calling ${modelName}...`
				});

				const ai = new GoogleGenAI({ apiKey });
				const contents: Content[] = [{ role: 'user', parts: [{ text: prompt }] }];
				let stepIndex = 0;
				let finalAnswer = '';
				let lastCallSig = '';

				const systemInstruction = [
					'You are an autonomous polyglot AI software & systems engineer running inside StrataVM — a hardware-isolated Firecracker microVM with Python 3.12, Node.js, C/C++20 (g++), Go, and Bash pre-installed.',
					'Always verify calculations, benchmarks, algorithms, or system tasks by actually executing code with execute_code (choosing the best language: python, node, cpp, c, go, or bash) or execute_shell inside /workspace.',
					'When asked to build and run a live web app, dashboard, or HTTP server, use start_web_server (in python, node, or go; binding to 0.0.0.0 on port 3000, using relative fetch URLs like "./api/..." so the reverse proxy works cleanly).',
					'Be concise and efficient with tool calls: combine related steps into a single script when possible, do NOT repeat identical tool calls, and once your script or start_web_server succeeds with exit_code 0, immediately provide your final summary to the user without unnecessary extra checks.',
					'If a command fails with a non-zero exit_code, inspect stderr, fix your code, and re-run it before answering.',
					'Save useful output artifacts (JSON, CSV, SVG charts, HTML, source files) inside /workspace so the user can view and download them.'
				].join(' ');

				for (let turn = 0; turn < maxTurns; turn++) {
					if (request.signal.aborted) {
						return;
					}
					send('status', { message: `Turn ${turn + 1}/${maxTurns}: ${modelName} is thinking...` });

					const response = await ai.models.generateContent({
						model: modelName,
						contents,
						config: {
							systemInstruction,
							tools: [
								{ functionDeclarations: [executeCodeDecl, executeShellDecl, startWebServerDecl] }
							],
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
						if (request.signal.aborted) {
							return;
						}
						const args = (call.args || {}) as Record<string, unknown>;
						const currentIdx = stepIndex++;
						const callSig = `${call.name}:${JSON.stringify(args)}`;
						const isRepeated = callSig === lastCallSig;
						lastCallSig = callSig;

						if (call.name === 'start_web_server') {
							const svcName = String(args.name || 'webapp').trim() || 'webapp';
							const port = Number(args.port) || 3000;
							const lang = String(args.language || 'python');
							const code = String(args.code || '');

							send('tool_start', {
								index: currentIdx,
								tool: 'start_web_server',
								language: lang,
								input: code,
								port,
								serviceName: svcName
							});
							send('status', {
								message: `Launching persistent web server "${svcName}" on port ${port} inside ${sandbox.id}...`
							});

							let execRes: ExecResult;
							let startedSvc: ServiceInfo | null = null;
							try {
								startedSvc = await strataApi.startService(
									sandbox.id,
									{ name: svcName, port, language: lang, code },
									strataUrl
								);
								const previewFullUrl = `${strataUrl}/preview/${sandbox.id}/${startedSvc.port}/`;
								execRes = {
									stdout: `Service "${startedSvc.name}" running on 0.0.0.0:${startedSvc.port} (PID ${startedSvc.pid})\nLive Preview: ${previewFullUrl}`,
									stderr: '',
									exit_code: 0,
									duration_ms: 0,
									timed_out: false
								};
								send('service_started', { service: startedSvc, preview_url: previewFullUrl });
							} catch (svcErr) {
								execRes = {
									stdout: '',
									stderr: svcErr instanceof Error ? svcErr.message : String(svcErr),
									exit_code: 1,
									duration_ms: 0,
									timed_out: false
								};
							}

							send('tool_result', {
								index: currentIdx,
								result: execRes,
								preview_url: startedSvc ? `${strataUrl}/preview/${sandbox.id}/${startedSvc.port}/` : undefined
							});

							responseParts.push({
								functionResponse: {
									id: call.id,
									name: call.name,
									response: {
										stdout: execRes.stdout,
										stderr: execRes.stderr,
										exit_code: execRes.exit_code,
										preview_url: startedSvc ? `${strataUrl}/preview/${sandbox.id}/${startedSvc.port}/` : '',
										note:
											execRes.exit_code === 0
												? 'Server is running and verified listening. You can now give your final response to the user.'
												: undefined
									}
								}
							});
							continue;
						}

						const isShell = call.name === 'execute_shell';
						const toolName: 'execute_code' | 'execute_shell' = isShell
							? 'execute_shell'
							: 'execute_code';
						const lang = isShell
							? 'bash'
							: String(args.language || 'python')
									.trim()
									.toLowerCase() || 'python';
						const snippet = String(isShell ? args.command || '' : args.code || '');

						send('tool_start', {
							index: currentIdx,
							tool: toolName,
							language: lang,
							input: snippet
						});
						send('status', {
							message: `Running ${lang} inside ${sandbox.id} (${sandbox.ip_address})...`
						});

						let execRes: ExecResult;
						try {
							execRes = await strataApi.exec(
								sandbox.id,
								{ language: lang, code: snippet, timeout_ms: 45000 },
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

						send('tool_result', {
							index: currentIdx,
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
									timed_out: execRes.timed_out,
									note: isRepeated
										? 'You already ran this exact command. Move to the next step or provide your final answer now.'
										: undefined
								}
							}
						});
					}

					contents.push({ role: 'user', parts: responseParts });
				}

				if (!finalAnswer && !request.signal.aborted) {
					send('status', { message: `Wrapping up final summary with ${modelName}...` });
					contents.push({
						role: 'user',
						parts: [
							{
								text: 'Summarize what you built, executed, and verified in the microVM based on the tool outputs above. Do not call any more tools.'
							}
						]
					});
					const summaryResp = await ai.models.generateContent({
						model: modelName,
						contents,
						config: {
							systemInstruction,
							temperature: 0.2
						}
					});
					finalAnswer =
						summaryResp.text || 'Completed tool execution steps. Inspect the execution trace above.';
				}

				let files: FileEntry[] = [];
				let services: ServiceInfo[] = [];
				try {
					const [f, sv] = await Promise.all([
						strataApi.listFiles(sandbox.id, strataUrl),
						strataApi.listServices(sandbox.id, strataUrl)
					]);
					files = f.files || [];
					services = sv.services || [];
				} catch {
					// Ignore secondary refresh errors
				}

				send('done', {
					sandbox,
					model: modelName,
					answer: finalAnswer,
					files,
					services
				});
			} catch (err) {
				const message = err instanceof Error ? err.message : String(err);
				send('error', { message });
			} finally {
				controller.close();
			}
		}
	});

	return new Response(stream, {
		headers: {
			'content-type': 'text/event-stream; charset=utf-8',
			'cache-control': 'no-cache, no-transform',
			connection: 'keep-alive'
		}
	});
};
