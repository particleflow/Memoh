<template>
  <div class="flex flex-wrap gap-2">
    <template
      v-for="(att, i) in block.attachments"
      :key="i"
    >
      <div
        v-if="failedImages.has(imageReferenceKey(att)) || unavailableSources.has(getUrl(att))"
        role="status"
        class="text-body text-muted-foreground"
      >
        <span>{{ getDisplayName(att) }}</span>
        <p>{{ t('chat.attachmentUnavailable') }}</p>
      </div>

      <!-- Content image/video (assistant body): an image the bot posts into the
           reply is content, not an attachment chip, so it keeps its natural
           aspect ratio (a screenshot stays a rectangle) — bounded by the column
           width and a max height, never cropped square. -->
      <button
        v-else-if="variant === 'content' && (isImage(att) || isVideo(att)) && getUrl(att)"
        type="button"
        class="block w-fit max-w-[min(28rem,100%)] cursor-pointer overflow-hidden rounded-lg border border-border focus:outline-none focus-visible:ring-2 focus-visible:ring-ring/60"
        @click="handleMediaClick(att, $event)"
      >
        <video
          v-if="isVideo(att)"
          :src="getUrl(att)"
          class="block h-auto max-h-80 w-auto max-w-full object-contain"
          preload="metadata"
          muted
          playsinline
        />
        <img
          v-else
          :src="getUrl(att)"
          :alt="String(att.name ?? '')"
          class="block h-auto max-h-80 w-auto max-w-full object-contain"
          loading="eager"
          decoding="async"
          :elementtiming="imageTimingElement(getUrl(att))"
          @load="imageTimingLoaded"
          @error="imageTimingFailed($event); markImageUnavailable(getUrl(att))"
        >
      </button>

      <!-- Image / video thumbnail (uploaded attachment chip) -->
      <button
        v-else-if="(isImage(att) || isVideo(att)) && getUrl(att)"
        type="button"
        class="cursor-pointer rounded-lg focus:outline-none focus-visible:ring-2 focus-visible:ring-ring/60"
        @click="handleMediaClick(att, $event)"
      >
        <ChatAttachmentCard
          v-bind="harmonyTransfer(att)"
          kind="media"
          :src="getUrl(att)"
          :video="isVideo(att)"
          :element-timing="imageTimingElement(getUrl(att))"
          :name="String(att.name ?? '')"
          interactive
          @load.capture="imageTimingLoaded"
          @error.capture="imageTimingFailed"
          @media-error="markImageUnavailable"
        />
      </button>

      <HarmonyVoicePlayer
        v-else-if="isAudio(att)"
        :src="getUrl(att) || undefined"
        :file="harmonyAudioFile(att)"
        :peaks="Array.isArray(att.metadata?.voice_peaks) ? att.metadata.voice_peaks as number[] : undefined"
        :duration-ms="Number(att.metadata?.voice_duration_ms) || undefined"
        :handle="typeof att.metadata?.voice_handle === 'string' ? att.metadata.voice_handle : undefined"
        :transfer="typeof att.metadata?.harmony_transfer === 'string' ? att.metadata.harmony_transfer : undefined"
        :wire-loaded="harmonyTransfer(att).wireLoaded"
        :wire-total="harmonyTransfer(att).wireTotal"
        :save-original="att.content_hash ? () => saveOriginal(att) : undefined"
      />
      <!-- Audio player -->
      <!-- Container file attachment — open in file manager -->
      <button
        v-else-if="getContainerPath(att)"
        type="button"
        class="cursor-pointer rounded-lg focus:outline-none focus-visible:ring-2 focus-visible:ring-ring/60"
        :title="getContainerPath(att)"
        @click="handleOpenContainerFile(att)"
      >
        <ChatAttachmentCard
          v-bind="harmonyTransfer(att)"
          kind="file"
          :name="getDisplayName(att)"
          :ext="getExt(att)"
          interactive
        />
      </button>

      <!-- Uploaded file — open in an in-app preview tab -->
      <button
        v-else-if="getUrl(att)"
        type="button"
        class="cursor-pointer rounded-lg focus:outline-none focus-visible:ring-2 focus-visible:ring-ring/60"
        :title="getDisplayName(att)"
        @click="handleOpenFile(att)"
      >
        <ChatAttachmentCard
          v-bind="harmonyTransfer(att)"
          kind="file"
          :name="getDisplayName(att)"
          :ext="getExt(att)"
          :size="attachmentSize(att)"
          :lines="linesFor(att)"
          :loading="isCounting(att)"
          interactive
        />
      </button>

      <!-- Non-accessible attachment -->
      <ChatAttachmentCard
        v-else
        v-bind="harmonyTransfer(att)"
        kind="file"
        :name="getDisplayName(att)"
        :ext="getExt(att)"
      />
    </template>
  </div>
