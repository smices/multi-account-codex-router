import { access, constants } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const chrome = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
const runtime = join(homedir(), 'Library/Application Support/Webauto/CloakBrowser');

export async function openPrivatePage() {
  if (process.platform !== 'darwin') throw new Error('This Webauto runtime requires macOS.');
  await access(chrome, constants.X_OK);
  const resolve = createRequire(join(runtime, 'package.json')).resolve;
  const { launchContext } = await import(pathToFileURL(resolve('cloakbrowser')).href);

  // The local Chrome executable provides the same context API without vendor activation.
  process.env.CLOAKBROWSER_BINARY_PATH = chrome;
  const context = await launchContext({
    headless: false,
    viewport: null,
    stealthArgs: false,
    humanize: false,
    launchOptions: { args: [], ignoreDefaultArgs: [], chromiumSandbox: true },
  });
  try {
    return { context, page: await context.newPage() };
  } catch (error) {
    await context.close();
    throw error;
  }
}
