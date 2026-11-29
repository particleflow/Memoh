<template>
  <div
    v-if="nativeAttachmentsAvailable"
    class="space-y-1 px-2 text-body"
    aria-label="原件附件"
  >
    <span
      v-if="busy"
      role="status"
    > 正在处理原件…</span>
    <span
      v-else-if="recoveryActive"
      role="status"
    > 正在恢复未完成传输…</span>
    <Button
      v-if="busy"
      variant="ghost"
      @click="cancel"
    >
      暂停处理
    </Button>
    <Button
      v-else-if="recoveryActive"
      variant="ghost"
      @click="cancelNativeUploadRecovery()"
    >
      暂停恢复
    </Button>
    <p
      v-if="error && error.message"
      role="alert"
    >
      {{ error.message }}
    </p>
    <div
      v-for="entry in scopeRecovery"
      :key="entry.attachment.handle"
      class="space-y-1"
    >
      <span class="min-w-0 truncate">{{ entry.attachment.name }} · {{ recoveryLabel(entry) }}</span>
      <Button
        v-if="entry.disposition === 'ready'"
        variant="ghost"
        :disabled="disabled || busy"
        @click="restoreRecovery(entry)"
      >
        恢复
      </Button>
      <Button
        variant="ghost"
        :disabled="disabled"
        @click="discardRecovery(entry)"
      >
        移除
      </Button>
    </div>
    <div
      v-for="file in modelValue"
      :key="file.handle"
      class="space-y-1"
    >
      <img
        v-if="showPreviews && file.type.startsWith('image/')"
        :src="preview(file)"
        :alt="file.name"
        class="max-h-40 max-w-full object-contain"
      >
      <audio
        v-else-if="showPreviews && file.type.startsWith('audio/')"
        :src="preview(file)"
        controls
        preload="none"
        class="max-w-full"
      />
      <video
        v-else-if="showPreviews && file.type.startsWith('video/')"
        :src="preview(file)"
        controls
        preload="none"
        class="max-h-48 max-w-full"
      />
      <span class="min-w-0 truncate">{{ file.name }} · {{ Math.ceil(file.size / 1024) }} KiB</span>
      <Button
        variant="ghost"
        :disabled="disabled || busy"
        @click="remove(file)"
      >
        移除
      </Button>
    </div>
  </div>
