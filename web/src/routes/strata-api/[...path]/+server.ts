import type { RequestHandler } from '@sveltejs/kit';
import { env } from '$env/dynamic/public';

const proxyToStrata: RequestHandler = async ({ params, request, url }) => {
	const baseUrl = (env.PUBLIC_STRATA_API_URL || 'http://localhost:8090').replace(/\/+$/, '');
	const targetPath = params.path || '';
	const targetUrl = `${baseUrl}/api/${targetPath}${url.search}`;

	const headers = new Headers();
	const contentType = request.headers.get('content-type');
	if (contentType) headers.set('content-type', contentType);
	const tenantId = request.headers.get('x-tenant-id');
	if (tenantId) headers.set('x-tenant-id', tenantId);
	const auth = request.headers.get('authorization');
	if (auth) headers.set('authorization', auth);

	const method = request.method;
	const hasBody = method !== 'GET' && method !== 'HEAD';
	const body = hasBody ? await request.arrayBuffer() : undefined;

	try {
		const upstream = await fetch(targetUrl, {
			method,
			headers,
			body: hasBody && body && body.byteLength > 0 ? body : undefined
		});

		const respBody = await upstream.arrayBuffer();
		const respHeaders = new Headers();
		const upstreamCT = upstream.headers.get('content-type');
		if (upstreamCT) respHeaders.set('content-type', upstreamCT);
		const upstreamCD = upstream.headers.get('content-disposition');
		if (upstreamCD) respHeaders.set('content-disposition', upstreamCD);

		return new Response(respBody, {
			status: upstream.status,
			headers: respHeaders
		});
	} catch (err) {
		const msg = err instanceof Error ? err.message : String(err);
		return new Response(JSON.stringify({ error: `Cannot reach StrataVM daemon at ${baseUrl}: ${msg}` }), {
			status: 502,
			headers: { 'content-type': 'application/json' }
		});
	}
};

export const GET = proxyToStrata;
export const POST = proxyToStrata;
export const PATCH = proxyToStrata;
export const PUT = proxyToStrata;
export const DELETE = proxyToStrata;
