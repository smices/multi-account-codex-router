import { gzipSync } from 'node:zlib';
import { readFileSync, writeFileSync } from 'node:fs';

const html = readFileSync('build/index.html', 'utf8');
if (
  /<script[^>]+\ssrc=|<link[^>]+\brel="(?:stylesheet|modulepreload)"|url\(\s*["']?https?:/i.test(html)
) {
  throw new Error('The workbench must be self-contained');
}
writeFileSync('embedded.html.gz', gzipSync(html, { level: 9 }));
