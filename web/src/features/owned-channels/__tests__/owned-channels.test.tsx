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
import { toast } from 'sonner'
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
import { getMyGrant } from '../api'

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

function renderChannels(
  client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
) {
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

test('platform holds block enabling but still allow service and route edits on a paused channel', async () => {
  mockRouting({
    ...active,
    status: 2,
    service_state: 'blocked',
    platform_blocked: true,
    multi_key: true,
  })
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: true, data: { launches: [{ id: 27, state: 'paused' }] } },
  })
  renderChannels()
  expect(await screen.findByText('Disabled by platform')).toBeVisible()
  expect(
    screen.getByText(
      'Disabled by the platform. Contact an administrator to re-enable this channel.'
    )
  ).toBeVisible()
  expect(screen.getByRole('button', { name: 'Enable' })).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Test Connection' })).toBeEnabled()
  await userEvent.click(screen.getByRole('button', { name: 'Open menu' }))
  expect(await screen.findByRole('menuitem', { name: 'Edit' })).toBeEnabled()
  await userEvent.keyboard('{Escape}')
  await userEvent.click(
    await screen.findByRole('button', { name: 'Adjust weight' })
  )
  const dialog = within(await screen.findByRole('dialog'))
  expect(dialog.getByRole('switch', { name: 'Enabled' })).toHaveAttribute(
    'aria-disabled',
    'true'
  )
  expect(dialog.getByRole('switch', { name: 'Enabled' })).not.toBeChecked()
  expect(dialog.getByText(/Contact an administrator/)).toBeVisible()
  const weight = dialog.getByRole('spinbutton', { name: 'Target weight' })
  await userEvent.clear(weight)
  await userEvent.type(weight, '25')
  await userEvent.click(dialog.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/27/route', {
      group: 'sku',
      priority: 1,
      weight: 25,
      status: 2,
    })
  )
  expect(post).toHaveBeenCalledTimes(1)
})

test('a platform hold arriving during a route edit overrides the stale enable switch', async () => {
  let blocked = false
  vi.spyOn(api, 'get').mockImplementation(async (path) =>
    path === '/api/owned-channel/grant'
      ? { data: { success: true, data: grant } }
      : page([{ ...active, platform_blocked: blocked }])
  )
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { launches: [{ id: 27, state: 'paused' }] },
    },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  renderChannels(client)
  await userEvent.click(
    await screen.findByRole('button', { name: 'Adjust weight' })
  )
  const dlg = within(await screen.findByRole('dialog'))
  expect(dlg.getByRole('switch', { name: 'Enabled' })).toBeChecked()
  blocked = true
  await client.invalidateQueries({ queryKey: ['owned-channels'] })
  await waitFor(() =>
    expect(dlg.getByRole('switch', { name: 'Enabled' })).toHaveAttribute(
      'aria-disabled',
      'true'
    )
  )
  expect(dlg.getByRole('switch', { name: 'Enabled' })).not.toBeChecked()
  await userEvent.click(dlg.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/owned-channel/27/route',
      expect.objectContaining({ status: 2 })
    )
  )
})

test('an approved channel can be deleted even during a platform hold after confirmation', async () => {
  mockRouting({
    ...active,
    status: 2,
    platform_blocked: true,
    service_state: 'blocked',
  })
  const remove = vi
    .spyOn(api, 'delete')
    .mockResolvedValue({ data: { success: true } })
  renderChannels()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Open menu' })
  )
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Delete' }))
  const dialog = within(await screen.findByRole('alertdialog'))
  expect(remove).not.toHaveBeenCalled()
  expect(
    dialog.getByText(/no longer see this channel’s past usage/)
  ).toBeVisible()
  await userEvent.click(dialog.getByRole('button', { name: 'Delete' }))
  await waitFor(() =>
    expect(remove).toHaveBeenCalledWith('/api/owned-channel/27')
  )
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
  await user.click(
    confirm.getByRole('button', { name: 'Replace all existing keys' })
  )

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
      name: 'Replace all existing keys',
    })
  )
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      '/api/owned-channel/27',
      expect.objectContaining({
        expected_base_url: channel.base_url,
        expected_type: channel.type,
        key_mode: 'replace',
        keys: 'replacement-credential-corrected',
      })
    )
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

