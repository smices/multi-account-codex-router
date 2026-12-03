# CloakBrowser with local Chrome

Use this runtime for a requested isolated ephemeral space on macOS. The CloakBrowser Playwright wrapper launches the installed standard Google Chrome in a separate process and creates one non-persistent context. The wrapper's context close also shuts down that process. Use the displayed Chrome window for manual sign-in or MFA, then resume through the same page handle. Network requests still use the host's normal network identity.

## Readiness

This workflow uses Google Chrome installed in the system Applications folder. Run the helper in a dedicated, task-owned Node process with the supported Node version. The local Chrome path uses no CloakBrowser account or license.

For an authorized runtime setup, install the pinned wrapper and Playwright core in the local runtime directory. Reuse those versions when they are present.

```bash
webauto_runtime="$HOME/Library/Application Support/Webauto/CloakBrowser"
mkdir -p "$webauto_runtime"
npm install --prefix "$webauto_runtime" --ignore-scripts --no-fund --no-audit --save-exact cloakbrowser@0.7.3 playwright-core@1.65.2
```

If Chrome, the packages, or the headed session is unavailable, report the specific blocker. The helper uses a fixed local Chrome path and standard Playwright launch settings.

## Operate and close one space

Start one task-owned foreground Node REPL in a terminal session that can receive later input. Set `WEBAUTO_SKILL_DIR` to the directory containing the loaded `SKILL.md` before starting `node -i`. Use the same Node process for the entire task. Send one asynchronous statement per input and wait for the next prompt before sending dependent input.

```js
const { join } = await import('node:path');
const { pathToFileURL } = await import('node:url');
const helper = pathToFileURL(join(process.env.WEBAUTO_SKILL_DIR, 'scripts/cloak-private.mjs'));
const { openPrivatePage } = await import(helper.href);
const { context, page } = await openPrivatePage();
```

Reuse `page` for navigation and Playwright actions. Check `context.pages()` after an action that may open a popup and before completion. During a handoff, pause automation while the user enters credentials in the displayed window, then inspect the same `page` before resuming.

On success, cancellation, or final failure, run `await context.close()`. Wait for the close to resolve and verify `page.isClosed()` before sending `.exit`. For a single script, put the close in a `finally` block. If the control session is lost, terminate its owned Node process through its normal shutdown path. Keep only requested exports, and leave the browsing context and its storage in memory throughout the task.

[CloakBrowser local binary configuration](https://github.com/CloakHQ/CloakBrowser#configuration) · [CloakBrowser context lifecycle](https://github.com/CloakHQ/CloakBrowser/blob/main/js/src/playwright.ts) · [Playwright non-persistent contexts](https://playwright.dev/docs/api/class-browsercontext)
