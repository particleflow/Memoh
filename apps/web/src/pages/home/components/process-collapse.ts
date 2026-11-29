import { processBlockKey } from './process-block-key'

// UI-only disclosure state for process groups, tool details and thinking blocks.
// Stable assistant render/block identities preserve tool and historical user
// toggles across the post-turn refetch without using mutable text as identity.
// Live thinking and groups with a live reasoning tail expand locally and clear
// stored openness so the terminal refetch lands collapsed. Cross-reload state
// resets to collapsed.
const MAX_OPEN_STATES = 2048
// This is session-only UI state, so keep recent toggles without growing for
// the full lifetime of a long-running desktop renderer.
const openState = new Map<string, boolean>()

export function getCollapseOpen(key: string): boolean | undefined {
  return key ? openState.get(key) : undefined
}

export function setCollapseOpen(key: string, open: boolean): void {
  if (!key) return
  openState.delete(key)
  openState.set(key, open)
  while (openState.size > MAX_OPEN_STATES) {
    const oldest = openState.keys().next().value
    if (oldest === undefined) break
    openState.delete(oldest)
  }
}

interface KeyableBlock {
  type: string
  id: number
}

export function toolCollapseKey(messageId: string, block: KeyableBlock): string {
  const key = processBlockKey(messageId, block)
  return key ? `tool/${key}` : ''
}

export function reasoningCollapseKey(messageId: string, block: KeyableBlock): string {
  const key = processBlockKey(messageId, block)
  return key ? `reasoning/${key}` : ''
}

// A group is identified by its first item. Its backend id is stable even while
// reasoning content and tool payloads continue to grow.
export function groupCollapseKey(messageId: string, items: KeyableBlock[]): string {
  const first = items[0]
  if (!first) return ''
  const key = processBlockKey(messageId, first)
  return key ? `group/${key}` : ''
}
