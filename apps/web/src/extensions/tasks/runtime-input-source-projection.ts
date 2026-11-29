import type { RuntimeCurrentRunView, UIInputSource } from '@/composables/api/useChat.types'
import type { RuntimeProjectionState } from '@/store/chat/runtime-projection'

export type RuntimeSourceScope = Pick<RuntimeProjectionState, 'botId' | 'sessionId'>

function scopedInputSource(source: UIInputSource | undefined, scope?: RuntimeSourceScope): UIInputSource | undefined {
  if (!scope) return undefined
  const unknown: UIInputSource = { kind: 'unknown', bot_id: scope.botId, session_id: scope.sessionId }
  if (!source || source.bot_id !== scope.botId || source.session_id !== scope.sessionId) return unknown
  if (source.kind === 'user') return source.user_id || source.channel_identity_id ? { ...source } : unknown
  if (['schedule', 'bot_delegation', 'task_result', 'native_task'].includes(source.kind) && source.task_id) return { ...source }
  return unknown
}

export function createInputSourceProjection(
  userTurns: { turn_id: string, input_source?: UIInputSource }[],
  turnId: string,
  run: RuntimeCurrentRunView,
  scope?: RuntimeSourceScope,
) {
  // A segment belongs to its exact input turn. A missing/foreign annotation
  // stays unknown; it must never fall back to the first request's actor/task.
  // The run's own turn is the exception: receipt-shaped turns project no user
  // turn at all, so the server names their provenance on the run view from the
  // first frame and that annotation — scoped like any other — is what the
  // segment falls back to instead of rendering an unknown source until
  // history lands.
  return (id: string) => {
    const owner = userTurns.find(turn => turn.turn_id === id)
    if (owner) return scopedInputSource(owner.input_source, scope)
    if (id === turnId) return scopedInputSource(run.input_source, scope)
    return scopedInputSource(undefined, scope)
  }
}
