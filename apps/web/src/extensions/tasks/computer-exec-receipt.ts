import { computed } from 'vue'

export function useComputerExecReceipt(resolveResult: () => Record<string, unknown> | null, labels: {
  completed: () => string
  uncertain: () => string
  retained: (id: unknown) => string
  truncated: () => string
}) {
  const computerReceipt = computed(() => {
    const result = resolveResult()
    const receipt = result?.result && typeof result.result === 'object'
      ? result.result as Record<string, unknown> : result
    return typeof receipt?.cleanup_required === 'boolean' && typeof receipt.state === 'string' ? receipt : null
  })
  const combinedOutput = computed(() => {
    const value = computerReceipt.value?.output
    return typeof value === 'string' ? value : ''
  })
  const computerNotice = computed(() => {
    const receipt = computerReceipt.value
    if (!receipt) return ''
    const parts = [receipt.state === 'completed' ? labels.completed() : labels.uncertain()]
    if (receipt.cleanup_required) parts.push(labels.retained(receipt.workspace_id || ''))
    if (receipt.truncated) parts.push(labels.truncated())
    return parts.join(' ')
  })
  return { computerReceipt, combinedOutput, computerNotice }
}
