import { createHash } from 'node:crypto';
import { gzipSync } from 'node:zlib';
import { readFileSync, writeFileSync } from 'node:fs';

const mode = process.argv[2];
if (mode !== undefined && mode !== '--embedded') {
  throw new Error(`Unknown embed option: ${mode}`);
}

const html = readFileSync('build/index.html', 'utf8');
if (
  /<script[^>]+\ssrc=|<link[^>]+\brel="(?:stylesheet|modulepreload)"|url\(\s*["']?https?:/i.test(html)
) {
  throw new Error('The workbench must be self-contained');
}
// Keep the terminal packages' attribution with the single embedded asset.
const notices = ['xterm', 'addon-fit'].map((name) =>
  readFileSync(`node_modules/@xterm/${name}/LICENSE`, 'utf8').trim(),
);
if (notices.some((notice) => notice.includes('-->'))) throw new Error('Invalid license text');

const body = gzipSync(html + '\n<!--\n' + notices.join('\n\n') + '\n-->\n', { level: 9 });
const metadata = JSON.stringify({
  format: 1,
  api: 1,
  size: body.length,
  sha256: createHash('sha256').update(body).digest('hex'),
});
writeFileSync('build/workbench.ui', Buffer.concat([Buffer.from(`${metadata}\n`), body]));

if (mode === '--embedded') writeFileSync('embedded.html.gz', body);
