<template>
  <ContextMenu>
    <ContextMenuTrigger
      as-child
    >
      <div
        data-slot="sidebar-session-row"
        role="button"
        tabindex="0"
        class="group relative flex items-center min-h-[2.125rem] w-full rounded-[9px] px-[11px] text-left cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        :data-ui-selected="isActive ? '' : undefined"
        :data-streaming="streaming || unread.isUnread(session.id) || undefined"
        :data-unread="unread.isUnread(session.id) || undefined"
        :title="hoverTitle"
        @pointerdown="onRowPointerDown"
        @click="activate($event)"
        @auxclick.middle.prevent="onMiddleClick"
        @keydown.enter.exact.prevent="activate()"
        @keydown.space.prevent="activate()"
      >
        <!-- Native session rows stay text-only. Agent rows carry the agent icon
             and schedule runs a yellow clock, because the unified Recents list
             mixes model chats, external-agent chats, and schedule runs. -->
        <span
          v-if="isAgentSession"
          class="mr-2 flex size-4 shrink-0 items-center justify-center text-muted-foreground"
          role="img"
          :aria-label="agentLabel"
        >
          <component
            :is="externalAgentIcon(agentProvider, true)"
            class="size-4"
            aria-hidden="true"
          />
        </span>
        <span
          v-else-if="isScheduleSession"
          class="mr-2 flex size-4 shrink-0 items-center justify-center"
          role="img"
          :aria-label="t('chat.activityBar.schedule')"
        >
          <!-- Status icons stay state-constant on the accent ramp. -->
          <Clock
            class="size-4 text-[color:var(--accent-yellow)]"
            aria-hidden="true"
          />
        </span>

        <!-- Title runs are split CJK vs Latin so the title renders with the SAME
             per-script treatment as the chat body (.sidebar-cjk / .sidebar-latin reuse
             the --chat-*-body weight + Latin size/tracking). The only thing dropped vs
             the body is streaming — a title is a static one-line label. -->
        <div class="relative min-w-0 flex-1">
          <MarqueeText
            :overlay="actionsEl"
            class="mr-1.5 min-w-0 text-control text-foreground dark:text-[color:oklch(0.92_0_0)]"
          >
            <span
              v-for="(run, i) in titleRuns"
              :key="i"
              :class="run.script === 'cjk' ? 'sidebar-cjk' : 'sidebar-latin'"
            >{{ run.text }}</span>
          </MarqueeText>

          <div
            v-if="streaming || unread.isUnread(session.id)"
            ref="actionsEl"
            data-slot="sidebar-session-overlay"
            class="absolute right-0 top-1/2 flex h-6 w-6 -translate-y-1/2 items-center justify-end"
          >
            <div
              v-if="streaming"
              data-slot="sidebar-session-spinner"
              class="flex h-6 w-6 items-center justify-center transition-opacity duration-150"
            >
              <LoaderCircle
                class="size-3 animate-spin text-muted-foreground"
                :aria-label="t('chat.sessionStreaming')"
              />
            </div>
            <div
              v-else-if="unread.isUnread(session.id)"
              data-slot="sidebar-session-spinner"
              class="flex h-6 w-6 items-center justify-center transition-opacity duration-150"
              role="img"
              :aria-label="t(`notifications.kind.${unread.kindOf(session.id)}`)"
            >
              <AttentionDot
                :kind="unread.kindOf(session.id) ?? 'reply'"
                :session-id="session.id"
                :attention-at="unread.entries[session.id]?.attentionAt"
              />
            </div>
          </div>
        </div>
      </div>
    </ContextMenuTrigger>
    <ContextMenuContent>
      <ContextMenuItem
        :disabled="isActive"
        @select="$emit('openNewTab', session)"
      >
        <OpenInTabIcon />
        {{ t('common.open') }}
      </ContextMenuItem>
    </ContextMenuContent>
  </ContextMenu>
</template>

