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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, renderHook } from '@testing-library/react'
import type { PropsWithChildren } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

import { STATUS_QUERY_KEY } from '@/lib/status-query'

import { useChatPresets } from '../use-chat-presets'

afterEach(() => {
  cleanup()
  vi.unstubAllEnvs()
})

it.each([
  { setting: 'true', ids: ['1'] },
  { setting: 'false', ids: ['0', '1'] },
])(
  'honors the external chat setting $setting while preserving native-client links',
  ({ setting, ids }) => {
    vi.stubEnv('VITE_DISABLE_EXTERNAL_CHAT', setting)
    const client = new QueryClient({
      defaultOptions: { queries: { enabled: false } },
    })
    client.setQueryData(STATUS_QUERY_KEY, {
      server_address: 'https://portal.example.com',
      api_info: [{ url: 'https://api.example.com/v1' }],
      chats: [
        { Browser: 'https://chat.example.com/?key={key}' },
        { Desktop: 'myclient://import?url={address}' },
      ],
    })
    const { result, unmount } = renderHook(useChatPresets, {
      wrapper: ({ children }: PropsWithChildren) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    })
    expect(result.current.chatPresets.map((preset) => preset.id)).toEqual(ids)
    expect(result.current.serverAddress).toBe('https://api.example.com')
    unmount()
    client.clear()
  }
)
