import assert from 'node:assert/strict'
import test from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { createServer } from 'vite'

test('the default board renders merged PRs with active alerts in Needs attention', async () => {
  const vite = await createServer({
    configFile: false,
    appType: 'custom',
    server: {middlewareMode: true, watch: null, ws: false},
    optimizeDeps: {noDiscovery: true, include: []},
    esbuild: {jsx: 'automatic'},
  })
  try {
    const { Board } = await vite.ssrLoadModule('/src/board.tsx')
    const merged = {repo: 'acme/project', phase: 'merged', workflow: 'merged', conflict: false}
    const html = renderToStaticMarkup(createElement(Board, {
      work: [
        {...merged, number: 8, title: 'Waiting for merge ACK', bucket: 'attention', alert_codes: ['merge_notification_unresolved']},
        {...merged, number: 9, title: 'Merged and acknowledged', bucket: 'inactive', alert_codes: []},
      ],
      inactive: false,
      setInactive() {},
      open() {},
    }))
    assert.match(html, /Needs attention<\/span><strong>1<\/strong>/)
    assert.match(html, /id="lane-attention"[^]*Waiting for merge ACK/)
    assert.doesNotMatch(html, /Merged and acknowledged/)
  } finally {
    await vite.close()
  }
})
