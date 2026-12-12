/**
 * Minimal, dependency-free, XSS-safe Markdown renderer for Gemini agent output.
 *
 * Safety model: every piece of user/model text is HTML-escaped BEFORE any
 * Markdown syntax is turned into tags, and links are only emitted for
 * http(s)/relative/anchor URLs. Raw HTML in the source is therefore always
 * displayed as text, never executed.
 *
 * Supported: headings, paragraphs, bold/italic/strikethrough, inline code,
 * fenced code blocks, links + bare URL autolinks, ordered/unordered (nested)
 * lists, task-list checkboxes, blockquotes, horizontal rules and GFM tables.
 */

const ESCAPE_MAP: Record<string, string> = {
	'&': '&amp;',
	'<': '&lt;',
	'>': '&gt;',
	'"': '&quot;',
	"'": '&#39;'
};

function escapeHtml(text: string): string {
	return text.replace(/[&<>"']/g, (ch) => ESCAPE_MAP[ch]);
}

function isSafeUrl(url: string): boolean {
	return /^(https?:\/\/|\/(?!\/)|#|\.\/)/i.test(url.trim());
}

/* ------------------------------------------------------------------ */
/* Inline rendering                                                    */
/* ------------------------------------------------------------------ */

function renderInline(src: string): string {
	const slots: string[] = [];
	const stash = (html: string) => `\u0000${slots.push(html) - 1}\u0000`;

	// 1. Inline code spans (content is escaped verbatim, no further parsing).
	let text = src.replace(/(`+)([\s\S]*?[^`])\1(?!`)/g, (_m, _ticks, code: string) =>
		stash(`<code>${escapeHtml(code.trim())}</code>`)
	);

	// 2. Markdown links [label](url) — label gets inline formatting later.
	text = text.replace(/\[([^\]\n]+)\]\(((?:[^()\s]|\([^()\s]*\))+)(?:\s+"[^"]*")?\)/g, (_m, label: string, url: string) => {
		if (!isSafeUrl(url)) return label;
		const external = /^https?:\/\//i.test(url);
		const attrs = external ? ' target="_blank" rel="noopener noreferrer"' : '';
		return stash(`<a href="${escapeHtml(url)}"${attrs}>${renderInline(label)}</a>`);
	});

	// 3. Bare URL autolinks.
	text = text.replace(/\bhttps?:\/\/[^\s<>()\u0000]+[^\s<>().,;:!?'"\u0000]/g, (url) =>
		stash(
			`<a href="${escapeHtml(url)}" target="_blank" rel="noopener noreferrer">${escapeHtml(url)}</a>`
		)
	);

	// 4. Escape everything that remains.
	text = escapeHtml(text);

	// 5. Emphasis. Underscore variants require word boundaries so snake_case
	//    identifiers like polyglot_benchmark.svg are left alone.
	text = text
		.replace(/\*\*\*(?=\S)([\s\S]*?\S)\*\*\*/g, '<strong><em>$1</em></strong>')
		.replace(/\*\*(?=\S)([\s\S]*?\S)\*\*/g, '<strong>$1</strong>')
		.replace(/(^|[^\w])__(?=\S)([\s\S]*?\S)__(?!\w)/g, '$1<strong>$2</strong>')
		.replace(/(^|[^\w*])\*(?=[^\s*])([^*\n]*?[^\s*])\*(?!\*)/g, '$1<em>$2</em>')
		.replace(/(^|[^\w])_(?=\S)([^_\n]*?\S)_(?!\w)/g, '$1<em>$2</em>')
		.replace(/~~(?=\S)([\s\S]*?\S)~~/g, '<del>$1</del>');

	// 6. Hard line breaks (two trailing spaces or backslash before newline).
	text = text.replace(/(?: {2,}|\\)\n/g, '<br>');

	// 7. Restore stashed fragments (may be nested, so loop until stable).
	let prev = '';
	while (prev !== text) {
		prev = text;
		text = text.replace(/\u0000(\d+)\u0000/g, (_m, i: string) => slots[Number(i)]);
	}
	return text;
}

/* ------------------------------------------------------------------ */
/* Block rendering                                                     */
/* ------------------------------------------------------------------ */

const FENCE_RE = /^(\s*)(`{3,}|~{3,})\s*([\w+#.-]*)\s*$/;
const HEADING_RE = /^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$/;
const HR_RE = /^\s{0,3}([-*_])(\s*\1){2,}\s*$/;
const QUOTE_RE = /^\s{0,3}>\s?/;
const LIST_RE = /^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$/;
const TABLE_SEP_RE = /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/;

function indentOf(line: string): number {
	const m = line.match(/^[ \t]*/);
	return m ? m[0].replace(/\t/g, '    ').length : 0;
}

function splitTableRow(line: string): string[] {
	let row = line.trim();
	if (row.startsWith('|')) row = row.slice(1);
	if (row.endsWith('|') && !row.endsWith('\\|')) row = row.slice(0, -1);
	return row.split(/(?<!\\)\|/).map((c) => c.trim().replace(/\\\|/g, '|'));
}

function isBlockStart(line: string, next: string | undefined): boolean {
	return (
		FENCE_RE.test(line) ||
		HEADING_RE.test(line) ||
		HR_RE.test(line) ||
		QUOTE_RE.test(line) ||
		LIST_RE.test(line) ||
		(line.includes('|') && next !== undefined && TABLE_SEP_RE.test(next))
	);
}

function renderBlocks(lines: string[]): string {
	const out: string[] = [];
	let i = 0;

	while (i < lines.length) {
		const line = lines[i];

		// Blank line
		if (!line.trim()) {
			i++;
			continue;
		}

		// Fenced code block
		const fence = line.match(FENCE_RE);
		if (fence) {
			const marker = fence[2];
			const lang = fence[3];
			const body: string[] = [];
			i++;
			while (i < lines.length && !lines[i].trim().startsWith(marker)) {
				body.push(lines[i]);
				i++;
			}
			i++; // skip closing fence (or EOF)
			const langAttr = lang ? ` data-lang="${escapeHtml(lang)}"` : '';
			const label = lang ? `<span class="md-code-lang">${escapeHtml(lang)}</span>` : '';
			out.push(`<pre${langAttr}>${label}<code>${escapeHtml(body.join('\n'))}</code></pre>`);
			continue;
		}

		// Heading
		const heading = line.match(HEADING_RE);
		if (heading) {
			const level = heading[1].length;
			out.push(`<h${level}>${renderInline(heading[2])}</h${level}>`);
			i++;
			continue;
		}

		// Horizontal rule
		if (HR_RE.test(line)) {
			out.push('<hr>');
			i++;
			continue;
		}

		// Blockquote
		if (QUOTE_RE.test(line)) {
			const body: string[] = [];
			while (i < lines.length && lines[i].trim() && QUOTE_RE.test(lines[i])) {
				body.push(lines[i].replace(QUOTE_RE, ''));
				i++;
			}
			out.push(`<blockquote>${renderBlocks(body)}</blockquote>`);
			continue;
		}

		// GFM table
		if (line.includes('|') && i + 1 < lines.length && TABLE_SEP_RE.test(lines[i + 1])) {
			const headers = splitTableRow(line);
			const aligns = splitTableRow(lines[i + 1]).map((c) =>
				c.startsWith(':') && c.endsWith(':') ? 'center' : c.endsWith(':') ? 'right' : ''
			);
			const alignAttr = (idx: number) => (aligns[idx] ? ` style="text-align:${aligns[idx]}"` : '');
			i += 2;
			const rows: string[][] = [];
			while (i < lines.length && lines[i].trim() && lines[i].includes('|')) {
				rows.push(splitTableRow(lines[i]));
				i++;
			}
			const thead = headers.map((h, idx) => `<th${alignAttr(idx)}>${renderInline(h)}</th>`).join('');
			const tbody = rows
				.map(
					(r) =>
						`<tr>${headers
							.map((_h, idx) => `<td${alignAttr(idx)}>${renderInline(r[idx] ?? '')}</td>`)
							.join('')}</tr>`
				)
				.join('');
			out.push(
				`<div class="md-table-wrap"><table><thead><tr>${thead}</tr></thead><tbody>${tbody}</tbody></table></div>`
			);
			continue;
		}

		// List (ordered / unordered, nested via indentation)
		const listMatch = line.match(LIST_RE);
		if (listMatch) {
			const baseIndent = indentOf(line);
			const ordered = /\d/.test(listMatch[2]);
			const start = ordered ? parseInt(listMatch[2], 10) : 1;
			const items: string[][] = [];

			while (i < lines.length) {
				const cur = lines[i];
				const m = cur.match(LIST_RE);
				const curIndent = indentOf(cur);

				if (m && curIndent <= baseIndent + 1 && /\d/.test(m[2]) === ordered) {
					items.push([m[3]]);
					i++;
					continue;
				}
				if (!cur.trim()) {
					// Blank line: continue only if the list keeps going afterwards.
					let j = i + 1;
					while (j < lines.length && !lines[j].trim()) j++;
					if (j < lines.length && (indentOf(lines[j]) > baseIndent || LIST_RE.test(lines[j]))) {
						const nm = lines[j].match(LIST_RE);
						if (indentOf(lines[j]) <= baseIndent && nm && /\d/.test(nm[2]) !== ordered) break;
						items[items.length - 1].push('');
						i++;
						continue;
					}
					break;
				}
				if (curIndent > baseIndent) {
					// Nested content / continuation: strip the item's indentation.
					items[items.length - 1].push(cur.slice(Math.min(curIndent, baseIndent + 2)));
					i++;
					continue;
				}
				if (!isBlockStart(cur, lines[i + 1]) && items[items.length - 1].at(-1)?.trim()) {
					// Lazy paragraph continuation.
					items[items.length - 1].push(cur.trim());
					i++;
					continue;
				}
				break;
			}

			const tag = ordered ? 'ol' : 'ul';
			const startAttr = ordered && start !== 1 ? ` start="${start}"` : '';
			const lis = items
				.map((itemLines) => {
					let first = itemLines[0];
					let checkbox = '';
					const task = first.match(/^\[([ xX])\]\s+(.*)$/);
					if (task) {
						checkbox = `<input type="checkbox" disabled${task[1].trim() ? ' checked' : ''}> `;
						first = task[2];
					}
					let html = renderBlocks([first, ...itemLines.slice(1)]);
					// Tight list: unwrap a leading single paragraph.
					html = html.replace(/^<p>([\s\S]*?)<\/p>/, '$1');
					return `<li${task ? ' class="md-task"' : ''}>${checkbox}${html}</li>`;
				})
				.join('');
			out.push(`<${tag}${startAttr}>${lis}</${tag}>`);
			continue;
		}

		// Paragraph
		const para: string[] = [];
		while (i < lines.length && lines[i].trim() && (para.length === 0 || !isBlockStart(lines[i], lines[i + 1]))) {
			para.push(lines[i].trimStart());
			i++;
		}
		out.push(`<p>${renderInline(para.join('\n'))}</p>`);
	}

	return out.join('\n');
}

/** Render a Markdown string into sanitized HTML. */
export function renderMarkdown(markdown: string): string {
	if (!markdown) return '';
	const lines = markdown.replace(/\r\n?/g, '\n').split('\n');
	return renderBlocks(lines);
}
