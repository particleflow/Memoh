import { describe, expect, it, vi } from 'vitest'
import { inspectPrivateChat, resolvePrivateChat } from './useChat.chat-api'

const sdk = vi.hoisted(() => ({ getBotsByBotIdSessionsContact: vi.fn(), postBotsByBotIdSessionsContact: vi.fn() }))
vi.mock('@memohai/sdk', async original => ({ ...await original<typeof import('@memohai/sdk')>(), ...sdk }))

describe('fixed contact endpoint contract', () => {
  it('passes GET selection and cursor and preserves returned session and candidates', async () => {
    const session = { id: 's' }, candidates = [session]
    sdk.getBotsByBotIdSessionsContact.mockResolvedValueOnce({ data: { session, candidates, next_cursor: 'next' } })
    const result = await inspectPrivateChat('bot', 'after', 's')
    expect(sdk.getBotsByBotIdSessionsContact).toHaveBeenCalledWith({ path: { bot_id: 'bot' }, query: { after: 'after', selected_session_id: 's' }, cache: 'no-store', throwOnError: true })
    expect(result.session).toBe(session)
    expect(result.candidates).toBe(candidates)
    expect(result.nextCursor).toBe('next')
    sdk.getBotsByBotIdSessionsContact.mockResolvedValueOnce({ data: { next_cursor: '' } })
    expect(await inspectPrivateChat('bot')).toEqual({ session: undefined, candidates: [], nextCursor: null })
  })
  it('returns the same POST session and rejects missing or foreign identities', async () => {
    const session = { id: 's', bot_id: 'bot' }
    sdk.postBotsByBotIdSessionsContact.mockResolvedValueOnce({ data: session })
    expect(await resolvePrivateChat('bot')).toBe(session)
    expect(sdk.postBotsByBotIdSessionsContact).toHaveBeenCalledWith({ path: { bot_id: 'bot' }, cache: 'no-store', throwOnError: true })
    for (const data of [undefined, { bot_id: 'bot' }, { id: 's', bot_id: 'other' }]) {
      sdk.postBotsByBotIdSessionsContact.mockResolvedValueOnce({ data })
      await expect(resolvePrivateChat('bot')).rejects.toThrow('Private chat identity changed')
    }
  })
  it('propagates each endpoint rejection by identity', async () => {
    const error = new Error('contact request failed')
    sdk.getBotsByBotIdSessionsContact.mockRejectedValueOnce(error)
    sdk.postBotsByBotIdSessionsContact.mockRejectedValueOnce(error)
    await expect(inspectPrivateChat('bot')).rejects.toBe(error)
    await expect(resolvePrivateChat('bot')).rejects.toBe(error)
  })
})
