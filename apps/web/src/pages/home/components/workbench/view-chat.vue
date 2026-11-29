<template>
  <KeepAlive>
    <ChatPane
      v-if="visible && effectiveBotId"
      :key="`chat-pane:${effectiveBotId}:${tabId}`"
      :bot-id="effectiveBotId"
      :tab-id="tabId"
      :session-id="sessionId"
      :contact-view="contactView"
      :task-anchor="taskAnchor"
      :visible="visible"
      :active="focused"
    />
  </KeepAlive>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, watch } from 'vue'
import { storeToRefs } from 'pinia'
import { useChatStore } from '@/store/chat-list'
import ChatPane from '../chat-pane.vue'

const props = defineProps<{
  botId?: string
  tabId: string
  sessionId: string | null
  visible: boolean
  contactView?: boolean
  taskAnchor?: import('@/utils/task-history-link').TaskHistoryAnchor
  focused: boolean
}>()

const chatStore = useChatStore()
const { currentBotId } = storeToRefs(chatStore)
const ownerBotId = (props.botId ?? currentBotId.value ?? '').trim()
const effectiveBotId = computed(() => currentBotId.value === ownerBotId && (!props.botId || props.botId === ownerBotId) ? ownerBotId : '')

watch(
  [effectiveBotId, () => props.sessionId, () => props.visible],
  ([bid, sessionId, isVisible]) => {
    if (!bid) return
    chatStore.bindChatView(
      props.tabId,
      {
        botId: bid,
        sessionId,
        viewId: props.tabId,
      },
      isVisible,
    )
  },
  { immediate: true },
)

watch(
  () => props.focused,
  (isFocused) => {
    if (isFocused && effectiveBotId.value) chatStore.focusChatView(props.tabId)
  },
  { immediate: true },
)

onBeforeUnmount(() => chatStore.unbindChatView(props.tabId, ownerBotId || undefined))
</script>
