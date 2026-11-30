// Takes README screenshots of the running app with headless Chrome.
//
//   node scripts/screenshots.mjs [base-url] [out-dir]
//
// Uses only Node's built-ins and a local Chrome, driven over the DevTools
// protocol (the pages hold a live SSE connection, so Chrome's simple
// --screenshot mode would never consider them loaded).

import { spawn } from 'node:child_process';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

const base = process.argv[2] ?? 'http://localhost:3000';
const outDir = process.argv[3] ?? 'docs/screenshots';
const chromePath =
  process.env.CHROME_PATH ?? '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
const port = 9333;
const width = 1440;

// Each page: where to go, and a JavaScript condition that is true once the
// real content has rendered.
const pages = [
  { name: 'process-map', hash: '#/map?step=Manager%20review', ready: `document.querySelectorAll('.flow-node').length >= 6 && document.querySelector('.step-panel .bars')` },
  { name: 'findings', hash: '#/findings', ready: `document.querySelectorAll('.finding').length >= 2` },
  { name: 'spec', hash: '#/spec', ready: `document.querySelector('.spec-doc .markdown h2') && document.querySelector('.proposal')` },
  { name: 'ask', hash: '#/ask?q=Where%20is%20the%20biggest%20delay%2C%20and%20does%20the%20day%20an%20invoice%20arrives%20matter%3F&auto=1&expand=1', ready: `document.querySelector('.trail .tool-call')`, timeoutMs: 90_000 },
];

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function main() {
  await mkdir(outDir, { recursive: true });
  const profile = await mkdtemp(path.join(tmpdir(), 'processlens-shots-'));
  const chrome = spawn(chromePath, [
    '--headless=new', `--remote-debugging-port=${port}`, `--user-data-dir=${profile}`,
    '--hide-scrollbars', '--disable-gpu', '--no-first-run', `--window-size=${width},1000`, 'about:blank',
  ], { stdio: 'ignore' });

  try {
    const target = await waitForTarget();
    const cdp = await connect(target.webSocketDebuggerUrl);
    await cdp.send('Page.enable');
    await cdp.send('Runtime.enable');

    for (const page of pages) {
      await cdp.send('Emulation.setDeviceMetricsOverride', { width, height: 1000, deviceScaleFactor: 2, mobile: false });
      await cdp.send('Page.navigate', { url: `${base}/${page.hash}` });
      await waitFor(cdp, page.ready, page.timeoutMs ?? 30_000, page.name);
      await sleep(1200); // let fitView and transitions settle

      const { result } = await cdp.send('Runtime.evaluate', {
        expression: 'Math.ceil(document.documentElement.scrollHeight)', returnByValue: true,
      });
      const height = Math.min(Math.max(result.value, 800), 4000);
      await cdp.send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 2, mobile: false });
      await sleep(500);
      const shot = await cdp.send('Page.captureScreenshot', { format: 'png' });
      const file = path.join(outDir, `${page.name}.png`);
      await writeFile(file, Buffer.from(shot.data, 'base64'));
      console.log(`saved ${file} (${width}x${height})`);
    }
    cdp.close();
  } finally {
    chrome.kill();
    await sleep(300);
    await rm(profile, { recursive: true, force: true });
  }
}

async function waitForTarget() {
  for (let i = 0; i < 50; i++) {
    try {
      const targets = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
      const pageTarget = targets.find((t) => t.type === 'page');
      if (pageTarget) return pageTarget;
    } catch {
      // Chrome is still starting.
    }
    await sleep(200);
  }
  throw new Error('Chrome did not start');
}

async function waitFor(cdp, condition, timeoutMs, name) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const { result } = await cdp.send('Runtime.evaluate', { expression: `Boolean(${condition})`, returnByValue: true });
    if (result.value) return;
    await sleep(300);
  }
  throw new Error(`timed out waiting for the ${name} page to render`);
}

function connect(url) {
  const ws = new WebSocket(url);
  let nextId = 1;
  const pending = new Map();
  ws.onmessage = (event) => {
    const msg = JSON.parse(event.data);
    if (msg.id && pending.has(msg.id)) {
      const { resolve, reject } = pending.get(msg.id);
      pending.delete(msg.id);
      msg.error ? reject(new Error(msg.error.message)) : resolve(msg.result);
    }
  };
  return new Promise((resolve, reject) => {
    ws.onerror = () => reject(new Error('could not connect to Chrome'));
    ws.onopen = () =>
      resolve({
        send: (method, params = {}) =>
          new Promise((res, rej) => {
            const id = nextId++;
            pending.set(id, { resolve: res, reject: rej });
            ws.send(JSON.stringify({ id, method, params }));
          }),
        close: () => ws.close(),
      });
  });
}

main().catch((e) => {
  console.error(e.message);
  process.exit(1);
});