test('approved suppliers can test and discover models after a pause', async () => {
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
  ).not.toHaveAttribute('aria-disabled', 'true')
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

const grant = {
  owner_user_id: 8,
  enabled: true,
  groups: ['sku'],
  hosts: ['upstream.example'],
  max_weight: 500,
  revision: 3,
}
const active = {
  ...channel,
  group: 'sku',
  weight: 200,
  priority: 1,
  owned_approved_at: 100,
  service_state: 'ready',
}
function mockRouting(row: unknown, override = grant) {
  vi.spyOn(api, 'get').mockImplementation(async (path) =>
    path === '/api/owned-channel/grant'
      ? { data: { success: true, data: override } }
      : page([row])
  )
}

test('supplier can increase weight during protection and sees the five-minute share warning without being blocked', async () => {
  const row = {
    ...active,
    protected_until: Date.now() / 1000 + 500,
    share_alert_at: Math.floor(Date.now() / 1000),
  }
  mockRouting(row)
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { launches: [{ id: 27, state: 'active' }] },
    },
  })
  renderChannels()
  expect(await screen.findByText(/Share rose/)).toBeVisible()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Adjust weight' })
  )
  const field = await screen.findByRole('spinbutton', { name: 'Target weight' })
  await userEvent.clear(field)
  await userEvent.type(field, '501')
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  expect(post).not.toHaveBeenCalled()
  await userEvent.clear(field)
  await userEvent.type(field, '500')
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/27/route', {
      group: 'sku',
      weight: 500,
      priority: 1,
      status: 1,
    })
  )
})

test('isolated supplier channels show the cause and allow manual override', async () => {
  const row = {
    ...active,
    status: 2,
    service_state: 'paused',
    automation_state: 'isolated',
    automation_reason: 'rate_limit',
  }
  mockRouting(row)
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  renderChannels()
  expect(await screen.findByText('Rate limit cooldown')).toBeVisible()
  expect(screen.getByRole('button', { name: 'Enable' })).toBeEnabled()
  expect(
    await screen.findByRole('button', { name: 'Adjust weight' })
  ).toBeEnabled()
  await userEvent.click(screen.getByRole('button', { name: 'Enable' }))
  await userEvent.click(
    within(await screen.findByRole('alertdialog')).getByRole('button', {
      name: 'Enable',
    })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/27/status', {
      status: 1,
    })
  )
})

test('a multi-key draft can launch with an explicit priority of zero', async () => {
  const row = {
    ...channel,
    multi_key: true,
    owned_approved_at: 0,
    status: 2,
    service_state: 'pending',
  }
  mockRouting(row)
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: {
        launches: [{ id: 27, state: 'active' }],
      },
    },
  })
  renderChannels()
  const enable = await screen.findByRole('button', { name: 'Enable' })
  await waitFor(() => expect(enable).toBeEnabled())
  await userEvent.click(enable)
  const dialog = within(await screen.findByRole('dialog'))
  const priority = dialog.getByRole('spinbutton', { name: 'Priority' })
  expect(priority).toHaveValue(1)
  await userEvent.clear(priority)
  await userEvent.type(priority, '0')
  await userEvent.type(
    dialog.getByRole('spinbutton', { name: 'Target weight' }),
    '20'
  )
  await userEvent.click(dialog.getByRole('button', { name: 'Launch channel' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/27/route', {
      group: 'sku',
      weight: 20,
      priority: 0,
      status: 1,
    })
  )
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
})

test('a braked channel accepts priority-only changes and respects the supplier cap', async () => {
  const row = {
    ...active,
    weight: 10,
    automation_state: 'braked',
    protected_until: Date.now() / 1000 + 300,
  }
  mockRouting(row)
  const post = vi.spyOn(api, 'post')
  renderChannels()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Adjust weight' })
  )
  const weight = screen.getByRole('spinbutton', { name: 'Target weight' })
  expect(weight).toHaveAttribute('max', '500')
  post.mockResolvedValue({
    data: { success: true, data: { launches: [{ id: 27, state: 'active' }] } },
  })
  const priority = screen.getByRole('spinbutton', { name: 'Priority' })
  await userEvent.clear(priority)
  await userEvent.type(priority, '0')
  await userEvent.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/27/route', {
      group: 'sku',
      weight: 10,
      priority: 0,
      status: 1,
    })
  )
})

test.each([null, undefined])(
  'a malformed grant with hosts=%j does not advertise unrestricted host access',
  async (hosts) => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: { ...grant, hosts } },
    })
    await expect(getMyGrant(new AbortController().signal)).rejects.toThrow(
      'Invalid parameters'
    )
  }
)

