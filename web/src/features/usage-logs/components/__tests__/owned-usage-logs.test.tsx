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
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { UsageLogs } from '@/features/usage-logs'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route as usageLogsRoute } from '@/routes/_authenticated/usage-logs/$section'
import { useAuthStore } from '@/stores/auth-store'

const channels = [
  { id: 27, name: 'Partner Relay' },
  { id: 29, name: 'Partner Backup' },
]
const log = {
  created_at: 1762161400,
  model_name: 'partner-test-model',
  prompt_tokens: 124,
  completion_tokens: 89,
  is_stream: true,
  use_time: 3,
  frt: 310,
  reasoning_tokens: 7,
  request_id: 'platform-trace-123',
  cache_read_tokens: 0,
  cache_creation_tokens: null,
  upstream_request_id: 'upstream-123',
  quota: 'unused-retail-cost',
  username: 'unused-private-account',
}

function page(items: unknown[], total = items.length) {
  return {
    data: { success: true, data: { items, total, page: 1, page_size: 20 } },
  }
}

function renderLogs(initialEntry: string) {
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const route = createRoute({
    getParentRoute: () => auth,
    path: '/usage-logs/$section',
    component: UsageLogs,
    validateSearch: usageLogsRoute.options.validateSearch,
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([route])]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return router
}

beforeEach(() => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 8, username: 'partner', role: ROLE.CHANNEL_ADMIN })
})
afterEach(() => {
  cleanup()
  useAuthStore.getState().auth.reset()
  localStorage.clear()
  vi.restoreAllMocks()
})

test('normal logs route uses supplier data, exact filters and monthly statements', async () => {
  const user = userEvent.setup()
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/owned-channel/') return page(channels)
    if (url === '/api/owned-channel/29/consumption') return page([log])
    if (url === '/api/owned-channel/27/consumption') return page([])
    if (url === '/api/owned-channel/29/statement') {
      return {
        data: { success: true, data: { items: [], next: 0, until: 42 } },
      }
    }
    throw new Error(`Unexpected API request: ${url}`)
  })
  const router = renderLogs('/usage-logs/common?channel=29')
  await screen.findByText('upstream-123')
  const channel = screen.getByRole('combobox', { name: 'Channel' })
  expect(channel).toHaveValue('29')
  expect(screen.queryByText('unused-retail-cost')).toBeNull()
  expect(screen.queryByText('unused-private-account')).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Date Range' }))
  await user.click(screen.getByRole('button', { name: 'Today' }))
  const today = new Date()
  today.setHours(0, 0, 0, 0)
  const requestField = screen.getByRole('textbox', {
    name: 'Upstream Request ID',
  })
  await user.type(requestField, 'EXACT_%')
  await user.type(
    screen.getByRole('textbox', { name: 'Model Name' }),
    'partner-test-model'
  )
  await user.click(screen.getByRole('button', { name: 'Search' }))
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith(
      '/api/owned-channel/29/consumption',
      expect.objectContaining({
        params: expect.objectContaining({
          p: 1,
          start_timestamp: today.getTime() / 1000,
          end_timestamp: expect.any(Number),
          model_name: 'partner-test-model',
          upstream_request_id: 'EXACT_%',
        }),
      })
    )
  )
  await user.click(
    screen.getByRole('button', { name: 'Monthly usage statement' })
  )
  const statement = await screen.findByRole('dialog', {
    name: 'Monthly usage statement',
  })
  expect(
    within(statement).getByRole('button', { name: 'Download CSV' })
  ).toBeDisabled()
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith(
      '/api/owned-channel/29/statement',
      expect.anything()
    )
  )
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(
      screen.queryByRole('dialog', { name: 'Monthly usage statement' })
    ).toBeNull()
  )
  await user.selectOptions(
    screen.getByRole('combobox', { name: 'Channel' }),
    '27'
  )
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith(
      '/api/owned-channel/27/consumption',
      expect.objectContaining({
        params: expect.objectContaining({
          p: 1,
          model_name: undefined,
          upstream_request_id: undefined,
        }),
      })
    )
  )
  expect(router.state.location.searchStr).toBe('?channel=27')
  expect(screen.queryByText('upstream-123')).toBeNull()
  expect(
    get.mock.calls.every(([url]) => url.startsWith('/api/owned-channel/'))
  ).toBe(true)
})

test('an unowned deep link never issues a consumption request', async () => {
  const get = vi.spyOn(api, 'get').mockResolvedValue(page(channels))
  renderLogs('/usage-logs/common?channel=123')
  await screen.findByText('Channel does not exist')
  expect(screen.getByRole('combobox', { name: 'Channel' })).toHaveValue('')
  expect(
    screen.getByRole('button', { name: 'Monthly usage statement' })
  ).toBeDisabled()
  expect(get.mock.calls.map(([url]) => url)).toEqual(['/api/owned-channel/'])
})

test('another signed-in owner does not see the previous owner cached options or records', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/owned-channel/') {
      return page(
        useAuthStore.getState().auth.user?.id === 8
          ? channels
          : [{ id: 30, name: 'Next owner only' }]
      )
    }
    return page(url === '/api/owned-channel/27/consumption' ? [log] : [])
  })
  renderLogs('/usage-logs/common')
  await screen.findByText('upstream-123')
  useAuthStore
    .getState()
    .auth.setUser({ id: 19, username: 'second', role: ROLE.CHANNEL_ADMIN })
  await screen.findByRole('option', { name: 'Next owner only' })
  expect(screen.queryByRole('option', { name: 'Partner Relay' })).toBeNull()
  expect(screen.queryByText('upstream-123')).toBeNull()
})

test('the supplier detail dialog renders only diagnostic fields and copies both trace IDs', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/owned-channel/') return page(channels)
    if (url === '/api/owned-channel/29/consumption') {
      return page([
        {
          ...log,
          content: 'unused-customer-prompt',
          other: '{"private":"unused-raw-log"}',
          ip: 'unused-customer-address',
          token_name: 'unused-token-name',
        },
      ])
    }
    throw new Error(`Unexpected API request: ${url}`)
  })
  renderLogs('/usage-logs/common?channel=29')
  await user.click(await screen.findByRole('button', { name: 'Details' }))
  const details = within(
    await screen.findByRole('dialog', { name: 'Request details' })
  )
  expect(details.getByText('platform-trace-123')).toBeVisible()
  expect(details.getByText('upstream-123')).toBeVisible()
  expect(details.getByText('First token latency')).toBeVisible()
  expect(details.getByText('Reasoning Tokens')).toBeVisible()
  expect(details.queryByText(/unused/)).not.toBeInTheDocument()
  await user.click(details.getByRole('button', { name: /^Copy Request ID$/ }))
  expect(await navigator.clipboard.readText()).toBe('platform-trace-123')
  await user.click(
    details.getByRole('button', { name: 'Copy Upstream Request ID' })
  )
  expect(await navigator.clipboard.readText()).toBe('upstream-123')
})
