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
  createRouter,
  RouterContextProvider,
} from '@tanstack/react-router'
import {
  fireEvent,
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
  return render(
    <QueryClientProvider client={client}>
      <OwnedChannels />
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

test.each([
  [ROLE.USER, false],
  [ROLE.CHANNEL_ADMIN, true],
  [ROLE.ADMIN, false],
  [ROLE.SUPER_ADMIN, false],
])(
  'owned-channel navigation is shown only for the exact role (role %i)',
  (role, visible) => {
    useAuthStore.getState().auth.setUser({ id: 8, username: 'viewer', role })
    const { result } = renderHook(() => useSidebarData())
    const links = result.current.navGroups.flatMap((group) => group.items)
    if (role === ROLE.CHANNEL_ADMIN) {
      expect(links.map((link) => link.url)).toEqual([
        '/my-channels',
        '/security',
      ])
    }
    expect(links.some((item) => item.url === '/my-channels')).toBe(visible)
  }
)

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
  for (const region of screen.getAllByRole('navigation')) {
    expect(
      within(region)
        .getAllByRole('link')
        .map((item) => item.getAttribute('href'))
    ).toEqual(['/my-channels', '/security'])
  }
})

test.each(['desktop', 'mobile'])(
  'the %s account menu offers owned channels, security and sign out',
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
              displaySiteName='Console'
              loading={false}
              logoLoaded
              mobileLinksList={[{ href: '/wallet', title: 'Wallet' }]}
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
      ).toEqual(['My Channels', 'Security & Access', 'Sign out'])
    } else {
      expect(screen.getByRole('link', { name: 'My Channels' })).toHaveAttribute(
        'href',
        '/my-channels'
      )
      expect(
        screen.getByRole('link', { name: 'Security & Access' })
      ).toHaveAttribute('href', '/security')
      await userEvent.click(screen.getByRole('button', { name: 'Sign out' }))
      expect(await screen.findByRole('alertdialog')).toBeVisible()
      expect(
        screen.queryByRole('link', { name: 'Wallet' })
      ).not.toBeInTheDocument()
      expect(
        screen.queryByRole('link', { name: 'Profile' })
      ).not.toBeInTheDocument()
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
    screen.getByRole('textbox', { name: 'Name' }),
    ' Partner '
  )
  await userEvent.click(screen.getByRole('button', { name: 'Search' }))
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

test.each([
  { type: 1, url: 'https://different.example', needsKey: true },
  { type: 14, url: channel.base_url, needsKey: true },
  { type: 1, url: 'https://upstream.example:8443', needsKey: true },
  { type: 1, url: 'https://upstream.example:443/new-path', needsKey: false },
])(
  'editing to upstream $url and type $type requires a fresh key only for changed bindings',
  async ({ type, url, needsKey }) => {
    vi.spyOn(api, 'get').mockResolvedValue(page([channel]))
    const patch = vi
      .spyOn(api, 'patch')
      .mockResolvedValue({ data: { success: true } })
    renderChannels()
    await userEvent.click(await screen.findByRole('button', { name: 'Edit' }))
    const dialog = within(
      await screen.findByRole('dialog', { name: 'Edit Channel' })
    )
    fireEvent.change(dialog.getByRole('textbox', { name: 'Base URL' }), {
      target: { value: url },
    })
    await userEvent.selectOptions(
      dialog.getByRole('combobox', { name: 'Channel type' }),
      String(type)
    )
    await userEvent.click(dialog.getByRole('button', { name: 'Save' }))
    if (needsKey) {
      expect(await dialog.findByText('API key is required')).toBeVisible()
      expect(patch).not.toHaveBeenCalled()
      await userEvent.type(
        dialog.getByRole('textbox', { name: 'API Key' }),
        'fresh-credential'
      )
      await userEvent.click(dialog.getByRole('button', { name: 'Save' }))
    }
    await waitFor(() =>
      expect(patch).toHaveBeenCalledWith(
        '/api/owned-channel/27',
        expect.objectContaining({
          type,
          base_url: url,
          keys: needsKey ? 'fresh-credential' : undefined,
        })
      )
    )
  }
)

