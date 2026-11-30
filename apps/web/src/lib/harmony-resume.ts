import { shallowReactive } from 'vue'
import { enumerateNativeAttachments, nativeAttachmentCommand, nativeAttachmentsAvailable, nativeUploadErrorCode,
  validateNativeAttachments, type NativeAttachment, type NativeEnumeratedAttachment, type NativeUploadReceipt } from './harmony-resumable'
import { authSessionGeneration, onAuthSessionCleared } from '@/lib/auth-session'

// Restart reconciliation (kill-equals-pause): the durable native journal
// survives process death, and a fresh login re-reads it and drives unfinished
// transfers to "attachment ready" only. No message is ever sent. Unknown
// write outcomes (create-unknown, legacy-unknown) ride the same run: the
// engine resolves them from server evidence and only a resolution failure
// surfaces for the user, who can still discard each entry.
export type NativeUploadRecoveryDisposition = 'queued' | 'resuming' | 'ready' | 'failed' | 'paused'
export interface NativeUploadRecoveryEntry {
  attachment: NativeEnumeratedAttachment
  disposition: NativeUploadRecoveryDisposition
  code?: string
}
export const nativeUploadRecovery = shallowReactive({
  phase: 'idle' as 'idle' | 'active' | 'done',
  entries: [] as NativeUploadRecoveryEntry[],
})

let generation = -1
let controller: AbortController | undefined
let stopAll = false
let inflight: { entry: NativeUploadRecoveryEntry; settle: Promise<void> } | undefined

export function resumeNativeUploads(): void {
  if (!nativeAttachmentsAvailable) return
  const current = authSessionGeneration()
  // Once per authenticated session; the ready publish fires on every route.
  if (nativeUploadRecovery.phase !== 'idle' && generation === current) return
  generation = current
  stopAll = false
  nativeUploadRecovery.phase = 'active'
  void reconcile().catch(() => { nativeUploadRecovery.phase = 'done' })
}

export function cancelNativeUploadRecovery(): void {
  stopAll = true
  controller?.abort()
}

export async function discardRecoveredUpload(entry: NativeUploadRecoveryEntry): Promise<void> {
  if (inflight?.entry === entry) { controller?.abort(); await inflight.settle }
  await nativeAttachmentCommand('upload.discard', entry.attachment.bot, entry.attachment.scope,
    { handle: entry.attachment.handle })
  nativeUploadRecovery.entries = nativeUploadRecovery.entries.filter(item => item !== entry)
}

async function reconcile(): Promise<void> {
  const found = await enumerateNativeAttachments()
  const entries: NativeUploadRecoveryEntry[] = []
  const queue: NativeUploadRecoveryEntry[] = []
  for (const attachment of found) {
    const entry: NativeUploadRecoveryEntry = shallowReactive({ attachment, disposition: 'queued' })
    if (attachment.state === 'ready') entry.disposition = 'ready'
    // uploading, staged, create-unknown and legacy-unknown all ride the same
    // run; the engine resolves unknown outcomes from server evidence.
    else queue.push(entry)
    entries.push(entry)
  }
  nativeUploadRecovery.entries = entries
  for (const entry of queue) {
    // A discarded entry left the list; its journal is gone and no run is owed.
    if (!nativeUploadRecovery.entries.includes(entry) || generation !== authSessionGeneration()) {
      entry.disposition = 'paused'
      continue
    }
    entry.disposition = 'resuming'
    let yielded = false
    const mine = new AbortController(); controller = mine
    const settle = (async () => {
      try {
        const receipt = await nativeAttachmentCommand<NativeUploadReceipt>('upload.run', entry.attachment.bot,
          entry.attachment.scope, { handle: entry.attachment.handle }, mine.signal)
        if (receipt && receipt.content_hash === entry.attachment.hash && receipt.size_bytes === entry.attachment.size) {
          entry.disposition = 'ready'
        } else { entry.disposition = 'failed'; entry.code = 'UPLOAD_RECEIPT_INVALID' }
      } catch (error) {
        if (mine.signal.aborted || generation !== authSessionGeneration()) entry.disposition = 'paused'
        else if (nativeUploadErrorCode(error) === 'UPLOAD_BUSY') { entry.disposition = 'paused'; yielded = true }
        else { entry.disposition = 'failed'; entry.code = nativeUploadErrorCode(error) }
      } finally { if (controller === mine) { controller = undefined; inflight = undefined } }
    })()
    inflight = { entry, settle }
    await settle
    // A user transfer owns the single native slot, or reconciliation was
    // cancelled: the remaining journals stay paused, never cancelled.
    if (yielded || stopAll || generation !== authSessionGeneration()) {
      for (const rest of queue) { if (rest.disposition === 'queued') rest.disposition = 'paused' }
      break
    }
  }
  nativeUploadRecovery.phase = 'done'
}

if (nativeAttachmentsAvailable) onAuthSessionCleared(() => {
  generation = -1
  stopAll = true
  controller?.abort()
  controller = undefined
  inflight = undefined
  nativeUploadRecovery.phase = 'idle'
  nativeUploadRecovery.entries = []
})

export function recoveredAttachmentsInScope(scope: string): NativeUploadRecoveryEntry[] {
  // Same scope rule as the existing restore window: exact scope, or any draft
  // scope while recovering drafts.
  return nativeUploadRecovery.entries.filter(entry => entry.attachment.scope === scope
    || (scope.startsWith('draft:') && entry.attachment.scope.startsWith('draft:')))
}

export function restoreRecoveredUpload(entry: NativeUploadRecoveryEntry, scope: string): NativeAttachment[] {
  // Ready originals re-enter the existing composer chain; nothing is sent.
  if (entry.disposition !== 'ready') throw new Error('原件尚未就绪')
  return validateNativeAttachments([entry.attachment], scope, true)
}