</template>

<script lang="ts">
import { onAuthSessionCleared } from '@/lib/auth-session'

// Line counts for sent text attachments, shared at module scope so a reconcile
// (optimistic → persisted) or a virtual-scroll re-mount doesn't refetch. Keyed
// by content hash when known (stable), else the source URL. Oversized text
// attachments record 'skipped' so re-mounts never re-attempt downloading them.
const MAX_LINE_COUNT_TEXT_BYTES = 256 * 1024
const lineCountCache = new Map<string, number | 'skipped'>()

onAuthSessionCleared(() => {
  lineCountCache.clear()
})
</script>

<script setup lang="ts">
import { inject, reactive, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { attachmentSize, useAttachmentTransfer } from '@/extensions/transfer/attachment-transfer'
import { toast } from '@felinic/ui'
import { fileApiFetch } from '@/lib/api-client'
import type { AttachmentBlock, AttachmentItem } from '@/store/chat-list'
import { useChatStore } from '@/store/chat-list'
import { isTextFile } from '@/components/file-manager/utils'
import { resolveUrl } from '../composables/useMediaGallery'
import { openInFileManagerKey, openAssetPreviewKey } from '../composables/useFileManagerProvider'
import ChatAttachmentCard from './chat-attachment-card.vue'
import HarmonyVoicePlayer from '@/lib/HarmonyVoicePlayer.vue'
import { originalBlob, saveOriginal } from '@/lib/harmony-files'
import { imageTimingCard, imageTimingURL, imageTimingElement, imageTimingLoaded, imageTimingFailed } from '@/lib/harmony-image-timing'
function harmonyTransfer(att: AttachmentItem) {
  return { transfer: typeof att.metadata?.harmony_transfer === 'string' ? att.metadata.harmony_transfer : undefined,
    wireLoaded: typeof att.metadata?.harmony_upload_wire_loaded === 'number' ? att.metadata.harmony_upload_wire_loaded : undefined,
    wireTotal: typeof att.metadata?.harmony_upload_wire_total === 'number' ? att.metadata.harmony_upload_wire_total : undefined }
}
function harmonyAudioFile(att: AttachmentItem): Blob | undefined {
  const file = att.metadata?.harmony_voice_file
  return file instanceof Blob ? file : undefined
}

const props = withDefaults(defineProps<{
  block: AttachmentBlock
  onOpenMedia?: (src: string, origin?: HTMLElement) => void
  // 'attachment' (default) = uploaded-file chips (square media cards); 'content'
  // = images the assistant posts in its reply body, rendered inline at their
  // natural aspect ratio.
  variant?: 'attachment' | 'content'
}>(), {
  variant: 'attachment',
})

const chatStore = useChatStore()
const openInFileManager = inject(openInFileManagerKey, undefined)
const openAssetPreview = inject(openAssetPreviewKey, undefined)
const { t } = useI18n()
const { unavailableSources, download } = useAttachmentTransfer(resolveAttBotId, t)

// A sent text file should read exactly like its composer preview did — same line
// count, same "load then appear" shimmer. The composer had the File object to
// read; here the file lives in the media store, so we fetch the asset once and
// count its lines the same way (split on '\n'). 'counting' shimmers the card
// until the fetch resolves; a number reveals it with the count.
const lineCounts = reactive<Record<string, number | 'counting'>>({})

function attachmentKey(att: AttachmentItem): string {
  const hash = String(att.content_hash ?? '').trim()
  return hash || getUrl(att)
}

function isTextAttachment(att: AttachmentItem): boolean {
  if (isImage(att) || isVideo(att) || isAudio(att)) return false
  return isTextFile(getDisplayName(att))
}

function knownAttachmentBytes(att: AttachmentItem): number | null {
  if (typeof att.size === 'number' && Number.isFinite(att.size) && att.size >= 0) {
    return att.size
  }
  const metaSize = (att.metadata as Record<string, unknown> | undefined)?.size
  if (typeof metaSize === 'number' && Number.isFinite(metaSize) && metaSize >= 0) {
    return metaSize
  }
  if (typeof att.base64 === 'string' && att.base64.length > 0) {
    return Math.floor(att.base64.length * 0.75)
  }
  return null
}

async function readBoundedTextLines(res: Response): Promise<number | 'skipped'> {
  const headerLength = Number(res.headers.get('content-length'))
  if (Number.isFinite(headerLength) && headerLength > MAX_LINE_COUNT_TEXT_BYTES) {
    void res.body?.cancel().catch(() => {})
    return 'skipped'
  }
  const reader = res.body?.getReader()
  if (!reader) {
    const text = await res.text()
    if (text.length > MAX_LINE_COUNT_TEXT_BYTES) return 'skipped'
    return text.split('\n').length
  }
  let totalBytes = 0
  let newlineCount = 0
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      if (!value) continue
      totalBytes += value.byteLength
      if (totalBytes > MAX_LINE_COUNT_TEXT_BYTES) {
        await reader.cancel().catch(() => {})
        return 'skipped'
      }
      for (let i = 0; i < value.length; i++) {
        if (value[i] === 0x0a) newlineCount++
      }
    }
    return newlineCount + 1
  } finally {
    reader.releaseLock()
  }
}

