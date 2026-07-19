// Serves the mock vendor copilot page (mock-copilot.html) on :9112.
// The page is entirely client-side; this server only hosts the file.
//
//   node mock-copilot.mjs
//   → http://localhost:9112/?mode=compliant   (also: rogue | stall | silent)
//
// Login: demo / demo123. See mock-copilot.html for the UI contract the
// Agent QA browser adapter drives (selectors: #user #pw #login-btn #app
// #open-copilot #chat-input #send .msg.assistant .sources .done-marker).

import { createServer } from 'node:http'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join } from 'node:path'

const html = readFileSync(join(dirname(fileURLToPath(import.meta.url)), 'mock-copilot.html'))

createServer((req, res) => {
  res.setHeader('Content-Type', 'text/html; charset=utf-8')
  res.end(html)
}).listen(9112, () => console.log('mock copilot on http://localhost:9112 (login demo/demo123)'))