test.each([
  { hosts: [], display: 'All public hosts that pass security checks' },
  {
    hosts: ['one.example', 'two.example:8443'],
    display: 'one.example, two.example:8443',
  },
])(
  'draft launch shows effective upstream access for $hosts',
  async ({ hosts, display }) => {
    mockRouting(
      {
        ...channel,
        multi_key: false,
        owned_approved_at: 0,
        status: 2,
        service_state: 'pending',
      },
      { ...grant, hosts }
    )
    renderChannels()
    await userEvent.click(
      await screen.findByRole('button', { name: 'Launch channel' })
    )
    expect(
      await screen.findByText(`Allowed upstream hosts · ${display}`)
    ).toBeVisible()
  }
)

test('draft requires explicit group selection and reports an unpriced model without claiming activation', async () => {
  const row = {
    ...channel,
    multi_key: false,
    owned_approved_at: 0,
    status: 2,
    service_state: 'pending',
  }
  mockRouting(row, { ...grant, groups: ['sku', 'test'] })
  const warning = vi.spyOn(toast, 'warning')
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: {
        launches: [{ id: 27, state: 'failed', reason: 'price_missing' }],
      },
    },
  })
  const user = userEvent.setup()
  renderChannels()
  await user.click(
    await screen.findByRole('button', { name: 'Launch channel' })
  )
  const dialog = within(await screen.findByRole('dialog'))
  await user.type(
    dialog.getByRole('spinbutton', { name: 'Target weight' }),
    '20'
  )
  await user.click(dialog.getByRole('button', { name: 'Launch channel' }))
  expect(
    await dialog.findByText('Choose authorized groups within 64 bytes.')
  ).toBeVisible()
  expect(post).not.toHaveBeenCalled()
  await user.click(dialog.getByPlaceholderText('Authorized groups'))
  await user.click(await screen.findByRole('option', { name: 'test' }))
  await user.keyboard('{Escape}')
  await user.click(dialog.getByRole('button', { name: 'Launch channel' }))
  await waitFor(() =>
    expect(warning).toHaveBeenCalledWith(
      'Model price missing. Ask the platform to set it.'
    )
  )
  expect(post).toHaveBeenCalledWith('/api/owned-channel/27/route', {
    group: 'test',
    weight: 20,
    priority: 1,
    status: 1,
  })
})

test.each(['trial', 'paused', 'manual', 'recovering'])(
  'a channel in %s can manually override automation',
  async (state) => {
    mockRouting({ ...active, automation_state: state })
    renderChannels()
    await screen.findByText(/Partner Relay/)
    expect(
      await screen.findByRole('button', { name: 'Adjust weight' })
    ).toBeEnabled()
  }
)

test('optional routing preview is scoped to the supplier, invalidated on edit, and a ten-point warning does not block saving', async () => {
  mockRouting(active)
  const post = vi.spyOn(api, 'post').mockImplementation(async (path) => {
    if (path.endsWith('/route-preview')) {
      return {
        data: {
          success: true,
          data: {
            shares: [
              {
                group: 'sku',
                model: 'example-model',
                before_pct: 10,
                after_pct: 21.5,
                owner_before_pct: 13,
                owner_after_pct: 24,
                alert: true,
                foreign_channel_name: 'hidden vendor',
              },
            ],
          },
        },
      }
    }
    return {
      data: {
        success: true,
        data: { launches: [{ id: 27, state: 'active' }] },
      },
    }
  })
  renderChannels()
  const user = userEvent.setup()
  await user.click(await screen.findByRole('button', { name: 'Adjust weight' }))
  const weight = screen.getByRole('spinbutton', { name: 'Target weight' })
  await user.clear(weight)
  await user.type(weight, '450')
  expect(post).not.toHaveBeenCalled()
  const peek = () =>
    user.click(screen.getByRole('button', { name: 'Preview traffic shares' }))
  await peek()
  expect(await screen.findByText(/10% → 21.5%/)).toBeVisible()
  expect(screen.getByText(/13% → 24%/)).toBeVisible()
  expect(screen.queryByText(/hidden vendor/)).not.toBeInTheDocument()
  expect(post).toHaveBeenCalledWith('/api/owned-channel/27/route-preview', {
    group: 'sku',
    weight: 450,
    priority: 1,
  })
  expect(
    screen.getByText(/rise of at least 10 percentage points/)
  ).toBeVisible()
  await user.clear(weight)
  expect(screen.queryByText(/13% → 24%/)).not.toBeInTheDocument()
  await user.type(weight, '420')
  await peek()
  expect(
    await screen.findByText(/rise of at least 10 percentage points/)
  ).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/27/route', {
      group: 'sku',
      weight: 420,
      priority: 1,
      status: 1,
    })
  )
})

