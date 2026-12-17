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
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api, type ApiRequestConfig } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { channelSchema } from '../../types'
import { ChannelsPrimaryButtons } from '../channels-primary-buttons'
import { ChannelsProvider, useChannels } from '../channels-provider'
import { ChannelsTable } from '../channels-table'
import { EditTagDialog } from '../dialogs/edit-tag-dialog'

const initial = useAuthStore.getState()
const clients: QueryClient[] = []
const suppliers = [
  { id: 12, username: 'Alpha' },
  { id: 13, username: 'Beta' },
]

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  localStorage.clear()
  const previous = Object.getOwnPropertyDescriptor(
    HTMLElement.prototype,
    'getAnimations'
  )
  Object.defineProperty(HTMLElement.prototype, 'getAnimations', {
    configurable: true,
    value: () => [],
  })
  return () => {
    if (previous) {
      Object.defineProperty(HTMLElement.prototype, 'getAnimations', previous)
    } else Reflect.deleteProperty(HTMLElement.prototype, 'getAnimations')
  }
})
afterEach(() => {
  cleanup()
  localStorage.clear()
  clients.splice(0).forEach((c) => c.clear())
  useAuthStore.setState(initial)
  vi.restoreAllMocks()
})

function TagDialog() {
  const { open, setOpen } = useChannels()
  return (
    <EditTagDialog
      open={open === 'edit-tag'}
      onOpenChange={() => setOpen(null)}
    />
  )
}