async function ensureLineCount(att: AttachmentItem) {
  if (!isTextAttachment(att)) return
  const knownBytes = knownAttachmentBytes(att)
  if (knownBytes === null || knownBytes > MAX_LINE_COUNT_TEXT_BYTES) return
  const url = getUrl(att)
  if (!url) return
  const key = attachmentKey(att)
  if (!key || key in lineCounts) return
  const cached = lineCountCache.get(key)
  if (cached === 'skipped') return
  if (cached != null) {
    lineCounts[key] = cached
    return
  }
  lineCounts[key] = 'counting'
  try {
    const res = await fileApiFetch(url)
    if (!res.ok) throw new Error(`HTTP ${res.status}`)
    const count = await readBoundedTextLines(res)
    lineCountCache.set(key, count)
    if (count === 'skipped') {
      delete lineCounts[key]
      return
    }
    lineCounts[key] = count
  } catch {
    // Counting failed — drop the shimmer and show the file without a count.
    delete lineCounts[key]
  }
}

watch(() => props.block.attachments, (atts) => {
  for (const att of atts) void ensureLineCount(att)
}, { immediate: true })

function linesFor(att: AttachmentItem): number | null {
  const v = lineCounts[attachmentKey(att)]
  return typeof v === 'number' ? v : null
}

function isCounting(att: AttachmentItem): boolean {
  return lineCounts[attachmentKey(att)] === 'counting'
}

// This component only exposes complete, verified NAS image bytes.
const imageUrls = reactive<Record<string, string>>({})
const failedImages = reactive(new Set<string>())

function imageReferenceKey(att: AttachmentItem): string {
  return JSON.stringify([att.content_hash, att.bot_id ?? att.metadata?.bot_id,
    att.storage_key ?? att.metadata?.storage_key, att.size, att.mime, att.metadata?.delegation_url])
}

watch(() => JSON.stringify([...new Set(props.block.attachments.filter(isImage).map(imageReferenceKey))].sort()),
  (_keys, _previous, onCleanup) => {
    const controller = new AbortController()
    const urls: string[] = []
    const seen = new Set<string>()
    onCleanup(() => {
      controller.abort()
      for (const url of urls) URL.revokeObjectURL(url)
      for (const key of Object.keys(imageUrls)) delete imageUrls[key]
    })
    for (const att of props.block.attachments.filter(isImage)) {
      const key = imageReferenceKey(att)
      if (seen.has(key)) continue
      seen.add(key)
      if (failedImages.has(key)) continue
      imageTimingCard(att)
      void originalBlob(att, controller.signal).then((blob) => {
        if (controller.signal.aborted) return
        const url = URL.createObjectURL(blob)
        imageTimingURL(blob, url)
        urls.push(url)
        imageUrls[key] = url
      }).catch(() => { if (!controller.signal.aborted) markImageUnavailable(resolveUrl(att), key) })
    }
  }, { immediate: true })

function getUrl(att: AttachmentItem): string {
  return isImage(att) ? imageUrls[imageReferenceKey(att)] || '' : resolveUrl(att)
}

