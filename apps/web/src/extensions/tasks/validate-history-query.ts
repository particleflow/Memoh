import type { LocationQuery } from 'vue-router'
import { resolveTaskHistoryAnchor } from '@/utils/task-history-link'

export function historySessionId(query: LocationQuery) {
  return typeof query.session === 'string' ? query.session.trim() : ''
}

export function validateHistoryQuery(bot: string, query: LocationQuery, signal: AbortSignal) {
  return resolveTaskHistoryAnchor(query, bot, historySessionId(query), signal)
}
