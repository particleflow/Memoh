import { toast } from '@felinic/ui'
import type { Composer } from 'vue-i18n'
import { MediaRecoveryError, saveMediaDownload } from '@/lib/media-transfer'
import { resolveApiErrorMessage } from '@/utils/api-error'

export async function downloadDelegatedAsset(botId: string, delegationUrl: string | undefined, hash: string, size: number | undefined, name: string, signal: AbortSignal, t: Composer['t']) {
  try {
    await saveMediaDownload(botId, hash, size, delegationUrl, name, signal)
  } catch (error) {
    if (!signal.aborted) toast.error(error instanceof MediaRecoveryError
      ? t(`chat.mediaRecovery.${error.reason}`)
      : resolveApiErrorMessage(error, t('bots.files.readFailed')))
  }
}