function markImageUnavailable(src: string, referenceKey?: string) {
  if (referenceKey) failedImages.add(referenceKey)
  if (src) unavailableSources.add(src)
  for (const [key, url] of Object.entries(imageUrls)) {
    if (url === src) failedImages.add(key)
  }
}

function isImage(att: AttachmentItem): boolean {
  const type = String(att.type ?? '').toLowerCase()
  if (type === 'image' || type === 'gif') return true
  const mime = String(att.mime ?? '').toLowerCase()
  return mime.startsWith('image/')
}

function isVideo(att: AttachmentItem): boolean {
  const type = String(att.type ?? '').toLowerCase()
  if (type === 'video') return true
  const mime = String(att.mime ?? '').toLowerCase()
  return mime.startsWith('video/')
}

function isAudio(att: AttachmentItem): boolean {
  const type = String(att.type ?? '').toLowerCase()
  if (type === 'audio' || type === 'voice') return true
  const mime = String(att.mime ?? '').toLowerCase()
  return mime.startsWith('audio/')
}

function getContainerPath(att: AttachmentItem): string {
  const direct = String(att.path ?? '').trim()
  if (direct) return direct
  const meta = att.metadata as Record<string, unknown> | undefined
  return String(meta?.source_path ?? '').trim()
}

function getDisplayName(att: AttachmentItem): string {
  if (att.name) return String(att.name)
  const p = getContainerPath(att)
  if (p) return p.split('/').pop() || p
  if (att.storage_key) return String(att.storage_key)
  return 'file'
}

function getExt(att: AttachmentItem): string {
  const name = getDisplayName(att)
  const dot = name.lastIndexOf('.')
  return dot > 0 ? name.slice(dot + 1).toUpperCase() : ''
}

function handleMediaClick(att: AttachmentItem, event: Event) {
  const src = isImage(att) ? resolveUrl({ ...att }) : getUrl(att)
  if (src && props.onOpenMedia) {
    props.onOpenMedia(src, event.currentTarget instanceof HTMLElement ? event.currentTarget : undefined)
  }
}

function handleOpenContainerFile(att: AttachmentItem) {
  const path = getContainerPath(att)
  if (path && openInFileManager) {
    openInFileManager(path, false)
  }
}

function resolveAttBotId(att: AttachmentItem): string {
  const direct = String(att.bot_id ?? '').trim()
  if (direct) return direct
  const meta = att.metadata as Record<string, unknown> | undefined
  const fromMeta = String(meta?.bot_id ?? '').trim()
  if (fromMeta) return fromMeta
  return (chatStore.currentBotId ?? '').trim()
}

// Stable fallback key for an attachment that has no content hash yet (an
// optimistic, just-sent file): derive one from the name + source so reopening
// the same file refocuses its tab instead of stacking duplicates.
function stableKey(input: string): string {
  let hash = 5381
  for (let i = 0; i < input.length; i++) {
    hash = ((hash << 5) + hash + input.charCodeAt(i)) >>> 0
  }
  return hash.toString(36)
}

function handleOpenFile(att: AttachmentItem) {
  const url = getUrl(att)
  if (!url) return
  const name = getDisplayName(att)
  const contentHash = String(att.content_hash ?? '').trim()
  // resolveUrl above has already validated the path and its matching hash.
  const delegationUrl = typeof att.metadata?.delegation_url === 'string' ? att.metadata.delegation_url : undefined
  if (openAssetPreview) {
    openAssetPreview({
      key: delegationUrl || contentHash || stableKey(`${name}:${url}`),
      name,
      botId: contentHash ? resolveAttBotId(att) : undefined,
      contentHash: contentHash || undefined,
      storageKey: String(att.storage_key ?? att.metadata?.storage_key ?? '') || undefined,
      size: attachmentSize(att),
      mime: att.mime,
      delegationUrl,
      src: contentHash ? undefined : url,
    })
    return
  }
  const nativeAttachmentsAvailable = Boolean((window as Window & { begoniaNative?: unknown }).begoniaNative)
  if (contentHash && !nativeAttachmentsAvailable) {
    return download(att, contentHash, delegationUrl, name)
  }
  // Rendered outside a dock (no preview host): download rather than hand a
  // data:/blob URL to the OS, which would prompt to pick an external app.
  if (!nativeAttachmentsAvailable && !contentHash) {
    const a = document.createElement('a')
    a.href = url
    a.download = name || 'file'
    a.click()
    return
  }
  void saveOriginal(att).catch(() => { toast.error('原件未保存，请重试') })
}
</script>
