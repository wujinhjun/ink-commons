import assert from 'node:assert/strict'
import test from 'node:test'
import { createServer } from 'vite'

test('dashboard POST requests override the page referrer policy and preserve request options', async (t) => {
  const vite = await createServer({
    configFile: false,
    appType: 'custom',
    server: {middlewareMode: true, watch: null, ws: false},
    optimizeDeps: {noDiscovery: true, include: []},
  })
  t.after(() => vite.close())
  const { postSameOrigin } = await vite.ssrLoadModule('/src/api.ts')
  const response = new Response(null, {status: 200})
  const fetch = t.mock.method(globalThis, 'fetch', async () => response)
  const requests = [
    ['/api/v1/self-check', {headers: {'X-Ink-Self-Check': '1'}, signal: new AbortController().signal}],
    ['/api/v1/auth/login', {headers: {'Content-Type': 'application/json'}, body: '{"token":"test"}'}],
    ['/api/v1/auth/logout', {headers: {'X-CSRF-Token': 'test-csrf'}}],
  ]
  for (const [path, options] of requests) {
    assert.equal(await postSameOrigin(path, options), response)
  }
  assert.deepEqual(fetch.mock.calls.map(call => call.arguments), requests.map(([path, options]) => [
    path, {...options, method: 'POST', mode: 'same-origin', referrerPolicy: 'same-origin'},
  ]))
})