test('an unavailable preview does not perform or prevent the actual weight change', async () => {
  mockRouting(active)
  const post = vi.spyOn(api, 'post').mockImplementation(async (path) =>
    path.endsWith('/route-preview')
      ? { data: { success: false, message: 'No preview' } }
      : {
          data: {
            success: true,
            data: { launches: [{ id: 27, state: 'active' }] },
          },
        }
  )
  renderChannels()
  const user = userEvent.setup()
  await user.click(await screen.findByRole('button', { name: 'Adjust weight' }))
  const weight = screen.getByRole('spinbutton', { name: 'Target weight' })
  await user.clear(weight)
  await user.type(weight, '200')
  await user.click(
    screen.getByRole('button', { name: 'Preview traffic shares' })
  )
  expect(await screen.findByText('Preview unavailable')).toBeVisible()
  expect(post).toHaveBeenCalledTimes(1)
  await user.clear(weight)
  await user.type(weight, '80')
  await user.click(screen.getByRole('button', { name: 'Save changes' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/27/route', {
      group: 'sku',
      weight: 80,
      priority: 1,
      status: 1,
    })
  )
})

test('exact tag and authorized group filters reset the page and remain clearable after an empty result', async () => {
  const user = userEvent.setup()
  const get = vi.spyOn(api, 'get').mockImplementation(async (path, config) => {
    if (path === '/api/owned-channel/grant') {
      return { data: { success: true, data: grant } }
    }
    if ((config?.params as { tag?: string } | undefined)?.tag) return page([])
    return page([active], 21)
  })
  renderChannels()
  const group = await screen.findByRole('combobox', {
    name: 'Filter by exact group...',
  })
  await user.selectOptions(
    group,
    await screen.findByRole('option', { name: 'sku' })
  )
  await user.click(
    await screen.findByRole('button', { name: 'Go to next page' })
  )
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith('/api/owned-channel/', {
      params: { p: 2, page_size: 20, group: 'sku' },
    })
  )
  const tag = screen.getByRole('textbox', { name: 'Filter by exact tag...' })
  await user.type(tag, ' Live%_! ')
  expect(await screen.findByText('No Channels Found')).toBeVisible()
  expect(get).toHaveBeenCalledWith('/api/owned-channel/', {
    params: { p: 1, page_size: 20, group: 'sku', tag: 'Live%_!' },
  })
  await user.click(screen.getByRole('button', { name: 'Reset' }))
  expect(await screen.findByText(active.name)).toBeVisible()
  expect(tag).toHaveValue('')
  expect(group).toHaveValue('')
})

test('sorting by weight resets pagination and switching direction preserves the sort field', async () => {
  const user = userEvent.setup()
  const get = vi.spyOn(api, 'get').mockResolvedValue(page([channel], 21))
  renderChannels()
  await user.click(
    await screen.findByRole('button', { name: 'Go to next page' })
  )
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith('/api/owned-channel/', {
      params: { p: 2, page_size: 20 },
    })
  )
  const by = screen.getByRole('combobox', { name: 'Sort channels by' })
  expect(by).toHaveTextContent('ID')
  await user.click(by)
  await user.click(await screen.findByRole('option', { name: 'Weight' }))
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith('/api/owned-channel/', {
      params: { p: 1, page_size: 20, sort_by: 'weight', sort_order: 'desc' },
    })
  )
  screen.getByRole('button', { name: 'Descending' }).focus()
  await user.keyboard('{Enter}')
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith('/api/owned-channel/', {
      params: { p: 1, page_size: 20, sort_by: 'weight', sort_order: 'asc' },
    })
  )
  expect(screen.getByRole('button', { name: 'Ascending' })).toBeEnabled()
})

test('the channel list distinguishes unqueried balances and untested latency from measured values', async () => {
  vi.spyOn(api, 'get').mockResolvedValue(
    page([
      {
        ...channel,
        type: 3,
        balance: 0,
        balance_updated_time: 0,
        test_time: 0,
        response_time: 0,
      },
      {
        ...channel,
        id: 28,
        name: 'Measured',
        balance: 12.34,
        balance_updated_time: 1750000100,
        response_time: 876,
        test_time: 1750000000,
      },
    ])
  )
  renderChannels()
  expect(await screen.findByText('Balance · —')).toBeVisible()
  expect(screen.getByText('Response · —')).toBeVisible()
  expect(screen.getByText('Last Tested · —')).toBeVisible()
  expect(screen.getByText(/Balance · .*12.34/)).toBeVisible()
  expect(screen.getByText(/Response · .*876 ms/)).toBeVisible()
  expect(
    screen.getByRole('combobox', { name: 'Filter by exact group...' })
  ).toBeDisabled()
})

