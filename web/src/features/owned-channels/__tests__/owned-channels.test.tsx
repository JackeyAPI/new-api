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
  RouterContextProvider,
} from '@tanstack/react-router'
import {
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { MobileDrawer } from '@/components/layout/components/mobile-drawer'
import { ProfileDropdown } from '@/components/profile-dropdown'
import { useSidebarData } from '@/hooks/use-sidebar-data'
import { useSidebarView } from '@/hooks/use-sidebar-view'
import { useTopNavLinks } from '@/hooks/use-top-nav-links'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { OwnedChannels } from '..'

const channel = {
  id: 27,
  name: 'Partner Relay',
  type: 1,
  status: 1,
  base_url: 'https://upstream.example',
  platform_blocked: false,
  models: 'example-model',
  remark: '',
}

function page(items: unknown[], total = items.length) {
  return {
    data: {
      success: true,
      data: { items, page: 1, page_size: 20, total },
    },
  }
}

function renderChannels() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const rootRoute = createRootRoute()
  const routeTree = rootRoute.addChildren([
    createRoute({ getParentRoute: () => rootRoute, path: '/channels' }),
    createRoute({
      getParentRoute: () => rootRoute,
      path: '/usage-logs/$section',
    }),
  ])
  const router = createRouter({
    routeTree,
    history: createMemoryHistory({ initialEntries: ['/channels'] }),
  })
  return render(
    <QueryClientProvider client={client}>
      <RouterContextProvider router={router}>
        <OwnedChannels />
      </RouterContextProvider>
    </QueryClientProvider>
  )
}

beforeEach(() => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 8, username: 'partner', role: ROLE.CHANNEL_ADMIN })
})

afterEach(() => {
  useAuthStore.getState().auth.reset()
})

test('channel admins use the usual sidebar groups and paths for their permitted features', () => {
  const { result } = renderHook(() => useSidebarData())
  expect(
    result.current.navGroups.map(({ id, items }) => [
      id,
      items.map((item) => item.url),
    ])
  ).toEqual([
    ['general', ['/usage-logs/common', '/usage-logs/audit']],
    ['personal', ['/profile', '/security']],
    ['admin', ['/channels']],
  ])
})

