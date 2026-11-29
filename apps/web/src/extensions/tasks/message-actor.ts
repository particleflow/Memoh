import type { ChatMessage } from '@/store/chat-list'
import type { useUserStore } from '@/store/user'

export function messageSourceLabel(
  props: { message: ChatMessage, botId?: string, botName?: string },
  userStore: Pick<ReturnType<typeof useUserStore>, 'userInfo'>,
  t: (key: string) => string,
) {
  if (props.message.role === 'system') return ''
  const source = props.message.inputSource
  if (!source) return ''
  const known = new Set(['user', 'schedule', 'bot_delegation', 'task_result', 'native_task'])
  const kind = known.has(source.kind) ? source.kind : 'unknown'
  const ownIdentity = source.user_id && source.user_id === userStore.userInfo.id
  const actor = kind === 'user'
    ? (props.message.role === 'user' ? props.message.senderDisplayName : '')
      || (ownIdentity ? userStore.userInfo.displayName || userStore.userInfo.username : '')
      || source.user_id || source.channel_identity_id
    : source.task_id
  const bot = props.botId === source.bot_id ? props.botName || source.bot_id : source.bot_id
  return [bot, t(`chat.inputSources.${kind}`), source.channel, actor].filter(Boolean).join(' · ')
}