async function mount(
  path: string,
  role: number = ROLE.SUPER_ADMIN,
  legacyNode = false
) {
  useAuthStore.setState({
    auth: { ...initial.auth, user: { id: 1, username: 'tester', role } },
  })
  const get = vi
    .spyOn(api, 'get')
    .mockImplementation(async (url, config?: ApiRequestConfig) => {
      const owner = legacyNode ? undefined : config?.params?.owner_user_id
      const headers =
        owner === undefined ? {} : { 'x-channel-owner-id': String(owner) }
      if (url === '/api/channel/owners') {
        return { data: { success: true, data: suppliers } }
      }
      if (url === '/api/channel/tag/models') {
        return {
          headers,
          data: { success: true, data: `model-${String(owner)}` },
        }
      }
      if (url === '/api/channel' || url === '/api/channel/search') {
        const items = [0, 12, 13]
          .filter((id) => owner === undefined || owner === id)
          .map((id) =>
            channelSchema.parse({
              id: 100 + id,
              type: 1,
              status: id === 12 ? 2 : 1,
              key: '',
              name: `channel-${id}`,
              tag: 'T6',
              owner_user_id: id,
              owner_username: suppliers.find((x) => x.id === id)?.username,
              platform_blocked: id === 12,
              created_time: 0,
              test_time: 0,
              response_time: 0,
              balance_updated_time: 0,
              weight: 10,
              priority: 1,
            })
          )
        return {
          headers,
          data: {
            success: true,
            data: {
              items,
              total: items.length,
              type_counts: { 1: items.length },
            },
          },
        }
      }
      return { data: { success: true, data: [] } }
    })
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const page = createRoute({
    getParentRoute: () => auth,
    path: 'channels/',
    validateSearch: (search) => search as { owner_user_id?: number },
    component: () => {
      const { owner_user_id } = page.useSearch()
      return (
        <ChannelsProvider ownerUserId={owner_user_id}>
          <ChannelsPrimaryButtons />
          <ChannelsTable />
          <TagDialog />
        </ChannelsProvider>
      )
    },
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([page])]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return { get, post, put, user: userEvent.setup(), router }
}

it('ordinary administrator keeps the original channel list without supplier metadata or filter requests', async () => {
  const { get } = await mount('/channels/', ROLE.ADMIN)
  await screen.findByText('channel-12')
  expect(
    screen.queryByRole('combobox', { name: 'Channel supplier' })
  ).not.toBeInTheDocument()
  expect(screen.queryByText(/Alpha/)).not.toBeInTheDocument()
  expect(screen.queryByText('Disabled by platform')).not.toBeInTheDocument()
  expect(get.mock.calls.some(([url]) => url === '/api/channel/owners')).toBe(
    false
  )
})

it.each(['table', 'card'])(
  'shows owner and platform stop in %s, clearing the previous selection when switching to unassigned',
  async (view) => {
    localStorage.setItem('channels:view-mode', view)
    const { get, user } = await mount('/channels/?owner_user_id=12')
    expect(await screen.findByText('channel-12')).toBeVisible()
    expect(screen.queryByText('channel-13')).toBeNull()
    expect(screen.getByText(/Alpha/)).toBeVisible()
    expect(screen.getByText('Disabled by platform')).toBeVisible()
    await user.click(screen.getByRole('switch', { name: 'Batch Operations' }))
    await user.click(screen.getByRole('checkbox', { name: 'Select row' }))
    await user.click(screen.getByRole('button', { name: 'Channel supplier' }))
    await user.click(
      await screen.findByRole('option', { name: 'Platform / unassigned' })
    )
    expect(await screen.findByText('channel-0')).toBeVisible()
    expect(screen.queryByText('channel-12')).toBeNull()
    expect(
      screen.getByRole('checkbox', { name: 'Select row' })
    ).not.toBeChecked()
    expect(get).toHaveBeenCalledWith(
      '/api/channel',
      expect.objectContaining({
        params: expect.objectContaining({ owner_user_id: 0, p: 1 }),
      })
    )
  }
)

it('tag search and disable carry the same owner even when unassigned is selected', async () => {
  localStorage.setItem('enable-tag-mode', 'true')
  const { user, get, post } = await mount(
    '/channels/?owner_user_id=0&filter=channel'
  )
  await screen.findByText(/Tag：T6/)
  expect(get).toHaveBeenCalledWith(
    '/api/channel/search',
    expect.objectContaining({
      params: expect.objectContaining({ owner_user_id: 0, tag_mode: true }),
    })
  )
  await user.click(screen.getByRole('button', { name: 'Open menu' }))
  await user.click(await screen.findByText('Disable All'))
  const dialog = await screen.findByRole('alertdialog')
  expect(dialog).toHaveTextContent('Platform / unassigned')
  expect(post).not.toHaveBeenCalled()
  await user.click(within(dialog).getByRole('button', { name: 'Disable All' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/tag/disabled',
      { scoped_tag: 'T6' },
      expect.objectContaining({ params: { owner_user_id: 0 } })
    )
  )
})

it('closes the old tag editor on URL owner change and fetches the next supplier’s models', async () => {
  localStorage.setItem('enable-tag-mode', 'true')
  const { user, router, get, put } = await mount('/channels/?owner_user_id=12')
  await user.click(await screen.findByRole('button', { name: 'Edit Tag' }))
  await screen.findByText(/model-12 ×/)
  await router.navigate({ to: '/channels', search: { owner_user_id: 13 } })
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await user.click(await screen.findByRole('button', { name: 'Edit Tag' }))
  expect(await screen.findByText(/model-13 ×/)).toBeVisible()
  expect(screen.queryByText(/model-12 ×/)).toBeNull()
  expect(get).toHaveBeenCalledWith('/api/channel/tag/models', {
    params: { tag: 'T6', owner_user_id: 13 },
  })
  const name = screen.getByDisplayValue('T6')
  await user.type(name, '-renamed')
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(put).toHaveBeenCalledWith(
      '/api/channel/tag',
      { scoped_tag: 'T6', new_tag: 'T6-renamed' },
      expect.objectContaining({ params: { owner_user_id: 13 } })
    )
  )
})

it('never renders rows if a legacy node ignores the requested owner', async () => {
  const { user, post, put } = await mount(
    '/channels/?owner_user_id=12',
    ROLE.SUPER_ADMIN,
    true
  )
  expect(
    await screen.findByText('Failed to fetch channels. Please try again later')
  ).toBeVisible()
  expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled()
  expect(screen.queryByText('No Channels Found')).toBeNull()
  expect(screen.queryByText('channel-13')).toBeNull()
  expect(screen.queryByText('channel-12')).toBeNull()
  await user.click(screen.getByRole('button', { name: 'Reset' }))
  expect(await screen.findByText('channel-13')).toBeVisible()
  expect(screen.getByText('channel-12')).toBeVisible()
  expect(post).not.toHaveBeenCalled()
  expect(put).not.toHaveBeenCalled()
})

it('includes the owner on explicit ID batch tagging', async () => {
  const { user, post } = await mount('/channels/?owner_user_id=13')
  await screen.findByText('channel-13')
  await user.click(screen.getByRole('switch', { name: 'Batch Operations' }))
  await user.click(screen.getByRole('checkbox', { name: 'Select row' }))
  await user.click(
    await screen.findByRole('button', { name: 'Set tag for selected channels' })
  )
  const dialog = await screen.findByRole('dialog')
  await user.type(within(dialog).getByLabelText('Tag'), 'T7')
  await user.click(within(dialog).getByRole('button', { name: 'Set Tag' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/batch/tag',
      { ids: [113], tag: 'T7' },
      expect.objectContaining({ params: { owner_user_id: 13 } })
    )
  )
})

it('confirms all-owner tag changes explicitly and preserves the global wire format', async () => {
  localStorage.setItem('enable-tag-mode', 'true')
  const { user, post } = await mount('/channels')
  await screen.findByText('Multiple channel suppliers')
  await user.click(screen.getByRole('button', { name: 'Open menu' }))
  await user.click(await screen.findByText('Enable All'))
  const dialog = await screen.findByRole('alertdialog')
  expect(dialog).toHaveTextContent('across all owners')
  await user.click(within(dialog).getByRole('button', { name: 'Enable All' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/tag/enabled',
      { tag: 'T6' },
      expect.anything()
    )
  )
  expect(post.mock.calls[0][2]).not.toHaveProperty('params')
})

it.each([
  ['priority', 0, 2],
  ['weight', 1, 11],
] as const)(
  'scopes an inline tag %s edit to the selected supplier',
  async (field, index, value) => {
    localStorage.setItem('enable-tag-mode', 'true')
    const { user, put } = await mount('/channels/?owner_user_id=13')
    await screen.findByText(/Tag：T6/)
    await user.click(
      screen.getAllByRole('button', { name: 'Increment' })[index]
    )
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent('#13')
    expect(put).not.toHaveBeenCalled()
    await user.click(within(dialog).getByRole('button', { name: 'Update' }))
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith(
        '/api/channel/tag',
        { scoped_tag: 'T6', [field]: value },
        expect.objectContaining({ params: { owner_user_id: 13 } })
      )
    )
  }
)

it('binds selected status changes to the displayed supplier', async () => {
  const { user, post } = await mount('/channels/?owner_user_id=13')
  await screen.findByText('channel-13')
  await user.click(screen.getByRole('switch', { name: 'Batch Operations' }))
  await user.click(screen.getByRole('checkbox', { name: 'Select row' }))
  await user.click(
    await screen.findByRole('button', { name: 'Disable selected channels' })
  )
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/channel/status/batch',
      { scoped_ids: [113], status: 2 },
      expect.objectContaining({ params: { owner_user_id: 13 } })
    )
  )
})