test('older sidebar preferences cannot hide account security or restore other workspaces for a channel admin', () => {
  function Navigation() {
    const { navGroups } = useSidebarView()
    const header = useTopNavLinks()
    return (
      <>
        <nav aria-label='Sidebar'>
          {navGroups
            .flatMap((group) => group.items)
            .map((item) => (
              <a href={item.url} key={item.url}>
                {item.title}
              </a>
            ))}
        </nav>
        <nav aria-label='Header'>
          {header.map((item) => (
            <a href={item.href} key={item.href}>
              {item.title}
            </a>
          ))}
        </nav>
      </>
    )
  }
  const client = new QueryClient()
  client.setQueryData(['status'], {
    SidebarModulesAdmin: JSON.stringify({ personal: { enabled: false } }),
    HeaderNavModules: JSON.stringify({
      home: true,
      console: true,
      docs: false,
    }),
  })
  const router = createRouter({
    routeTree: createRootRoute(),
    history: createMemoryHistory({
      initialEntries: ['/system-settings/site/system-info'],
    }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterContextProvider router={router}>
        <Navigation />
      </RouterContextProvider>
    </QueryClientProvider>
  )
  expect(
    within(screen.getByRole('navigation', { name: 'Sidebar' }))
      .getAllByRole('link')
      .map((item) => item.getAttribute('href'))
  ).toEqual([
    '/usage-logs/common',
    '/usage-logs/audit',
    '/profile',
    '/security',
    '/channels',
  ])
  const topLinks = within(screen.getByRole('navigation', { name: 'Header' }))
    .getAllByRole('link')
    .map((item) => item.getAttribute('href'))
  expect(topLinks).toEqual(expect.arrayContaining(['/', '/channels']))
  expect(topLinks).not.toContain('/usage-logs/common')
  expect(topLinks).not.toContain('/usage-logs/audit')
  expect(topLinks).not.toContain('/security')
})

test.each(['desktop', 'mobile'])(
  'the %s account menu offers profile, security and sign out',
  async (surface) => {
    const client = new QueryClient()
    client.setQueryData(['status'], {
      SidebarModulesAdmin: JSON.stringify({ personal: { security: false } }),
    })
    const router = createRouter({
      routeTree: createRootRoute(),
      history: createMemoryHistory({ initialEntries: ['/'] }),
    })
    const user = useAuthStore.getState().auth.user
    render(
      <QueryClientProvider client={client}>
        <RouterContextProvider router={router}>
          {surface === 'desktop' ? (
            <ProfileDropdown />
          ) : (
            <MobileDrawer
              isOpen
              onClose={vi.fn()}
              homeUrl='/'
              displayLogo={null}
              displaySiteName='Review site'
              loading={false}
              logoLoaded
              mobileLinksList={[{ href: '/channels', title: 'Console' }]}
              showAuthButtons
              user={user}
            />
          )}
        </RouterContextProvider>
      </QueryClientProvider>
    )
    if (surface === 'desktop') {
      await userEvent.click(screen.getByRole('button'))
      const menu = within(await screen.findByRole('menu'))
      expect(
        menu.getAllByRole('menuitem').map((item) => item.textContent)
      ).toEqual(['Profile', 'Security & Access', 'Sign out'])
    } else {
      expect(screen.getByRole('link', { name: 'Console' })).toHaveAttribute(
        'href',
        '/channels'
      )
      expect(
        screen.getByRole('link', { name: 'Security & Access' })
      ).toHaveAttribute('href', '/security')
      expect(
        screen.queryByRole('link', { name: 'Wallet' })
      ).not.toBeInTheDocument()
      expect(screen.getByRole('link', { name: 'Profile' })).toHaveAttribute(
        'href',
        '/profile'
      )
      await userEvent.click(screen.getByRole('button', { name: 'Sign out' }))
      expect(await screen.findByRole('alertdialog')).toBeVisible()
    }
  }
)

test('submitting a trimmed channel name searches the owned collection from page one', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValueOnce(page([channel], 21))
    .mockResolvedValueOnce(page([{ ...channel, name: 'Page two' }], 21))
    .mockResolvedValue(page([{ ...channel, name: 'Search result' }]))
  renderChannels()
  await screen.findByText(channel.name)
  await userEvent.click(screen.getByRole('button', { name: 'Go to next page' }))
  await screen.findByText('Page two')
  expect(get).toHaveBeenLastCalledWith('/api/owned-channel/', {
    params: { p: 2, page_size: 20 },
  })
  await userEvent.type(
    screen.getByPlaceholderText('Filter by name or ID...'),
    ' Partner '
  )
  expect(await screen.findByText('Search result')).toBeVisible()
  expect(get).toHaveBeenLastCalledWith('/api/owned-channel/', {
    params: { p: 1, page_size: 20, name: 'Partner' },
  })
})

test.each([
  { initial: 1, next: 2, action: 'Pause Channel', confirm: 'Disable' },
  { initial: 2, next: 1, action: 'Enable', confirm: 'Enable' },
])(
  'confirming $action updates only the selected channel and refreshes its status',
  async ({ initial, next, action, confirm }) => {
    let status = initial
    vi.spyOn(api, 'get').mockImplementation(async () =>
      page([{ ...channel, status }])
    )
    const post = vi.spyOn(api, 'post').mockImplementation(async () => {
      status = next
      return { data: { success: true } }
    })
    renderChannels()
    await userEvent.click(await screen.findByRole('button', { name: action }))
    const dialog = within(await screen.findByRole('alertdialog'))
    expect(post).not.toHaveBeenCalled()
    await userEvent.click(dialog.getByRole('button', { name: confirm }))
    const nextAction = next === 1 ? 'Pause Channel' : 'Enable'
    expect(
      await screen.findByRole('button', { name: nextAction })
    ).toBeVisible()
    expect(post).toHaveBeenCalledWith('/api/owned-channel/27/status', {
      status: next,
    })
  }
)

test('a platform block disables the owner enable action', async () => {
  vi.spyOn(api, 'get').mockResolvedValue(
    page([{ ...channel, status: 2, platform_blocked: true }])
  )
  renderChannels()
  expect(
    await screen.findByRole('button', { name: 'Blocked by platform' })
  ).toBeDisabled()
})

test('the standard page opens the shared channel create drawer', async () => {
  vi.spyOn(api, 'get').mockResolvedValue(page([]))
  renderChannels()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Create Channel' })
  )
  const drawer = await screen.findByRole('dialog')
  expect(
    within(drawer).getByRole('tablist', { name: 'Provider source' })
  ).toBeVisible()
})

