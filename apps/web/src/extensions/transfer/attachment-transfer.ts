import { onScopeDispose, reactive } from 'vue'
import type { Composer } from 'vue-i18n'
import { toast } from '@felinic/ui'
import { MediaRecoveryError, saveMediaDownload } from '@/lib/media-transfer'
import { resolveApiErrorMessage } from '@/utils/api-error'
import type { AttachmentItem } from '@/store/chat-list'

export function attachmentSize(att: AttachmentItem): number | undefined {
  const size = att.size
  return typeof size === 'number' && Number.isSafeInteger(size) && size >= 0 ? size : undefined
}

export function useAttachmentTransfer(resolveAttBotId: (att: AttachmentItem) => string, t: Composer['t']) {
  const unavailableSources = reactive(new Set<string>())
  let downloadController: AbortController | undefined
  onScopeDispose(() => downloadController?.abort())

  function handleMediaError(event: Event) {
    const src = (event.currentTarget as HTMLMediaElement | HTMLImageElement).getAttribute('src')
    if (src) unavailableSources.add(src)
  }

  async function download(att: AttachmentItem, contentHash: string, delegationUrl: string | undefined, name: string) {
    if (downloadController) return
    const controller = new AbortController()
    downloadController = controller
    try {
      await saveMediaDownload(resolveAttBotId(att), contentHash, attachmentSize(att), delegationUrl, name, controller.signal)
    } catch (error) {
      if (!controller.signal.aborted) toast.error(error instanceof MediaRecoveryError
        ? t(`chat.mediaRecovery.${error.reason}`)
        : resolveApiErrorMessage(error, t('bots.files.readFailed')))
    } finally { if (downloadController === controller) downloadController = undefined }
  }

  return { unavailableSources, handleMediaError, download }
}
