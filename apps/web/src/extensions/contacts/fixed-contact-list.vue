<template>
  <ScrollArea
    class="sidebar-scroll min-h-0 flex-1"
    :scroll-hide-delay="300"
  >
    <div class="px-2">
      <SidebarNavButton
        v-for="bot in bots"
        :key="bot.id"
        :active="bot.id === currentBotId"
        :disabled="bot.status === 'error' || chatStore.contactBusy || chatStore.loadingChats"
        @click="openBot(bot.id || '', bot.name)"
      >
        <Bot
          :stroke-width="1.75"
          class="size-[18px]"
        />
        <span class="truncate">{{ bot.display_name || bot.name }}</span>
      </SidebarNavButton>
    </div>
  </ScrollArea>
</template>

<script setup lang="ts">
import { ScrollArea } from '@felinic/ui'
import { Bot } from 'lucide-vue-next'
import { storeToRefs } from 'pinia'
import SidebarNavButton from '@/components/sidebar/nav-button.vue'
import { useChatStore } from '@/store/chat-list'

defineProps<{
  currentBotId: string | null
  openBot: (id: string, name?: string) => Promise<void>
}>()

const chatStore = useChatStore()
const { bots } = storeToRefs(chatStore)
</script>
