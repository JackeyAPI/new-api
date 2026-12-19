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
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import type { Channel } from '../../types'
import { ChannelsProvider } from '../channels-provider'
import { ChannelsTable } from '../channels-table'

const i18n = createInstance()
await i18n.init({
  lng: 'en',
  resources: { en: { translation: {} } },
  initAsync: false,
})
const clients: QueryClient[] = []

function channel(name: string): Channel {
  return {
    id: 3,
    type: 1,
    key: '',
    status: 1,
    name,
    created_time: 0,
    test_time: 0,
    response_time: 0,
    other: '',
    balance: 0,
    balance_updated_time: 0,
    models: 'gpt-4o',
    group: 'vip',
    used_quota: 0,
    other_info: '',
    remark: '',
    max_input_tokens: 0,
    channel_info: {
      is_multi_key: false,
      multi_key_size: 0,
      multi_key_polling_index: 0,
      multi_key_mode: 'random',
    },
    settings: '{}',
  }
}

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  localStorage.clear()
})

afterEach(() => {
  cleanup()
  localStorage.clear()
  clients.splice(0).forEach((client) => client.clear())
  vi.restoreAllMocks()
})

async function renderChannelsPage(searchGate: () => Promise<void>) {
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/channel/search') {
      return {
        data: {
          success: true,
          data: { items: [channel('by model')], total: 1 },
        },
      }
    }
    return { data: { success: true, data: ['vip'] } }
  })
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/channel/search') {
      await searchGate()
      return {
        data: {
          success: true,
          data: { items: [channel('prod')], total: 300, type_counts: {} },
        },
      }
    }
    throw new Error('Unexpected POST')
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const channelsRoute = createRoute({
    getParentRoute: () => auth,
    path: 'channels/',
    component: () => (
      <ChannelsProvider>
        <ChannelsTable />
      </ChannelsProvider>
    ),
  })
  const initialEntry =
    '/channels/?filter=prod&page=2&group=%5B%22vip%22%5D&status=%5B%22enabled%22%5D&model=gpt-4o'
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([channelsRoute])]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  })
  await router.load()
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </I18nextProvider>
  )
  expect((await screen.findAllByText('prod')).length).toBeGreaterThan(0)
  return { post, get, router, client }
}

it('refetches the channel list with the current filters and marks Refresh busy while it runs', async () => {
  let gate = Promise.resolve()
  const { post, router } = await renderChannelsPage(() => gate)
  const searchCalls = () =>
    post.mock.calls.filter(([url]) => url === '/api/channel/search')
  const refresh = screen.getByRole('button', { name: 'Refresh' })
  expect(searchCalls()).toHaveLength(1)
  expect(router.state.location.href).not.toContain('filter=')
  expect(searchCalls()[0][1]).toEqual({ keyword: 'prod' })
  expect(searchCalls()[0][2]?.params).toMatchObject({ p: 2, group: 'vip' })
  expect(searchCalls()[0][2]?.params).not.toHaveProperty('keyword')
  expect(refresh).toHaveAttribute('aria-busy', 'false')

  let release!: () => void
  gate = new Promise((resolve) => {
    release = resolve
  })
  refresh.focus()
  await userEvent.setup().keyboard('{Enter}')

  await waitFor(() => expect(searchCalls()).toHaveLength(2))
  expect(searchCalls()[1]).toEqual(searchCalls()[0])
  expect(refresh).toHaveAttribute('aria-busy', 'true')
  release()
  await waitFor(() => expect(refresh).toHaveAttribute('aria-busy', 'false'))
})

it('keeps keywords out of URLs and query keys, resets pagination and clears to model search', async () => {
  const { post, get, router, client } = await renderChannelsPage(() =>
    Promise.resolve()
  )
  const user = userEvent.setup()
  const input = screen.getByDisplayValue('prod')
  const keyword = 'sk-test-full-key'
  await user.clear(input)
  await user.type(input, keyword)
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/search',
      { keyword },
      expect.objectContaining({
        params: expect.objectContaining({ p: 1, model: 'gpt-4o' }),
      })
    )
  )
  expect(router.state.location.href).not.toContain(keyword)
  expect(
    JSON.stringify(
      client
        .getQueryCache()
        .getAll()
        .map((q) => q.queryKey)
    )
  ).not.toContain(keyword)
  expect(JSON.stringify(get.mock.calls)).not.toContain(keyword)
  expect(JSON.stringify(post.mock.calls.map((call) => call[2]))).not.toContain(
    keyword
  )
  await user.clear(input)
  await screen.findByText('by model')
  expect(get).toHaveBeenCalledWith('/api/channel/search', {
    params: expect.objectContaining({ p: 1, model: 'gpt-4o' }),
  })
})

it('does not fall back to GET or show unfiltered rows if a legacy node lacks POST search', async () => {
  const { post, get } = await renderChannelsPage(() => Promise.resolve())
  post.mockResolvedValue({ data: '<html>old version</html>' })
  await userEvent.setup().type(screen.getByDisplayValue('prod'), '2')
  await screen.findByText('Failed to fetch channels. Please try again later')
  expect(screen.queryByText('prod')).toBeNull()
  expect(get.mock.calls.some(([url]) => url.startsWith('/api/channel'))).toBe(
    false
  )
})