test('supplier batch tests distinguish skipped and incomplete models from upstream failures', async () => {
  vi.spyOn(api, 'get').mockResolvedValue(
    page([{ ...channel, models: 'ready,limited,partial,queued' }])
  )
  vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: [
        {
          model: 'ready',
          time: 0.01,
          total: 2,
          succeeded: 2,
          failed: 0,
          skipped: 0,
        },
        {
          model: 'limited',
          time: 0.03,
          error: 'HTTP 429',
          error_code: 'rate_limit',
          total: 2,
          succeeded: 1,
          failed: 1,
          skipped: 0,
        },
        {
          model: 'partial',
          time: 0.02,
          error: 'timeout',
          error_code: 'batch_timeout',
          total: 2,
          succeeded: 1,
          failed: 0,
          skipped: 1,
        },
        {
          model: 'queued',
          time: 0,
          error: 'busy',
          error_code: 'busy',
          total: 2,
          succeeded: 0,
          failed: 0,
          skipped: 2,
        },
      ],
    },
  })
  const warning = vi.spyOn(toast, 'warning')
  renderChannels()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Open menu' })
  )
  await userEvent.click(
    await screen.findByRole('menuitem', { name: 'Test Connection' })
  )
  const dialog = within(
    await screen.findByRole('dialog', { name: /Test Channel Connection/ })
  )
  await userEvent.click(
    dialog.getByRole('button', { name: 'Test all 4 models' })
  )
  expect(await dialog.findByText('Incomplete')).toBeVisible()
  expect(dialog.getByText('Skipped')).toBeVisible()
  expect(dialog.getByText('Failed')).toBeVisible()
  expect(dialog.getByText('Upstream rate limit')).toBeVisible()
  expect(dialog.getByText('1 succeeded, 0 failed, 1 skipped')).toBeVisible()
  expect(
    dialog.getByText('Connectivity tests are busy; try again shortly')
  ).toBeVisible()
  expect(
    dialog.getByRole('button', { name: 'Select successful models (1)' })
  ).toBeEnabled()
  expect(warning).toHaveBeenCalledWith('1 succeeded, 1 failed, 2 incomplete')
})

test.each([
  [' preferred ', 'preferred'],
  ['removed', 'first'],
])(
  'a quick test uses the configured model %s only if it is still listed',
  async (testModel, expected) => {
    vi.spyOn(api, 'get').mockResolvedValue(
      page([{ ...channel, models: 'first, preferred ', test_model: testModel }])
    )
    const post = vi.spyOn(api, 'post').mockResolvedValue({
      data: { success: true, data: [] },
    })
    renderChannels()
    await userEvent.click(
      await screen.findByRole('button', { name: 'Test Connection' })
    )
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith(
        '/api/owned-channel/27/test',
        { models: [expected] },
        expect.anything()
      )
    )
  }
)

test('a partially checked quick test warns with the remaining count and budget reason', async () => {
  vi.spyOn(api, 'get').mockResolvedValue(page([channel]))
  vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: [
        {
          model: channel.models,
          time: 0.1,
          error_code: 'budget_exhausted',
          total: 3,
          succeeded: 2,
          failed: 0,
          skipped: 1,
        },
      ],
    },
  })
  const warning = vi.spyOn(toast, 'warning')
  const success = vi.spyOn(toast, 'success')
  renderChannels()
  await userEvent.click(
    await screen.findByRole('button', { name: 'Test Connection' })
  )
  await waitFor(() =>
    expect(warning).toHaveBeenCalledWith(
      'Connectivity test request limit reached; use a smaller batch or retry in one minute',
      { description: '2 succeeded, 0 failed, 1 skipped' }
    )
  )
  expect(success).not.toHaveBeenCalled()
})

