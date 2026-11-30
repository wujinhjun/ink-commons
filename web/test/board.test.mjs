import assert from 'node:assert/strict'
import test from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { createServer } from 'vite'

test('the default board renders merged PRs with active alerts in 需要关注', async () => {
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
    assert.match(html, /需要关注<\/span><strong>1<\/strong>/)
    assert.match(html, /id="lane-attention"[^]*Waiting for merge ACK/)
    assert.doesNotMatch(html, /Merged and acknowledged/)
  } finally {
    await vite.close()
  }
})

test('configuration view renders Chinese field names and descriptions', async () => {
  const vite = await createServer({
    configFile: false,
    appType: 'custom',
    server: {middlewareMode: true, watch: null, ws: false},
    optimizeDeps: {noDiscovery: true, include: []},
    esbuild: {jsx: 'automatic'},
  })
  try {
    const { RepositoriesView } = await vite.ssrLoadModule('/src/views.tsx')
    const html = renderToStaticMarkup(createElement(RepositoriesView, {
      repositories: {loading: false, data: []},
      configuration: {
        loading: false,
        data: {
          repo: '',
          effective: true,
          revision: 5,
          values: {
            auto_merge: {enabled: true, method: 'merge'},
            'execution.max_attempts': 3,
          },
          sources: {
            auto_merge: 'global',
            'execution.max_attempts': 'builtin',
          },
        },
      },
      effective: true,
      setEffective() {},
    }))
    assert.match(html, /auto_merge/)
    assert.match(html, /自动合入策略/)
    assert.match(html, /execution\.max_attempts/)
    assert.match(html, /最大重试次数/)
    assert.match(html, /全局配置/)
    assert.match(html, /内置默认/)
  } finally {
    await vite.close()
  }
})
