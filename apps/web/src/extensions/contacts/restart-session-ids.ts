import type { PrivateChatEntry } from '@/composables/api/useChat'

export function restartSessionIds(sessionId: string | null, contactChoice: PrivateChatEntry | null, visibleSessionIds: readonly string[]) {
  const sessionsToStart = new Set<string>()
  if (sessionId && !contactChoice) sessionsToStart.add(sessionId)
  for (const visibleSessionId of visibleSessionIds) {
    sessionsToStart.add(visibleSessionId)
  }
  return sessionsToStart
}