test('replacing all keys in the selected channel requires confirmation', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/owned-channel/') {
      return page([
        { ...channel, owned_approved_at: 123, service_state: 'ready' },
      ])
    }
    return {
      data: {
        success: true,
        data: {
          keys: [{ id: 'opaque', hint: '••••AAAA', status: 1 }],
          multi_key: false,
          strategy: 'random',
        },
      },
    }
  })
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValueOnce({
      data: {
        success: false,
        message_key: 'Invalid parameters',
        message: 'Invalid parameters',
      },
    })
    .mockResolvedValue({ data: { success: true } })
  renderChannels()

  await user.click(await screen.findByRole('button', { name: 'Open menu' }))
  await user.click(await screen.findByRole('menuitem', { name: 'Edit' }))
  const manager = within(await screen.findByRole('dialog'))
  expect(await manager.findByText('••••AAAA')).toBeInTheDocument()
  expect(
    manager.getByRole('button', { name: 'Delete ••••AAAA' })
  ).toBeDisabled()
  await user.type(
    manager.getByRole('textbox', { name: 'API Key' }),
    'replacement-credential'
  )
  await user.click(manager.getByRole('button', { name: 'Update Channel' }))
  const confirm = within(await screen.findByRole('alertdialog'))
  expect(
    confirm.getByText(/new requests on this live channel/i)
  ).toBeInTheDocument()
  expect(patch).not.toHaveBeenCalled()
  await user.click(confirm.getByRole('button', { name: 'Verify and replace' }))

  await waitFor(() =>
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  )
  expect(manager.getByText('••••AAAA')).toBeInTheDocument()
  const draft = manager.getByRole('textbox', { name: 'API Key' })
  expect(draft).toHaveValue('replacement-credential')
  await user.type(draft, '-corrected')
  await user.click(manager.getByRole('button', { name: 'Update Channel' }))
  await user.click(
    within(await screen.findByRole('alertdialog')).getByRole('button', {
      name: 'Verify and replace',
    })
  )
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith('/api/owned-channel/27/keys', {
      expected_base_url: channel.base_url,
      expected_type: channel.type,
      action: 'replace',
      keys: 'replacement-credential-corrected',
    })
  )
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
})

test('the row action links to standard usage logs with its own channel selected', async () => {
  vi.spyOn(api, 'get').mockResolvedValue(page([channel]))
  renderChannels()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Open menu' })
  )
  expect(
    await screen.findByRole('menuitem', { name: 'Usage Logs' })
  ).toHaveAttribute('href', '/usage-logs/common?channel=27')
})

test('approved suppliers can test or rotate credentials while configuration stays locked after a pause', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: true, data: [{ model: 'example-model', time: 0.02 }] },
  })
  vi.spyOn(api, 'get').mockResolvedValue(
    page([
      {
        ...channel,
        owned_approved_at: 12,
        service_state: 'paused',
        status: 2,
        activity_available: true,
        last_call_at: null,
        model_mapping: { 'example-model': 'supplier-model' },
      },
    ])
  )
  renderChannels()
  expect(await screen.findByText('Paused by supplier')).toBeVisible()
  expect(screen.getByText('example-model → supplier-model')).toBeVisible()
  expect(screen.getByText('No recorded calls')).toBeVisible()
  await userEvent.click(screen.getByRole('button', { name: 'Open menu' }))
  expect(await screen.findByRole('menuitem', { name: 'Edit' })).toBeEnabled()
  expect(
    screen.getByRole('menuitem', { name: 'Fetch Models' })
  ).toHaveAttribute('aria-disabled', 'true')
  expect(
    screen.queryByRole('menuitem', { name: 'Manage Keys' })
  ).not.toBeInTheDocument()
  await userEvent.click(
    screen.getByRole('menuitem', { name: 'Test Connection' })
  )
  expect(post).not.toHaveBeenCalled()
  const dialog = within(
    await screen.findByRole('dialog', { name: /Test Channel Connection/ })
  )
  await userEvent.click(dialog.getByRole('button', { name: 'Test Connection' }))
  expect(await dialog.findByText('Success')).toBeVisible()
  expect(post).toHaveBeenCalledWith(
    '/api/owned-channel/27/test',
    { models: ['example-model'] },
    expect.anything()
  )
})

test('production pause explains routing impact before changing status', async () => {
  vi.spyOn(api, 'get').mockResolvedValue(
    page([
      {
        ...channel,
        owned_approved_at: 12,
        service_state: 'ready',
        activity_available: true,
        last_call_at: null,
      },
    ])
  )
  const patch = vi.spyOn(api, 'patch')
  renderChannels()
  expect(await screen.findByText('Eligible for traffic')).toBeVisible()
  await userEvent.click(screen.getByRole('button', { name: 'Pause Channel' }))
  expect(await screen.findByText(/Pausing removes this channel/)).toBeVisible()
  expect(patch).not.toHaveBeenCalled()
})