<script setup lang="ts">
import { externalAgentDisplayName, externalAgentIcon } from '@/utils/external-agent'
import { computed, inject, ref } from 'vue'
import { Clock, LoaderCircle } from 'lucide-vue-next'
import { useI18n } from 'vue-i18n'
import { OpenInTabIcon } from '@memohai/icon/ui'
import type { SessionSummary } from '@/composables/api/useChat'
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuTrigger,
} from '@felinic/ui'
import { sessionAgentProvider } from '@/utils/bot-agent'
import { splitScriptRuns } from '@/utils/script-runs'
import { isAgentRuntimeType, normalizedRuntimeType, normalizedSessionMode, routeConversationLabel } from '@/store/chat-list.utils'
import { useUnreadStore } from '@/store/unread'
import { useWorkspaceTabsStore } from '@/store/workspace-tabs'
import AttentionDot from './attention-dot.vue'
import { SessionBotAgentsKey } from './session-bot-agents'
import MarqueeText from './marquee-text.vue'

const props = defineProps<{
  session: SessionSummary
  isActive: boolean
  streaming?: boolean
}>()

const emit = defineEmits<{
  select: [session: SessionSummary]
  openNewTab: [session: SessionSummary]
}>()

const unread = useUnreadStore()
const { t } = useI18n()

function activate(event?: MouseEvent) {
  if (event && (event.metaKey || event.ctrlKey)) {
    emit('openNewTab', props.session)
    return
  }
  emit('select', props.session)
}

function onMiddleClick() {
  emit('openNewTab', props.session)
}

function onRowPointerDown(event: PointerEvent) {
  if (event.button !== 0) return
  if ((event.target as HTMLElement | null)?.closest('[data-slot="sidebar-session-overlay"]')) return
  const rawTitle = (props.session.title ?? '').trim()
  const chipTitle = rawTitle || displayLabel.value || t('chat.untitledSession')
  useWorkspaceTabsStore().startExternalDrag(
    event,
    { kind: 'session', sessionId: props.session.id, title: rawTitle },
    chipTitle,
  )
}

const actionsEl = ref<HTMLElement>()

function routeMeta(): Record<string, unknown> {
  return props.session.route_metadata ?? {}
}

// Group title for group sessions, peer name for DMs — the default visible
// label for untitled channel sessions, and the IM handle for the hover
// tooltip. Empty title is expected: only the chat turn path generates titles
// server-side; discuss (group) sessions never get one (issue #1043).
const displayLabel = computed(() => routeConversationLabel(props.session))

const titleRuns = computed(() =>
  splitScriptRuns((props.session.title ?? '').trim() || displayLabel.value || t('chat.untitledSession')),
)

const WEB_CHANNELS = new Set(['local', ''])

const isIMSession = computed(() => {
  const ct = (props.session.channel_type ?? '').trim().toLowerCase()
  return ct !== '' && !WEB_CHANNELS.has(ct)
})

const botAgents = inject(SessionBotAgentsKey)
const agentProvider = computed(() => sessionAgentProvider(
  normalizedRuntimeType(props.session),
  props.session,
  botAgents?.value,
))
const isAgentSession = computed(() => isAgentRuntimeType(normalizedRuntimeType(props.session)))
const isScheduleSession = computed(() => normalizedSessionMode(props.session) === 'schedule')
const agentLabel = computed(() => externalAgentDisplayName(agentProvider.value, t('chat.sessionTypeACPAgent')))

// The old two-line subLabel is folded into the native tooltip: channel handle
// for IM sessions, agent name for ACP sessions.
const hoverTitle = computed(() => {
  const title = (props.session.title ?? '').trim() || displayLabel.value || t('chat.untitledSession')
  if (isAgentSession.value) {
    return `${title} — ${agentLabel.value}`
  }
  if (!isIMSession.value) return title
  const meta = routeMeta()
  const handle = (meta.conversation_handle as string ?? '').trim()
    || (meta.sender_username as string ?? '').trim()
    || displayLabel.value
  return handle ? `${title} — @${handle.replace(/^@/, '')}` : title
})
</script>

<style scoped>
[data-unread] :is(.sidebar-cjk, .sidebar-latin) {
  font-weight: 600;
}
</style>
