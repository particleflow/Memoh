// @vitest-environment jsdom
import { createApp, defineComponent, h, nextTick, type App, type Component } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AttachmentItem } from '@/store/chat-list'
import type { AttachmentBlock as AttachmentBlockModel } from '@/store/chat-list'
import AttachmentBlock from './attachment-block.vue'
import { openAssetPreviewKey, type OpenAssetPreview } from '../composables/useFileManagerProvider'

const verifiedImage = vi.hoisted(() => vi.fn())
vi.mock('@/lib/harmony-files', async original => ({ ...await original<typeof import('@/lib/harmony-files')>(), originalBlob: verifiedImage }))
function provideVerifiedImage() {
  const bytes = new Blob(['image'], { type: 'image/png' })
  verifiedImage.mockResolvedValue(bytes)
  const objectUrl = 'blob:verified-test-image'
  vi.stubGlobal('URL', class extends URL {
    static createObjectURL(blob: Blob) { expect(blob).toBe(bytes); return objectUrl }
    static revokeObjectURL() {}
  })
  return objectUrl
}

const transfer = vi.hoisted(() => ({ save: vi.fn().mockResolvedValue(undefined) }))
vi.mock('@/lib/media-transfer', () => ({ saveMediaDownload: transfer.save, MediaRecoveryError: class extends Error {} }))
vi.mock('@/store/chat-list', () => ({ useChatStore: () => ({ currentBotId: 'bot-a' }) }))
vi.mock('../composables/useMediaGallery', () => ({
  resolveUrl: (att: AttachmentItem) => att.url || '',
}))
vi.mock('@felinic/ui', async importOriginal => ({ ...await importOriginal<typeof import('@felinic/ui')>(), Skeleton: 'span', toast: { error: vi.fn() } }))
vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string, args?: { count: number }) => `${key}:${args?.count ?? ''}` }),
}))

vi.mock('./chat-attachment-card.vue', async importOriginal => {
  const real = (await importOriginal<typeof import('./chat-attachment-card.vue')>()).default
  // eslint-disable-next-line vue/one-component-per-file -- Separate mount fixtures exercise different hosts in the same suite.
  return { default: defineComponent({ inheritAttrs: false, setup(_, { attrs, slots }) {
    return () => h('div', { 'data-testid': 'attachment-card', 'data-lines': String(attrs.lines ?? ''), 'data-loading': String(Boolean(attrs.loading)) }, [h(real as Component, attrs, slots)])
  } }) }
})

let app: App | undefined
let host: HTMLDivElement
const fetchMock = vi.fn()

