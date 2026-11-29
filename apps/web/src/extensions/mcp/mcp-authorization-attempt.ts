import { startMCPAuthorizationFlow } from '@/utils/oauth/mcp-authorization-flow'

export function createMCPAuthorizationAttempt(getBotId: () => string, getConnectionId: () => string) {
  let generation = 0
  let cleanup: (() => void) | null = null
  return {
    context() {
      const botId = getBotId()
      const id = getConnectionId()
      const captured = generation
      return { botId, id, current: () => getBotId() === botId && getConnectionId() === id && generation === captured }
    },
    cancel(beforeDispose?: () => void) {
      generation++
      beforeDispose?.()
      cleanup?.()
      cleanup = null
    },
    start(options: Parameters<typeof startMCPAuthorizationFlow>[0]) {
      cleanup = startMCPAuthorizationFlow(options).dispose
    },
    finish() {
      cleanup = null
    },
  }
}
