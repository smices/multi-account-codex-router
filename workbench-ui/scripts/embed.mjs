import { gzipSync } from 'node:zlib';
import { readFileSync, writeFileSync } from 'node:fs';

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
writeFileSync('embedded.html.gz', gzipSync(html + '\n<!--\n' + notices.join('\n\n') + '\n-->\n', { level: 9 }));