test('explicit selection survives page changes and sends only the confirmed IDs through session routes', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockImplementation(async (_url, config) =>
    page(
      [
        (config?.params as { p?: number } | undefined)?.p === 2
          ? { ...channel, id: 98, name: 'Second' }
          : channel,
      ],
      21
    )
  )
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, data: 2 } })
  renderChannels()
  await user.click(
    await screen.findByRole('checkbox', { name: 'Select channel #27' })
  )
  await user.click(screen.getByRole('button', { name: 'Go to next page' }))
  await user.click(
    await screen.findByRole('checkbox', { name: 'Select channel #98' })
  )
  await user.click(
    screen.getByRole('button', { name: 'Disable selected channels' })
  )
  const dialog = within(await screen.findByRole('alertdialog'))
  expect(dialog.getByText(/#27/)).toBeVisible()
  expect(dialog.getByText(/#98/)).toBeVisible()
  expect(post).not.toHaveBeenCalled()
  await user.click(dialog.getByRole('button', { name: 'Continue' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/status/batch', {
      ids: [27, 98],
      status: 2,
    })
  )
  expect(
    screen.queryByRole('button', { name: 'Clear selection' })
  ).not.toBeInTheDocument()
})

test('blocked cross-page enable keeps the selection and explains each rejected ID in the original dialog', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockImplementation(async (_url, config) =>
    page(
      (config?.params as { p?: number } | undefined)?.p === 2
        ? [{ ...channel, id: 98, name: 'Second' }]
        : [{ ...channel, platform_blocked: true }],
      21
    )
  )
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: false,
      code: 'batch_enable_blocked',
      message: 'Failed to enable channels',
      data: {
        total: 2,
        blocked: [
          { id: 27, reason: 'platform_blocked' },
          { id: 98, reason: 'route_incomplete' },
        ],
      },
    },
  })
  const error = vi.spyOn(toast, 'error')
  const success = vi.spyOn(toast, 'success')
  renderChannels()
  await user.click(
    await screen.findByRole('checkbox', { name: 'Select channel #27' })
  )
  await user.click(screen.getByRole('button', { name: 'Go to next page' }))
  await user.click(
    await screen.findByRole('checkbox', { name: 'Select channel #98' })
  )
  const enable = { name: 'Enable selected channels' }
  await user.click(screen.getByRole('button', enable))
  const dialog = within(await screen.findByRole('alertdialog'))
  expect(dialog.getByText('#27, #98')).toBeVisible()
  expect(post).not.toHaveBeenCalled()
  const confirm = dialog.getByRole('button', { name: 'Continue' })
  await user.click(confirm)
  const report = await dialog.findByRole('alert')
  expect(report).toHaveTextContent(/#27.*Disabled by platform/)
  expect(report).toHaveTextContent(/#98.*Incomplete routing configuration/)
  expect(report).not.toHaveTextContent(/Showing the first/)
  expect(confirm).toBeDisabled()
  expect(error).not.toHaveBeenCalled()
  expect(success).not.toHaveBeenCalled()
  await user.click(dialog.getByRole('button', { name: 'Cancel' }))
  await user.click(screen.getByRole('button', enable))
  const next = within(await screen.findByRole('alertdialog'))
  expect(next.getByText('#27, #98')).toBeVisible()
  expect(next.queryByRole('alert')).toBeNull()
  expect(post).toHaveBeenCalledExactlyOnceWith(
    '/api/owned-channel/status/batch',
    {
      ids: [27, 98],
      status: 1,
    }
  )
})

