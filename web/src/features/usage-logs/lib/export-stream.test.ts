/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import * as auth from '@/lib/api'
import { useAuthStore, type AuthBundle } from '@/stores/auth-store'

import { exportLogs } from '../api'

const bundle: AuthBundle = {
  access_token: 'fresh',
  token_type: 'Bearer',
  access_expires_at: Math.floor(Date.now() / 1000) + 3600,
  user: { id: 1, username: 'alice', role: 1 },
  session: {
    sid: 's1',
    current: true,
    login_method: 'password',
    ip: '',
    user_agent: '',
    created_at: 1,
    last_active_at: 1,
    expires_at: 10,
  },
}
beforeEach(() => {
  useAuthStore.getState().auth.setBundle(bundle)
})
afterEach(() => {
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
})
it('refreshes once for a 401 on the same session before reading the first row', async () => {
  const refresh = vi
    .spyOn(auth, 'refreshAuthentication')
    .mockResolvedValue({ kind: 'authenticated', bundle })
  const request = vi
    .spyOn(globalThis, 'fetch')
    .mockResolvedValueOnce(new Response('reject', { status: 401 }))
    .mockResolvedValueOnce(
      new Response('{"id":1}\n{"success":true,"data":{"count":1}}')
    )
  const onLog = vi.fn()
  await expect(
    exportLogs({}, false, { onLog, signal: new AbortController().signal })
  ).resolves.toBe(1)
  expect(request).toHaveBeenCalledTimes(2)
  expect(refresh).toHaveBeenCalledOnce()
  expect(onLog).toHaveBeenCalledOnce()
})
it('prevents a replay across accounts', async () => {
  vi.spyOn(auth, 'refreshAuthentication').mockImplementation(async () => {
    const replacement = { ...bundle, session: { ...bundle.session, sid: 's2' } }
    useAuthStore.getState().auth.setBundle(replacement)
    return { kind: 'authenticated', bundle: replacement }
  })
  const request = vi
    .spyOn(globalThis, 'fetch')
    .mockResolvedValueOnce(new Response('', { status: 401 }))
  await expect(
    exportLogs({}, false, {
      onLog: vi.fn(),
      signal: new AbortController().signal,
    })
  ).rejects.toBeDefined()
  expect(request).toHaveBeenCalledOnce()
})
it.each(['invalid\n', '{"success":true,"data":{"count":0}}\n{"id":1}\n'])(
  'releases a broken stream %s',
  async (line) => {
    const cancel = vi.fn()
    const stream = new ReadableStream({
      start(controller) {
        controller.enqueue(new TextEncoder().encode(line))
      },
      cancel,
    })
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(stream))
    await expect(
      exportLogs({}, false, {
        onLog: vi.fn(),
        signal: new AbortController().signal,
      })
    ).rejects.toBeDefined()
    expect(stream.locked).toBe(false)
    expect(cancel).toHaveBeenCalledOnce()
  }
)