it('only edits the selected expanded tag child and locks weights while it is hidden', async () => {
  localStorage.setItem('enable-tag-mode', 'true')
  localStorage.setItem('channels:view-mode', 'table')
  const { user, post } = await mount('/channels/')
  await screen.findByText(/Tag：T6/)
  await user.click(screen.getByRole('switch', { name: 'Batch Operations' }))
  const expand = () => {
    const cell = screen.getByText(/Tag：T6/).closest('td')
    if (!cell) throw new Error('Missing tag cell')
    return within(cell).getByRole('button')
  }
  await user.click(expand())
  const child = await screen.findByText('channel-13')
  const row = child.closest('tr')
  if (!row) throw new Error('Missing channel row')
  await user.click(within(row).getByRole('checkbox', { name: 'Select row' }))
  expect(screen.getByRole('button', { name: 'Batch weights' })).toBeEnabled()
  await user.click(expand())
  expect(screen.getByRole('button', { name: 'Batch weights' })).toBeDisabled()
  expect(screen.getByRole('button', { name: 'Batch weights' })).toHaveAttribute(
    'title',
    'Some selected channels are hidden. Expand the tag or reselect visible channels.'
  )
  await user.click(expand())
  await user.click(
    screen.getByRole('button', { name: 'Disable selected channels' })
  )
  await waitFor(() =>
    expect(post.mock.calls[0]?.[1]).toEqual({ ids: [113], status: 2 })
  )
})
