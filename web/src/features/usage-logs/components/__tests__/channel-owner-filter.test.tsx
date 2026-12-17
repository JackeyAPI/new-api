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
import { AxiosHeaders } from 'axios'
import { afterEach, expect, it, vi } from 'vitest'

import { UsageLogs } from '@/features/usage-logs'
import { getAllLogs, getLogStats } from '@/features/usage-logs/api'
import { buildApiParams } from '@/features/usage-logs/lib/utils'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { STATUS_QUERY_KEY } from '@/lib/status-query'
import { Route as usageLogsRoute } from '@/routes/_authenticated/usage-logs/$section'
import { useAuthStore } from '@/stores/auth-store'

async function renderLogs(
  initialEntry: string,
  role: number = ROLE.SUPER_ADMIN,
  legacyServer = false
) {
  useAuthStore.getState().auth.setUser({ id: 1, username: 'viewer', role })
  const requests: URL[] = []
  vi.spyOn(api, 'get').mockImplementation(async (path) => {
    const url = new URL(path, 'http://localhost')
    requests.push(url)
    let data: unknown = []
    if (url.pathname === '/api/channel/owners') {
      data = [{ id: 12, username: 'supplier-alpha' }]
    } else if (url.pathname.endsWith('/stat')) {
      data = { quota: 0, rpm: 123, tpm: 456 }
    } else if (url.pathname.startsWith('/api/log')) {
      data = { items: [], total: 300 }
    } else if (url.pathname === '/api/user/self/groups') {
      data = {}
    } else if (url.pathname === '/api/subscription/self') {
      data = { subscriptions: [] }
    }
    const owner = url.searchParams.get('owner_user_id')
    const headers = new AxiosHeaders()
    if (!legacyServer && owner !== null) {
      headers.set('X-Channel-Owner-Id', owner)
    }
    return { data: { success: true, data }, headers }
  })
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
  client.setQueryData(STATUS_QUERY_KEY, {})
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  if (!legacyServer) await screen.findByText('123')
  return { router, requests }
}

const capture = Object.getOwnPropertyDescriptor(
  HTMLElement.prototype,
  'setPointerCapture'
)

afterEach(() => {
  if (capture) {
    Object.defineProperty(HTMLElement.prototype, 'setPointerCapture', capture)
  } else Reflect.deleteProperty(HTMLElement.prototype, 'setPointerCapture')
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
  localStorage.clear()
})

const field = { name: 'Channel supplier' }

it.each(['abc', '1e2', '012', '-2', '9007199254740993'])(
  'does not turn a malformed channel %s into a wider owner search',
  (channel) => {
    const config = { page: 1, pageSize: 10, isAdmin: true, isRoot: true }
    expect(() =>
      buildApiParams({
        ...config,
        searchParams: { channel, owner_user_id: 12 },
      })
    ).toThrow('Invalid parameters')
    expect(() =>
      buildApiParams({
        ...config,
        searchParams: { owner_user_id: 0 },
        columnFilters: [{ id: 'channel', value: channel }],
      })
    ).toThrow('Invalid parameters')
    expect(
      buildApiParams({ ...config, searchParams: { channel } }).channel
    ).toBe(Number(channel) || 0)
  }
)

it('displays a filter error instead of legacy global statistics and rows', async () => {
  await renderLogs(
    '/usage-logs/common?owner_user_id=12',
    ROLE.SUPER_ADMIN,
    true
  )
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Channel supplier filter is unavailable. Refresh and try again.'
  )
  expect(await screen.findByText('Failed to load logs')).toBeInTheDocument()
  expect(screen.queryByText('123')).toBeNull()
  expect(screen.queryByText('No Logs Found')).toBeNull()
})

it.each([null, '123', '00', '0, 0'])(
  'rejects list and stat results with owner acknowledgment %s instead of 0',
  async (header) => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: {} },
      headers: header === null ? {} : { 'x-channel-owner-id': header },
    })
    for (const fetchLogs of [getAllLogs, getLogStats]) {
      await expect(fetchLogs({ owner_user_id: 0 })).rejects.toThrow(
        'Channel supplier filter is unavailable. Refresh and try again.'
      )
    }
  }
)

it('scopes the list and statistics to the chosen supplier and retains it across pages', async () => {
  const user = userEvent.setup()
  const { router, requests } = await renderLogs(
    '/usage-logs/common?group=vip&channel=27&page=3'
  )
  await user.click(screen.getByRole('combobox', field))
  await user.click(
    await screen.findByRole('option', { name: /supplier-alpha/ })
  )
  expect(screen.getByRole('button', { name: 'Export' })).toBeDisabled()
  expect(router.state.location.search).not.toHaveProperty('owner_user_id')
  await user.click(screen.getByRole('button', { name: 'Search' }))
  await waitFor(() =>
    expect(router.state.location.search).toMatchObject({
      owner_user_id: 12,
      page: 1,
    })
  )
  await screen.findByText('123')
  for (const path of ['/api/log', '/api/log/stat']) {
    const request = requests.find(
      (r) => r.pathname === path && r.searchParams.get('owner_user_id') === '12'
    )
    expect(Object.fromEntries(request?.searchParams ?? [])).toMatchObject({
      owner_user_id: '12',
      channel: '27',
      group: 'vip',
    })
  }
  expect(screen.getByRole('button', { name: 'Export' })).toBeEnabled()
  await user.click(screen.getByRole('button', { name: 'Go to next page' }))
  await waitFor(() =>
    expect(router.state.location.search).toMatchObject({
      owner_user_id: 12,
      page: 2,
    })
  )
  await waitFor(() =>
    expect(
      requests.some(
        (r) =>
          r.pathname === '/api/log' &&
          r.searchParams.get('owner_user_id') === '12' &&
          r.searchParams.get('p') === '2'
      )
    ).toBe(true)
  )
})