</template>
<script setup lang="ts">
import { ref, computed, watch, onBeforeUnmount, onMounted } from 'vue'
import { Button } from '@felinic/ui'
import { nativeAttachmentCommand, nativeAttachmentsAvailable, releaseNativeAttachmentView, validateNativeAttachments, nativeUploadFailure, type NativeAttachment, type NativeUploadFailure } from './harmony-resumable'
import { cancelNativeUploadRecovery, discardRecoveredUpload, recoveredAttachmentsInScope, restoreRecoveredUpload, type NativeUploadRecoveryEntry } from './harmony-resume'
import { restoreNativeUploadFailures } from './harmony-upload-failures'
import { NATIVE_VIEW_DETACHED } from './harmony-transfer-lifetime'
import { onAuthSessionCleared } from '@/lib/auth-session'
const props = defineProps<{ botId: string; scope: string; disabled: boolean; active?: boolean; modelValue: NativeAttachment[] }>()
const emit = defineEmits<{ 'update:modelValue': [NativeAttachment[]] }>()
const busy = ref(false), error = ref<{ message: string; failure?: NativeUploadFailure }>()
const showPreviews = ref(true)
let controller: AbortController | undefined
function cancel() { controller?.abort(); controller = undefined; busy.value = false; if (!error.value?.failure) error.value = undefined }
function suspend() { controller?.abort(NATIVE_VIEW_DETACHED); controller = undefined; busy.value = false; showPreviews.value = false; void releaseNativeAttachmentView().catch(() => {}) }
function reset() { suspend(); error.value = undefined; emit('update:modelValue', []) }
watch(() => [props.botId, props.scope], reset, { flush: 'sync' })
watch(() => props.active, active => { if (active === false) suspend(); else void reopenPreviews() }, { flush: 'sync' })
const off = onAuthSessionCleared(reset)
onBeforeUnmount(() => { suspend(); off() })
onMounted(() => { void restoreNativeUploadFailures(props.botId).catch(() => {}) })
async function action(kind: string, fields: { handle?: string; photos?: boolean; recoverDrafts?: boolean } = {}, scope = props.scope) {
  if (busy.value || props.disabled || !props.botId) return
  const mine = new AbortController(); controller = mine; busy.value = true; error.value = undefined
  try {
    const result = await nativeAttachmentCommand<unknown>(kind, props.botId, scope, fields, mine.signal)
    if (mine.signal.aborted) return
    if (kind === 'upload.discard') emit('update:modelValue', props.modelValue.filter(file => file.handle !== fields.handle))
    else {
      const files = validateNativeAttachments(result, scope, fields.recoverDrafts)
      const merged = new Map(props.modelValue.map(file => [file.handle, file]))
      for (const file of files) merged.set(file.handle, file)
      emit('update:modelValue', [...merged.values()])
      showPreviews.value = true
    }
  } catch (cause) { if (!mine.signal.aborted) error.value = { message: cause instanceof Error ? cause.message : '原件操作未完成', failure: nativeUploadFailure(cause) } }
  finally { if (controller === mine) { controller = undefined; busy.value = false } }
}
async function reopenPreviews() {
  void restoreNativeUploadFailures(props.botId).catch(() => {})
  if (busy.value || !props.modelValue.length || !props.botId) return
  const mine = new AbortController(); controller = mine; busy.value = true; error.value = undefined
  try {
    for (const file of props.modelValue) {
      const value = await nativeAttachmentCommand<unknown>('upload.list', props.botId, file.scope, { handle: file.handle }, mine.signal)
      const found = validateNativeAttachments(value, file.scope)
      if (found.length !== 1 || found[0]?.handle !== file.handle || found[0]?.hash !== file.hash || found[0]?.size !== file.size) throw new Error('原件预览需重新恢复')
    }
    if (!mine.signal.aborted) showPreviews.value = true
  } catch (cause) { if (!mine.signal.aborted) error.value = { message: cause instanceof Error ? cause.message : '原件预览未获授权', failure: nativeUploadFailure(cause) } }
  finally { if (controller === mine) { controller = undefined; busy.value = false } }
}
const preview = (file: NativeAttachment) => 'begonia-client://app/upload/' + file.handle
const select = (photos = false) => action('upload.select', { photos })
const remove = (file: NativeAttachment) => action('upload.discard', { handle: file.handle }, file.scope)
// Restart reconciliation entries for this scope; ready items already sitting in
// the composer are not listed again. Every entry keeps its existing discard.
const scopeRecovery = computed(() => recoveredAttachmentsInScope(props.scope)
  .filter(entry => !(entry.disposition === 'ready' && props.modelValue.some(file => file.handle === entry.attachment.handle))))
const recoveryActive = computed(() => scopeRecovery.value.some(entry => entry.disposition === 'queued' || entry.disposition === 'resuming'))
function recoveryLabel(entry: NativeUploadRecoveryEntry): string {
  if (entry.disposition === 'ready') return '就绪'
  if (entry.disposition === 'queued' || entry.disposition === 'resuming') return '恢复中'
  if (entry.disposition === 'paused') return '已暂停'
  return entry.code === 'UPLOAD_RECEIPT_UNAVAILABLE' ? '原上传回执不可用；原件已保留，下次恢复自动重传'
    : entry.code === 'UPLOAD_COMPLETE_UNCERTAIN' ? '完成结果未确认；下次恢复自动补齐' : '恢复未完成'
}
function restoreRecovery(entry: NativeUploadRecoveryEntry) {
  if (busy.value || props.disabled) return
  const files = restoreRecoveredUpload(entry, props.scope)
  const merged = new Map(props.modelValue.map(file => [file.handle, file]))
  for (const file of files) merged.set(file.handle, file)
  emit('update:modelValue', [...merged.values()])
  showPreviews.value = true
}
async function discardRecovery(entry: NativeUploadRecoveryEntry) {
  if (busy.value || props.disabled) return
  try { await discardRecoveredUpload(entry) }
  catch (cause) { error.value = { message: cause instanceof Error ? cause.message : '原件操作未完成' } }
}
defineExpose({ select, busy, error, restoreRecovery, discardRecovery })
</script>
