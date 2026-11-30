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
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { useSidebarData } from '@/hooks/use-sidebar-data'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { OwnedChannels } from '..'

const channel = {
  id: 27,
  name: 'Partner Relay',
  type: 1,
  status: 1,
  models: 'example-model',
  remark: '',
}

function page(items: unknown[]) {
  return {
    data: {
      success: true,
      data: { items, page: 1, page_size: 20, total: items.length },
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
    expect(links.some((item) => item.url === '/my-channels')).toBe(visible)
  }
)

test('creating a channel sends only its name and credentials to the owned-channel endpoint', async () => {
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
  await user.type(create.getByRole('textbox', { name: 'Name' }), 'New Relay')
  await user.type(
    create.getByRole('textbox', { name: 'API Key' }),
    'test-credential'
  )
  await user.click(create.getByRole('button', { name: 'Create' }))

  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/owned-channel/', {
      name: 'New Relay',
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
    if (url === '/api/owned-channel/') return page([channel])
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
  await user.click(manager.getByRole('button', { name: 'Save' }))
  const confirm = within(await screen.findByRole('alertdialog'))
  expect(patch).not.toHaveBeenCalled()
  await user.click(confirm.getByRole('button', { name: 'Replace' }))

  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith('/api/owned-channel/27/keys', {
      action: 'replace',
      keys: 'replacement-credential',
    })
  )
  await waitFor(() =>
    expect(manager.getByRole('textbox', { name: 'API Key' })).toHaveValue('')
  )
})

test('usage filters query the selected channel and display its per-model charges', async () => {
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
  expect(logs.getByRole('columnheader', { name: 'Cost' })).toBeInTheDocument()
  await user.type(
    logs.getByRole('textbox', { name: 'Model Name' }),
    'relay-model'
  )
  await user.click(logs.getByRole('button', { name: 'Apply Filters' }))
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith('/api/owned-channel/27/consumption', {
      params: expect.objectContaining({ model_name: 'relay-model', p: 1 }),
    })
  )
})