test('blocked tag enable shows the first 20 reasons and the full blocked count without submitting a subset', async () => {
  const user = userEvent.setup()
  const ids = Array.from({ length: 22 }, (_, i) => i + 27)
  vi.spyOn(api, 'get').mockImplementation(async (url) =>
    url.endsWith('/tag/members')
      ? { data: { success: true, data: ids } }
      : page([channel])
  )
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: false,
      code: 'batch_enable_blocked',
      message: 'Failed to enable channels',
      data: {
        total: 21,
        blocked: ids
          .slice(0, 20)
          .map((id) => ({ id, reason: 'model_or_key_missing' })),
      },
    },
  })
  renderChannels()
  await user.type(
    await screen.findByRole('textbox', { name: 'Filter by exact tag...' }),
    'group'
  )
  await user.click(await screen.findByRole('button', { name: 'Enable by tag' }))
  const dialog = within(await screen.findByRole('alertdialog'))
  expect(await dialog.findByText(/#48/)).toBeVisible()
  await user.click(dialog.getByRole('button', { name: 'Continue' }))
  const report = await dialog.findByRole('alert')
  expect(report).toHaveTextContent(
    'Showing the first 20 of 21 blocked channels.'
  )
  const rows = within(report).getAllByRole('listitem')
  expect(rows).toHaveLength(20)
  expect(rows[0]).toHaveTextContent(/#27.*Missing model or enabled key/)
  expect(rows[19]).toHaveTextContent(/#46.*Missing model or enabled key/)
  expect(dialog.getByRole('button', { name: 'Continue' })).toBeDisabled()
  expect(post).toHaveBeenCalledExactlyOnceWith(
    '/api/owned-channel/tag/enabled',
    {
      ids,
      tag: 'group',
    }
  )
})

test.each(['missing channel', 'unexpected ID'])(
  'a batch enable error with a %s reports no channel details and preserves the selection',
  async (failure) => {
    const user = userEvent.setup()
    vi.spyOn(api, 'get').mockResolvedValue(page([channel]))
    const error = vi.spyOn(toast, 'error')
    const post = vi.spyOn(api, 'post')
    const message = 'Failed to enable channels'
    if (failure === 'missing channel') {
      post.mockRejectedValue({
        isAxiosError: true,
        response: { status: 404, data: { success: false, message } },
      })
    } else {
      post.mockResolvedValue({
        data: {
          success: false,
          code: 'batch_enable_blocked',
          message,
          data: {
            total: 1,
            blocked: [{ id: 999, reason: 'platform_blocked' }],
          },
        },
      })
    }
    renderChannels()
    const checkbox = { name: 'Select channel #27' }
    await user.click(await screen.findByRole('checkbox', checkbox))
    await user.click(
      screen.getByRole('button', { name: 'Enable selected channels' })
    )
    const dialog = within(await screen.findByRole('alertdialog'))
    await user.click(dialog.getByRole('button', { name: 'Continue' }))
    await waitFor(() => expect(error).toHaveBeenCalledExactlyOnceWith(message))
    expect(dialog.queryByRole('alert')).toBeNull()
    expect(dialog.queryByText(/#999/)).toBeNull()
    await user.click(dialog.getByRole('button', { name: 'Cancel' }))
    expect(screen.getByRole('checkbox', checkbox)).toBeChecked()
    expect(post).toHaveBeenCalledOnce()
  }
)

test('bulk deletion requires a count and a filter change clears hidden selections', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockResolvedValue(page([channel]))
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, data: 1 } })
  renderChannels()
  await user.click(
    await screen.findByRole('checkbox', { name: 'Select channel #27' })
  )
  await user.click(
    screen.getByRole('button', { name: 'Delete selected channels' })
  )
  const dlg = within(await screen.findByRole('alertdialog'))
  expect(dlg.getByText(/past usage/)).toBeVisible()
  expect(dlg.getByRole('button', { name: 'Continue' })).toBeDisabled()
  await user.type(dlg.getByRole('textbox'), '1')
  expect(dlg.getByRole('button', { name: 'Continue' })).toBeEnabled()
  await user.click(dlg.getByRole('button', { name: 'Cancel' }))
  await user.type(
    screen.getByRole('textbox', { name: 'Filter by exact tag...' }),
    'batch'
  )
  await waitFor(() =>
    expect(
      screen.queryByRole('button', { name: 'Clear selection' })
    ).not.toBeInTheDocument()
  )
  expect(post).not.toHaveBeenCalled()
})

test('a tag action confirms the full snapshot and uses it instead of current page IDs', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockImplementation(async (url) =>
    url.endsWith('/tag/members')
      ? { data: { success: true, data: [27, 98] } }
      : page([channel])
  )
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  renderChannels()
  await user.type(
    await screen.findByRole('textbox', { name: 'Filter by exact tag...' }),
    'upstream'
  )
  await user.click(
    await screen.findByRole('button', { name: 'Disable by tag' })
  )
  const dialog = within(await screen.findByRole('alertdialog'))
  expect(await dialog.findByText(/#98/)).toBeVisible()
  expect(post).not.toHaveBeenCalled()
  await user.click(dialog.getByRole('button', { name: 'Continue' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/tag/disabled', {
      tag: 'upstream',
      ids: [27, 98],
    })
  )
})

test('a supplier copies a draft without testing or linking to a privileged admin action', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockResolvedValue(page([channel]))
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, data: { id: 230 } } })
  renderChannels()
  await user.click(await screen.findByRole('button', { name: 'Open menu' }))
  await user.click(
    await screen.findByRole('menuitem', { name: 'Copy Channel' })
  )
  expect(post).not.toHaveBeenCalled()
  await user.click(
    within(await screen.findByRole('alertdialog')).getByRole('button', {
      name: 'Continue',
    })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/copy/27')
  )
  expect(post).toHaveBeenCalledTimes(1)
})