beforeEach(() => {
  vi.clearAllMocks()
  vi.stubGlobal('fetch', fetchMock)
  vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => { callback(0); return 0 })
})
afterEach(() => {
  app?.unmount()
  app = undefined
  host?.remove()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

async function renderAttachment(size: number | undefined, name = 'history.txt', extra: Partial<AttachmentItem> = {}, open?: OpenAssetPreview, variant: 'attachment' | 'content' = 'attachment', onOpenMedia = vi.fn()) {
  host = document.createElement('div')
  document.body.append(host)
  // eslint-disable-next-line vue/one-component-per-file -- Separate mount fixtures exercise different hosts in the same suite.
  app = createApp({
    render: () => h(AttachmentBlock, {
      variant,
      onOpenMedia,
      block: { id: 1, type: 'attachments', attachments: [{
        type: 'file', name, mime: 'text/plain', size, url: 'https://example.invalid/synthetic', ...extra,
      }] },
    }),
  })
  if (open) app.provide(openAssetPreviewKey, open)
  app.mount(host)
  await nextTick()
  await nextTick()
}

describe('history attachment automatic line counts', () => {
  it.each(['attachment', 'content'] as const)('retires a failed scoped image in the %s variant without changing its reference or retrying', async (variant) => {
    const objectUrl = provideVerifiedImage()
    const hash = 'a'.repeat(64)
    const id = '10000000-0000-4000-8000-000000000001'
    const url = `/bots/${id}/sessions/${id}/delegations/${id}/attachments/${hash}`
    const attachment = { type: 'image', mime: 'image/png', content_hash: hash, url, metadata: { delegation_url: url } }
    const original = JSON.stringify(attachment)
    const open = vi.fn()
    await renderAttachment(0, 'original.png', attachment, undefined, variant, open)
    expect(host.querySelector('img')?.getAttribute('src')).toBe(objectUrl)
    host.querySelector('img')!.dispatchEvent(new Event('error'))
    await nextTick()
    expect(host.textContent).toContain('chat.attachmentUnavailable')
    expect(host.textContent).toContain('original.png')
    expect(host.querySelector('img')).toBeNull()
    expect(host.querySelector('button')).toBeNull()
    host.click()
    await nextTick()
    expect(open).not.toHaveBeenCalled()
    expect(fetchMock).not.toHaveBeenCalled()
    expect(JSON.stringify(attachment)).toBe(original)
  })

  it('keeps a loaded image preview available', async () => {
    const open = vi.fn()
    provideVerifiedImage()
    await renderAttachment(74, 'original.png', { type: 'image', mime: 'image/png' }, undefined, 'content', open)
    host.querySelector('img')!.dispatchEvent(new Event('load'))
    await nextTick()
    host.querySelector('button')!.click()
    expect(open).toHaveBeenCalledWith('https://example.invalid/synthetic', host.querySelector('button'))
    expect(host.textContent).not.toContain('chat.attachmentUnavailable')
  })

  it('uses durable scope-bound download outside a dock for stored originals', async () => {
    const hash = 'b'.repeat(64)
    await renderAttachment(3145747, 'original.bin', { content_hash: hash })
    host.querySelector('button')!.click()
    await nextTick()
    expect(transfer.save).toHaveBeenCalledWith('bot-a', hash, 3145747, undefined, 'original.bin', expect.any(AbortSignal))
  })

  it('starts only one download and aborts it on unmount without reporting an error', async () => {
    const { toast } = await import('@felinic/ui')
    let reject!: (error: Error) => void
    transfer.save.mockImplementationOnce(() => new Promise<void>((_, fail) => { reject = fail }))
    await renderAttachment(undefined, 'file.txt', { content_hash: 'c'.repeat(64) })
    const button = host.querySelector('button')!
    button.click()
    button.click()
    expect(transfer.save).toHaveBeenCalledTimes(1)
    const signal = transfer.save.mock.calls[0]![5] as AbortSignal
    expect(signal.aborted).toBe(false)
    app!.unmount()
    app = undefined
    expect(signal.aborted).toBe(true)
    reject(new Error('cancelled'))
    await flushAsync()
    expect(toast.error).not.toHaveBeenCalled()
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('passes a credential-free delegation scope into the asset dock', async () => {
    const hash = 'a'.repeat(64)
    const id = '10000000-0000-4000-8000-000000000001'
    const path = `/bots/${id}/sessions/${id}/delegations/${id}/attachments/${hash}`
    const open = vi.fn()
    await renderAttachment(undefined, 'file', { content_hash: hash, url: path, metadata: { delegation_url: path } }, open)
    host.querySelector('button')!.click()
    expect(open).toHaveBeenCalledWith(expect.objectContaining({ key: path, delegationUrl: path, contentHash: hash, src: undefined }))
  })

  it.each(['history.txt', 'history.csv'])('does not fetch a large %s and preserves size and explicit download', async (name) => {
    await renderAttachment(201 * 1024 * 1024, name)
    expect(fetchMock).not.toHaveBeenCalled()
    expect(host.textContent).toContain(name)
    expect(host.textContent).toContain('201.0 MB')
    expect(host.textContent).not.toContain('chat.attachmentLines')
    const download = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      expect(this.href).toBe('https://example.invalid/synthetic')
      expect(this.download).toBe(name)
    })
    host.querySelector('button')!.click()
    expect(download).toHaveBeenCalledOnce()
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it.each([undefined, -1, Number.NaN, Number.POSITIVE_INFINITY])('does not fetch an attachment with unknown or invalid size %s', async (size) => {
    await renderAttachment(size)
    expect(fetchMock).not.toHaveBeenCalled()
    expect(host.textContent).toContain('history.txt')
    expect(host.textContent).not.toContain('chat.attachmentLines')
  })

  it('still counts known small text files', async () => {
    fetchMock.mockResolvedValue(new Response('one\ntwo'))
    await renderAttachment(7)
    await flushAsync()
    expect(fetchMock).toHaveBeenCalledOnce()
    expect(host.textContent).toContain('chat.attachmentLines:2')
  })
})

async function flushAsync(turns = 6) {
  for (let i = 0; i < turns; i++) {
    await Promise.resolve()
    await nextTick()
  }
}

describe('attachment-block bounded text line counting', () => {
  const fetchMock = vi.fn<typeof fetch>()
  let container: HTMLElement
  let mountedApps: Array<ReturnType<typeof createApp>>

  beforeEach(() => {
    fetchMock.mockReset()
    vi.stubGlobal('fetch', fetchMock)
    container = document.createElement('div')
    document.body.append(container)
    mountedApps = []
  })

  afterEach(() => {
    for (const app of mountedApps) app.unmount()
    container.remove()
    vi.unstubAllGlobals()
  })

  function mountBlock(attachments: AttachmentItem[]) {
    const host = document.createElement('div')
    container.append(host)
    const block: AttachmentBlockModel = {
      id: 1,
      type: 'attachments',
      attachments,
    }
    // eslint-disable-next-line vue/one-component-per-file -- Separate mount fixtures exercise different hosts in the same suite.
    const app = createApp(AttachmentBlock, { block })
    app.mount(host)
    mountedApps.push(app)
    return host
  }

  it('counts lines accurately across streamed chunks when within the 256KB limit (FM-AB1)', async () => {
    const encoder = new TextEncoder()
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(encoder.encode('first line\nsec'))
        controller.enqueue(encoder.encode('ond line\nthird line'))
        controller.close()
      },
    })
    fetchMock.mockResolvedValueOnce(new Response(stream, {
      status: 200,
      headers: { 'content-length': '31' },
    }))

    const host = mountBlock([{
      type: 'file',
      name: 'notes.md',
      url: 'https://example.test/assets/notes.md',
      content_hash: 'hash-small-md',
      size: 31,
    }])
    await flushAsync()

    expect(fetchMock).toHaveBeenCalledTimes(1)
    const card = host.querySelector('[data-testid="attachment-card"]')!
    expect(card.getAttribute('data-lines')).toBe('3')
    expect(card.getAttribute('data-loading')).toBe('false')
  })

  it('skips fetch entirely when att.size or metadata.size exceeds 256KB (FM-AB2)', async () => {
    const host = mountBlock([
      {
        type: 'file',
        name: 'huge-dump.log',
        url: 'https://example.test/assets/huge-dump.log',
        content_hash: 'hash-known-size',
        size: 256 * 1024 + 1,
      },
      {
        type: 'file',
        name: 'huge-meta.json',
        url: 'https://example.test/assets/huge-meta.json',
        content_hash: 'hash-meta-size',
        metadata: { size: 512 * 1024 },
      },
    ])
    await flushAsync()

    expect(fetchMock).not.toHaveBeenCalled()
    const cards = [...host.querySelectorAll('[data-testid="attachment-card"]')]
    expect(cards).toHaveLength(2)
    for (const card of cards) {
      expect(card.getAttribute('data-lines')).toBe('')
      expect(card.getAttribute('data-loading')).toBe('false')
    }
  })

  it('cancels response body immediately when Content-Length exceeds 256KB and caches skipped across remounts (FM-AB3)', async () => {
    const cancelSpy = vi.fn(async () => {})
    const pullSpy = vi.fn()
    const stream = new ReadableStream<Uint8Array>(
      {
        pull: pullSpy,
        cancel: cancelSpy,
      },
      { highWaterMark: 0 },
    )
    fetchMock.mockResolvedValueOnce(new Response(stream, {
      status: 200,
      headers: { 'content-length': String(1024 * 1024) },
    }))

    const att: AttachmentItem = {
      type: 'file',
      name: 'server-trace.txt',
      url: 'https://example.test/assets/server-trace.txt',
      content_hash: 'hash-oversized-header',
      size: 31,
    }
    const host1 = mountBlock([att])
    await flushAsync()

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(cancelSpy).toHaveBeenCalledTimes(1)
    expect(pullSpy).not.toHaveBeenCalled()
    const card1 = host1.querySelector('[data-testid="attachment-card"]')!
    expect(card1.getAttribute('data-lines')).toBe('')
    expect(card1.getAttribute('data-loading')).toBe('false')

    // Virtual-scroll remount with the same content_hash must hit `'skipped'` cache without refetching.
    mountBlock([att])
    await flushAsync()
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('aborts streaming reader immediately once cumulative chunks exceed 256KB without hanging on unread tail (FM-AB4)', async () => {
    const cancelSpy = vi.fn(async () => {})
    let pullIndex = 0
    const chunk160KB = new Uint8Array(160 * 1024).fill(0x61)
    chunk160KB[10] = 0x0a

    // If the reader failed to abort after chunk 2 (320KB > 256KB), pull #3 would hang forever.
    const stream = new ReadableStream<Uint8Array>(
      {
        pull(controller) {
          pullIndex += 1
          if (pullIndex <= 2) {
            controller.enqueue(chunk160KB)
            return
          }
          return new Promise<void>(() => {})
        },
        cancel: cancelSpy,
      },
      { highWaterMark: 0 },
    )
    fetchMock.mockResolvedValueOnce(new Response(stream, { status: 200 }))

    const att: AttachmentItem = {
      type: 'file',
      name: 'chunked-giant.csv',
      url: 'https://example.test/assets/chunked-giant.csv',
      content_hash: 'hash-oversized-stream',
      size: 31,
    }
    const host = mountBlock([att])
    await flushAsync(10)

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(pullIndex).toBe(2)
    expect(cancelSpy).toHaveBeenCalledTimes(1)
    const card = host.querySelector('[data-testid="attachment-card"]')!
    expect(card.getAttribute('data-lines')).toBe('')
    expect(card.getAttribute('data-loading')).toBe('false')

    // Remounting also respects the cached `'skipped'` marker.
    mountBlock([att])
    await flushAsync()
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })
})
