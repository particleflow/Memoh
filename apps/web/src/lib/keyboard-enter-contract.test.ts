// @vitest-environment jsdom
import { readdirSync, readFileSync } from 'node:fs'
import { compile, createApp, h, nextTick } from 'vue'
import { connectBrowserKeyboardShortcuts } from './browser-keyboard-shortcuts'
import { describe, expect, it, vi } from 'vitest'
import pane from '@/pages/home/components/chat-pane.vue?raw'
import HeaderRow from '@/pages/home/components/tool-detail/header-row.vue'

const workspaceDirs = ['../pages/home/', '../components/sidebar/', '../components/file-manager/']

function vueFiles(dir: URL): URL[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap(entry => entry.isDirectory()
    ? vueFiles(new URL(`${entry.name}/`, dir))
    : entry.name.endsWith('.vue') ? [new URL(entry.name, dir)] : [])
}

describe('Enter in the chat workspace', () => {
  it('acts only on a plain Enter so modified Enter reaches the shortcut dispatcher', () => {
    const offenders: string[] = []
    for (const file of workspaceDirs.flatMap(dir => vueFiles(new URL(dir, import.meta.url)))) {
      readFileSync(file, 'utf8').split('\n').forEach((line, index) => {
        const enter = [...line.matchAll(/@keydown\.enter((?:\.[a-z]+)*)/g)].some(match => !match[1]!.split('.').includes('exact'))
        if (enter || /@keydown\.stop\b/.test(line)) offenders.push(`${file.pathname.split('/src/')[1]}:${index + 1}`)
      })
    }
    expect(offenders).toEqual([])
  })

  it('dispatches modified Enter repeats from the focused send button', () => {
    // Mount the production key binding without bringing up a chat session.
    const sendButton = pane.match(/<Button\b[^>]*@click="handleSendButton"[^>]*>/)?.[0]
    const binding = sendButton?.match(/@keydown[^=\s]*="[^"]*"/)?.[0]
    expect(binding).toBeTruthy()
    const root = document.body.appendChild(document.createElement('div'))
    const app = createApp({ render: compile(`<button ${binding}></button>`) })
    const dispatch = vi.fn(() => true)
    const disconnect = connectBrowserKeyboardShortcuts({ dispatch }, [
      { command: 'focus-chat-input', key: 'Enter', alt: true, shift: true, repeat: true },
    ], root)
    try {
      app.mount(root)
      const button = root.querySelector('button')!
      button.focus()
      expect(document.activeElement).toBe(button)
      const press = (options: KeyboardEventInit) => button.dispatchEvent(new KeyboardEvent('keydown', {
        key: 'Enter', bubbles: true, cancelable: true, ...options,
      }))
      expect(press({})).toBe(true)
      expect(press({ repeat: true })).toBe(false)
      press({ repeat: true, altKey: true, shiftKey: true })
      expect(dispatch).toHaveBeenCalledExactlyOnceWith('focus-chat-input')
    } finally {
      disconnect()
      app.unmount()
      root.remove()
    }
  })

  it('toggles a nested tool row on a plain Enter only', async () => {
    const toggle = vi.fn()
    const root = document.createElement('div')
    const app = createApp(() => h(HeaderRow, { nested: true, onToggle: toggle }))
    app.mount(root)
    await nextTick()
    const row = root.querySelector<HTMLElement>('[role="button"]')!
    const modified = new KeyboardEvent('keydown', { key: 'Enter', altKey: true, shiftKey: true, bubbles: true, cancelable: true })
    row.dispatchEvent(modified)
    expect(toggle).not.toHaveBeenCalled()
    expect(modified.defaultPrevented).toBe(false)
    row.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
    expect(toggle).toHaveBeenCalledOnce()
    app.unmount()
  })
})