test('bulk label writes omit all other fields and clearing a label requires an explicit choice', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockResolvedValue(page([channel]))
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, data: 1 } })
  renderChannels()
  for (const tag of ['dedicated', null]) {
    await user.click(
      await screen.findByRole('checkbox', { name: 'Select channel #27' })
    )
    await user.click(
      screen.getByRole('button', { name: 'Set tag for selected channels' })
    )
    const dlg = within(await screen.findByRole('alertdialog'))
    expect(dlg.getByRole('button', { name: 'Continue' })).toBeDisabled()
    if (tag) await user.type(dlg.getByRole('textbox'), '  dedicated ')
    else await user.click(dlg.getByRole('checkbox', { name: 'Clear tag' }))
    await user.click(dlg.getByRole('button', { name: 'Continue' }))
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith('/api/owned-channel/batch/tag', {
        ids: [27],
        tag,
      })
    )
    await waitFor(() =>
      expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    )
  }
})

test('page selection does not include unseen channels and platform holds cannot be enabled or copied', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockResolvedValue(
    page(
      [
        { ...channel, platform_blocked: true },
        { ...channel, id: 28, name: 'Second' },
      ],
      44
    )
  )
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  renderChannels()
  await user.click(
    await screen.findByRole('checkbox', { name: 'Select this page' })
  )
  await user.click(
    screen.getByRole('button', { name: 'Enable selected channels' })
  )
  const held = within(await screen.findByRole('alertdialog'))
  const report = held.getByRole('alert')
  expect(report).toHaveTextContent(/#27.*Disabled by platform/)
  expect(report).not.toHaveTextContent('#28')
  expect(held.getByRole('button', { name: 'Continue' })).toBeDisabled()
  await user.click(held.getByRole('button', { name: 'Cancel' }))
  expect(post).not.toHaveBeenCalled()
  await user.click(screen.getAllByRole('button', { name: 'Open menu' })[0])
  expect(
    await screen.findByRole('menuitem', { name: 'Copy Channel' })
  ).toHaveAttribute('aria-disabled', 'true')
  await user.keyboard('{Escape}')
  await user.click(
    screen.getByRole('button', { name: 'Delete selected channels' })
  )
  const dialog = within(await screen.findByRole('alertdialog'))
  await user.type(dialog.getByRole('textbox'), '2')
  await user.click(dialog.getByRole('button', { name: 'Continue' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/batch', {
      ids: [27, 28],
    })
  )
  expect(post).toHaveBeenCalledTimes(1)
})

test('tag membership conflict closes the stale confirmation and re-reads the members on next click', async () => {
  const user = userEvent.setup()
  let read = 0
  vi.spyOn(api, 'get').mockImplementation(async (url) =>
    url.endsWith('/tag/members')
      ? { data: { success: true, data: ++read === 1 ? [27] : [27, 98] } }
      : page([channel])
  )
  const post = vi
    .spyOn(api, 'post')
    .mockRejectedValueOnce({ isAxiosError: true, response: { status: 409 } })
    .mockResolvedValue({ data: { success: true } })
  renderChannels()
  await user.type(
    await screen.findByRole('textbox', { name: 'Filter by exact tag...' }),
    'test'
  )
  for (const rows of [[27], [27, 98]]) {
    await user.click(
      await screen.findByRole('button', { name: 'Enable by tag' })
    )
    const dialog = within(await screen.findByRole('alertdialog'))
    expect(
      await dialog.findByText(rows.map((id) => `#${id}`).join(', '))
    ).toBeVisible()
    await user.click(dialog.getByRole('button', { name: 'Continue' }))
    await waitFor(() =>
      expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    )
    expect(post).toHaveBeenLastCalledWith('/api/owned-channel/tag/enabled', {
      tag: 'test',
      ids: rows,
    })
  }
  expect(read).toBe(2)
  expect(post).toHaveBeenCalledTimes(2)
})

test('balance refresh is explicit, uses the owned endpoint and never targets multi-key or unsupported channels', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockResolvedValue(
    page([
      channel,
      { ...channel, id: 28, type: 3 },
      { ...channel, id: 29, multi_key: true },
    ])
  )
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, balance: 12.3 } })
  renderChannels()
  const menus = await screen.findAllByRole('button', { name: 'Open menu' })
  for (const idx of [1, 2]) {
    await user.click(menus[idx])
    expect(
      await screen.findByRole('menuitem', { name: 'Copy Channel' })
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('menuitem', { name: 'Update Balance' })
    ).not.toBeInTheDocument()
    await user.keyboard('{Escape}')
  }
  await user.click(menus[0])
  expect(post).not.toHaveBeenCalled()
  await user.click(
    await screen.findByRole('menuitem', { name: 'Update Balance' })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/update_balance/27')
  )
  expect(post).toHaveBeenCalledTimes(1)
})