test('creating a channel sends supplier configuration to the owned-channel endpoint', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockResolvedValue(page([]))
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  renderChannels()

  await user.click(
    await screen.findByRole('button', { name: 'Create Channel' })
  )
  const create = within(screen.getByRole('dialog', { name: 'Create Channel' }))
  expect(
    create.getByText(
      /assigns a routing group and sets a weight greater than zero/
    )
  ).toBeVisible()
  await user.type(create.getByRole('textbox', { name: 'Name' }), 'New Relay')
  await user.type(
    create.getByRole('textbox', { name: 'Base URL' }),
    'https://upstream.example'
  )
  await user.type(
    create.getByRole('textbox', { name: 'API Key' }),
    'test-credential'
  )
  await user.click(create.getByRole('button', { name: 'Create' }))

  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/', {
      name: 'New Relay',
      type: 1,
      base_url: 'https://upstream.example',
      remark: '',
      models: '',
      keys: 'test-credential',
    })
  )
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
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

  await user.click(await screen.findByRole('button', { name: 'Manage Keys' }))
  const manager = within(screen.getByRole('dialog', { name: 'Manage Keys' }))
  expect(await manager.findByText('••••AAAA')).toBeInTheDocument()
  expect(
    manager.getByRole('button', { name: 'Delete ••••AAAA' })
  ).toBeDisabled()
  await user.selectOptions(
    manager.getByRole('combobox', { name: 'Key Update Mode' }),
    'replace'
  )
  await user.type(
    manager.getByRole('textbox', { name: 'API Key' }),
    'replacement-credential'
  )
  await user.click(manager.getByRole('button', { name: 'Verify and replace' }))
  const confirm = within(await screen.findByRole('alertdialog'))
  expect(
    confirm.getByText(/new requests on this live channel/i)
  ).toBeInTheDocument()
  expect(patch).not.toHaveBeenCalled()
  await user.click(confirm.getByRole('button', { name: 'Verify and replace' }))

  expect(await manager.findByText('Invalid parameters')).toBeInTheDocument()
  expect(manager.getByText('••••AAAA')).toBeInTheDocument()
  const draft = manager.getByRole('textbox', { name: 'API Key' })
  expect(draft).toHaveValue('replacement-credential')
  await user.type(draft, '-corrected')
  await user.click(manager.getByRole('button', { name: 'Verify and replace' }))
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
    expect(manager.getByRole('textbox', { name: 'API Key' })).toHaveValue('')
  )
})

test('usage filters query the selected channel and display its isolated usage counters', async () => {
  const user = userEvent.setup()
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/owned-channel/') return page([channel])
    return page([
      {
        created_at: 1_700_000_000,
        model_name: 'relay-model',
        quota: 30,
        prompt_tokens: 8,
        completion_tokens: 12,
      },
    ])
  })
  renderChannels()

  await user.click(await screen.findByRole('button', { name: 'Usage Logs' }))
  const logs = within(screen.getByRole('dialog', { name: 'Usage Logs' }))
  expect(await logs.findByText('relay-model')).toBeInTheDocument()
  expect(logs.queryByRole('columnheader', { name: 'Cost' })).toBeNull()
  expect(
    logs.getByRole('columnheader', { name: 'Cache Read Tokens' })
  ).toBeInTheDocument()
  await user.type(
    logs.getByRole('textbox', { name: 'Model Name' }),
    'relay-model'
  )
  await user.type(
    logs.getByRole('textbox', { name: 'Upstream Request ID' }),
    'Exact_ID%'
  )
  await user.click(logs.getByRole('button', { name: 'Apply Filters' }))
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith('/api/owned-channel/27/consumption', {
      params: expect.objectContaining({
        model_name: 'relay-model',
        upstream_request_id: 'Exact_ID%',
        p: 1,
      }),
    })
  )
})

test('approved suppliers can test or rotate credentials while configuration stays locked after a pause', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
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
  expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument()
  expect(screen.getByText('example-model → supplier-model')).toBeVisible()
  expect(screen.getByText('No recorded calls')).toBeVisible()
  expect(screen.getByRole('button', { name: 'Manage Keys' })).toBeEnabled()
  await userEvent.click(screen.getByRole('button', { name: 'Test connection' }))
  expect(post).not.toHaveBeenCalled()
  const confirm = within(await screen.findByRole('alertdialog'))
  await userEvent.click(confirm.getByRole('button', { name: 'Run test' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/27/test', {})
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
