import { getBotsByBotIdSessionsContact, postBotsByBotIdSessionsContact } from '@memohai/sdk'
import type { SessionSummary } from '@/composables/api/useChat.types'

export async function resolvePrivateChat(botId: string): Promise<SessionSummary> {
  const { data } = await postBotsByBotIdSessionsContact({ path: { bot_id: botId }, cache: 'no-store', throwOnError: true })
  if (!data?.id || data.bot_id !== botId) throw new Error('Private chat identity changed')
  return data as SessionSummary
}

export interface PrivateChatEntry {
  session?: SessionSummary
  candidates: SessionSummary[]
  nextCursor: string | null
}

export async function inspectPrivateChat(botId: string, after?: string, selectedSessionId?: string): Promise<PrivateChatEntry> {
  const { data } = await getBotsByBotIdSessionsContact({ path: { bot_id: botId }, query: { after, selected_session_id: selectedSessionId }, cache: 'no-store', throwOnError: true })
  return { session: data.session as SessionSummary | undefined, candidates: (data.candidates ?? []) as SessionSummary[], nextCursor: data.next_cursor || null }
}
