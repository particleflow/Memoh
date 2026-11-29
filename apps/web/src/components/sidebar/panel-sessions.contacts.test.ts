// @vitest-environment jsdom
import { createApp, h, nextTick, reactive } from 'vue'
import { createI18n } from 'vue-i18n'
import { afterEach, expect, it, vi } from 'vitest'
import en from '@/i18n/locales/en.json'
import PanelSessions from './panel-sessions.vue'

const actions = vi.hoisted(() => ({ selectBot: vi.fn(), push: vi.fn(), closeMobileNav: vi.fn(), error: vi.fn() }))
const chat = reactive({ currentBotId: 'a', bots: [{ id: 'a', name: 'alpha', display_name: 'Alpha', status: 'ready' }], contactBusy: false, loadingChats: false, selectBot: actions.selectBot })
vi.mock('@/store/chat-list', () => ({ useChatStore: () => chat }))
vi.mock('pinia', async original => ({ ...await original<object>(), storeToRefs: (await import('vue')).toRefs }))
vi.mock('@/store/workspace-tabs', () => ({ useWorkspaceTabsStore: () => actions }))
vi.mock('vue-router', () => ({ useRouter: () => actions }))
vi.mock('@/composables/api/useBotAgents', () => ({ useBotAgentsQuery: () => ({ data: { value: null } }) }))
vi.mock('@felinic/ui', () => ({ Button: { template: '<button><slot /></button>' }, ScrollArea: { template: '<div><slot /></div>' }, toast: { error: actions.error } }))
vi.mock('./folders-section.vue', () => ({ default: { template: '<div />' } }))
vi.mock('./needs-you-inbox.vue', () => ({ default: { template: '<div />' } }))
vi.mock('./recents.vue', () => ({ default: { template: '<div data-history />' } }))
vi.mock('./panel-header.vue', () => ({ default: { template: '<div />' } }))

const root = document.createElement('div')
let app: ReturnType<typeof createApp>
function mount() {
  app = createApp({ render: () => h(PanelSessions) })
  app.use(createI18n({ legacy: false, locale: 'en', messages: { en } }))
  app.mount(root)
}
function button(text: string) {
  return [...root.querySelectorAll('button')].find(el => el.textContent?.trim() === text)!
}
afterEach(() => { app.unmount(); vi.clearAllMocks() })

it('opens the selected contact and keeps history navigation in the panel', async () => {
  mount()
  button('Alpha').click()
  await vi.waitFor(() => expect(actions.closeMobileNav).toHaveBeenCalledOnce())
  expect(actions.selectBot).toHaveBeenCalledWith('a')
  expect(actions.push).toHaveBeenCalledWith({ name: 'bot', params: { botName: 'alpha' } })
  button(en.chat.contact.history).click()
  await nextTick()
  expect(button('Alpha')).toBeUndefined()
  expect(root.querySelector('[data-history]')?.closest('[style*="display: none"]')).toBeNull()
  button(en.chat.contact.contacts).click()
  await nextTick()
  expect(button('Alpha')).toBeDefined()
})

it('refreshes the active and disabled states and reports a failed selection before navigation', async () => {
  mount()
  const contact = button('Alpha')
  expect(contact.classList.contains('bg-sidebar-accent')).toBe(true)
  chat.currentBotId = 'b'
  chat.bots[0]!.status = 'error'
  await nextTick()
  expect(contact.classList.contains('bg-sidebar-accent')).toBe(false)
  expect(contact.disabled).toBe(true)
  chat.bots[0]!.status = 'ready'
  for (const flag of ['contactBusy', 'loadingChats'] as const) {
    chat[flag] = true
    await nextTick()
    expect(contact.disabled).toBe(true)
    chat[flag] = false
  }
  await nextTick()
  expect(contact.disabled).toBe(false)
  actions.selectBot.mockRejectedValueOnce(new Error('selection failed'))
  contact.click()
  await vi.waitFor(() => expect(actions.error).toHaveBeenCalledOnce())
  expect(actions.push).not.toHaveBeenCalled()
  expect(actions.closeMobileNav).not.toHaveBeenCalled()
  chat.currentBotId = 'a'
})