it('preserves unassigned owner zero on a bookmarked URL and omits it on Reset', async () => {
  const user = userEvent.setup()
  const { router, requests } = await renderLogs(
    '/usage-logs/common?owner_user_id=0'
  )
  const input = screen.getByRole('combobox', field)
  await waitFor(() => expect(input).toHaveValue('Platform / unassigned'))
  const paths = ['/api/log', '/api/log/stat']
  for (const path of paths) {
    expect(
      requests
        .find((r) => r.pathname === path)
        ?.searchParams.get('owner_user_id')
    ).toBe('0')
  }
  await user.click(screen.getByRole('button', { name: 'Reset' }))
  await waitFor(() =>
    expect(router.state.location.search).not.toHaveProperty('owner_user_id')
  )
  for (const path of paths) {
    await waitFor(() =>
      expect(
        requests.some(
          (r) => r.pathname === path && !r.searchParams.has('owner_user_id')
        )
      ).toBe(true)
    )
  }
})

it('masks the supplier username without losing the active filter', async () => {
  const { router } = await renderLogs('/usage-logs/common?owner_user_id=12')
  const input = screen.getByRole('combobox', field)
  await waitFor(() => expect(input).toHaveValue('#12 · supplier-alpha'))
  await userEvent.click(screen.getByRole('button', { name: 'Hide' }))
  await waitFor(() => expect(input).toHaveValue('#12'))
  expect(router.state.location.search).toMatchObject({ owner_user_id: 12 })
})

it('drops the owner scope when a Root switches to Only Mine', async () => {
  const { router, requests } = await renderLogs(
    '/usage-logs/common?owner_user_id=12'
  )
  await userEvent.click(screen.getByRole('tab', { name: 'Only Mine' }))
  await waitFor(() =>
    expect(router.state.location.search).not.toHaveProperty('owner_user_id')
  )
  expect(screen.queryByRole('combobox', field)).toBeNull()
  for (const path of ['/api/log/self', '/api/log/self/stat']) {
    await waitFor(() =>
      expect(
        requests
          .find((r) => r.pathname === path)
          ?.searchParams.has('owner_user_id')
      ).toBe(false)
    )
  }
})

it.each([ROLE.ADMIN, ROLE.USER])(
  'hides the supplier field and does not fetch the directory for role %d',
  async (role) => {
    const { requests } = await renderLogs('/usage-logs/common', role)
    expect(screen.queryByRole('combobox', field)).toBeNull()
    expect(requests.some((r) => r.pathname === '/api/channel/owners')).toBe(
      false
    )
    expect(requests.some((r) => r.searchParams.has('owner_user_id'))).toBe(
      false
    )
  }
)

it('rejects a borrowed Root owner link before showing the admin list', async () => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'admin', role: ROLE.ADMIN })
  const root = createRootRoute()
  const authenticated = createRoute({
    getParentRoute: () => root,
    id: '_authenticated',
  })
  const route = createRoute({
    getParentRoute: () => authenticated,
    path: '/usage-logs/$section',
    validateSearch: usageLogsRoute.options.validateSearch,
    beforeLoad: usageLogsRoute.options.beforeLoad as (ctx: {
      params: { section: string }
      search: { owner_user_id?: number }
    }) => void,
    component: () => <div>Unfiltered logs</div>,
  })
  const forbidden = createRoute({
    getParentRoute: () => root,
    path: '/403',
    component: () => <div>Access denied</div>,
  })
  const router = createRouter({
    routeTree: root.addChildren([
      authenticated.addChildren([route]),
      forbidden,
    ]),
    history: createMemoryHistory({
      initialEntries: ['/usage-logs/common?owner_user_id=0'],
    }),
  })
  render(<RouterProvider router={router} />)
  expect(await screen.findByText('Access denied')).toBeInTheDocument()
  expect(screen.queryByText('Unfiltered logs')).toBeNull()
})

it('counts a mobile selection of platform channels as one active filter', async () => {
  Object.defineProperty(HTMLElement.prototype, 'setPointerCapture', {
    configurable: true,
    value: vi.fn(),
  })
  const original = window.matchMedia
  vi.spyOn(window, 'matchMedia').mockImplementation((query) => ({
    ...original(query),
    matches: query === '(max-width: 640px)',
  }))
  const user = userEvent.setup()
  const { router } = await renderLogs('/usage-logs/common')
  const trigger = screen.getByRole('button', { name: 'Filter' })
  await user.click(trigger)
  const dialog = await screen.findByRole('dialog', { name: 'Filter' })
  await user.click(within(dialog).getByRole('combobox', field))
  await user.click(
    await screen.findByRole('option', { name: 'Platform / unassigned' })
  )
  await user.click(within(dialog).getByRole('button', { name: 'Search' }))
  await waitFor(() =>
    expect(router.state.location.search).toMatchObject({
      owner_user_id: 0,
      page: 1,
    })
  )
  expect(screen.getByRole('button', { name: 'Filter' })).toHaveTextContent('1')
})

it('requires a search before exporting edited filters and allows undoing the draft', async () => {
  const user = userEvent.setup()
  await renderLogs('/usage-logs/common?owner_user_id=0&model=astra')
  const model = await screen.findByPlaceholderText('Model Name')
  const trigger = () => screen.getByRole('button', { name: 'Export' })
  expect(trigger()).toBeEnabled()
  await user.type(model, '-draft')
  expect(trigger()).toBeDisabled()
  await user.clear(model)
  await user.type(model, 'astra')
  expect(trigger()).toBeEnabled()
  await user.clear(model)
  expect(trigger()).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Search' }))
  await waitFor(() => expect(trigger()).toBeEnabled())
})
