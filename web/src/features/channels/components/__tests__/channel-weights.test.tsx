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
  flexRender,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { aggregateChannelsByTag } from '../../lib/channel-utils'
import { channelSchema, type Channel } from '../../types'
import { useChannelsColumns } from '../channels-columns'
import { ChannelsProvider } from '../channels-provider'
import { WeightButton } from '../weights/dialog'

const i18n = createInstance()
await i18n.init({
  lng: 'en',
  resources: { en: { translation: {} } },
  initAsync: false,
})
const original = useAuthStore.getState()
const client = new QueryClient()
const base = '/api/channel/weights'

afterEach(() => {
  cleanup()
  client.clear()
  useAuthStore.setState(original)
  vi.restoreAllMocks()
})

function setup(
  role: number = ROLE.SUPER_ADMIN,
  checked: number[] = [],
  owner?: string
) {
  useAuthStore.setState({
    auth: { ...original.auth, user: { id: 1, username: 'tester', role } },
  })
  const changes = [{ id: 1, previous: 1, weight: 10 }]
  const source = {
    revision: 'r1',
    memory_cache: true,
    items: [1, 2, 3, 4, 5, 6].map((id) => ({
      id,
      name: `test-${id}`,
      type: 1,
      priority: 1,
      group: 'A',
      models: 'M',
      owner_user_id: [2, 6].includes(id) ? 9 : 0,
      weight: id >= 5 ? 0 : 1,
      protected: id === 4,
      status: id === 3 ? 2 : 1,
      routable: id !== 3,
    })),
    history: [
      {
        event_id: 'e1',
        username: 'tester',
        created_at: 1,
        operation: 'multiply',
        value: '10',
        changes,
      },
    ],
  }
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: source } })
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { revision: 'r1', changes, skipped: [], preview_token: 'p1' },
    },
  })
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <WeightButton
          page={[1, 3, 4, 5, 6]}
          checked={checked}
          initial={owner ? { owner } : {}}
        />
      </QueryClientProvider>
    </I18nextProvider>
  )
  return { user: userEvent.setup(), get, post }
}

it.each([ROLE.USER, ROLE.CHANNEL_ADMIN, ROLE.ADMIN])(
  'does not expose batch edits for role %s',
  (role) => {
    const { get } = setup(role)
    expect(screen.queryByText('Batch weights')).toBeNull()
    expect(get).not.toHaveBeenCalled()
  }
)

function TagWeightCellFixture(props: { channels: Channel[] }) {
  const table = useReactTable({
    data: aggregateChannelsByTag(props.channels),
    columns: useChannelsColumns({ enableSelection: false }),
    getCoreRowModel: getCoreRowModel(),
  })
  const cell = table
    .getRowModel()
    .rows[0]?.getAllCells()
    .find((item) => item.column.id === 'weight')
  return cell ? flexRender(cell.column.columnDef.cell, cell.getContext()) : null
}

it('keeps the confirmed legacy tag weight edit available to an ordinary admin', async () => {
  useAuthStore.setState({
    auth: {
      ...original.auth,
      user: { id: 2, username: 'admin', role: ROLE.ADMIN },
    },
  })
  const user = userEvent.setup()
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  const channels = [1, 2].map((id) =>
    channelSchema.parse({
      id,
      type: 1,
      key: '',
      status: 1,
      name: `test-${id}`,
      tag: 'legacy-tag',
      weight: 1,
      created_time: 1,
      test_time: 0,
      response_time: 0,
      balance_updated_time: 0,
    })
  )
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <ChannelsProvider>
          <TagWeightCellFixture channels={channels} />
        </ChannelsProvider>
      </QueryClientProvider>
    </I18nextProvider>
  )
  await user.click(screen.getByRole('button', { name: 'Decrement' }))
  expect(await screen.findByRole('alertdialog')).toHaveTextContent('legacy-tag')
  expect(put).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: 'Update' }))
  expect(put).toHaveBeenCalledWith(
    '/api/channel/tag',
    { tag: 'legacy-tag', weight: 0 },
    expect.anything()
  )
})

it('previews the current page, excludes protected/disabled/zero weights, and binds confirmation to the preview', async () => {
  const { user, post, get } = setup()
  expect(get).not.toHaveBeenCalled()
  await user.click(screen.getByText('Batch weights'))
  await user.click(await screen.findByText('×10'))
  expect(post).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: /^Preview/ }))
  const save = await screen.findByText('Apply changes')
  const request = {
    operation: 'multiply',
    ids: [1],
    revision: 'r1',
    value: '10',
    include_disabled: false,
    include_zero: false,
  }
  expect(post.mock.calls).toEqual([[`${base}/preview`, request]])
  await user.click(save)
  await waitFor(() =>
    expect(post.mock.calls[1]).toEqual([
      `${base}/apply`,
      { ...request, preview_token: 'p1' },
    ])
  )
})

it('only previews individually edited checked IDs and refuses invalid values', async () => {
  const { user, post } = setup(ROLE.SUPER_ADMIN, [1, 2])
  await user.click(screen.getByText('Batch weights'))
  await user.selectOptions(await screen.findByLabelText('Operation'), 'custom')
  const input = screen.getByLabelText('New weight #2')
  await user.clear(input)
  await user.type(input, '0')
  expect(
    screen.getByRole('button', { name: /^Preview/ }).hasAttribute('disabled')
  ).toBe(true)
  await user.clear(input)
  await user.type(input, '7')
  await user.click(screen.getByRole('button', { name: /^Preview/ }))
  await screen.findByText('Apply changes')
  expect(post.mock.calls[0]).toEqual([
    `${base}/preview`,
    {
      operation: 'custom',
      revision: 'r1',
      include_disabled: false,
      include_zero: false,
      custom: [{ id: 2, weight: 7 }],
    },
  ])
})

it('requires preview and a separate confirmation for undo', async () => {
  const { user, post } = setup()
  await user.click(screen.getByText('Batch weights'))
  await user.click(await screen.findByText('History'))
  await user.click(await screen.findByText('Preview undo'))
  const confirm = await screen.findByText('Confirm undo')
  const request = { operation: 'undo', revision: 'r1', undo_of: 'e1' }
  expect(post.mock.calls).toEqual([[`${base}/preview`, request]])
  await user.click(confirm)
  await waitFor(() =>
    expect(post.mock.calls[1]).toEqual([
      `${base}/apply`,
      { ...request, preview_token: 'p1' },
    ])
  )
})

it('never applies a stale plan or silently retries after a conflicting update', async () => {
  const { user, post, get } = setup()
  await user.click(screen.getByText('Batch weights'))
  await user.click(await screen.findByText('×2'))
  await user.click(screen.getByRole('button', { name: /^Preview/ }))
  const save = await screen.findByText('Apply changes')
  post.mockRejectedValueOnce(
    new Error('Channel weights changed. Refresh and try again.')
  )
  await user.click(save)
  await user.click(await screen.findByText('Reload'))
  await screen.findByText('×2')
  expect(get).toHaveBeenCalledTimes(2)
  expect(post).toHaveBeenCalledTimes(2)
  expect(screen.queryByText('Apply changes')).toBeNull()
})
it('previews all pages only by explicit choice, protects supplier zeros and excludes recovery channels', async () => {
  const { user, post } = setup()
  await user.click(screen.getByText('Batch weights'))
  await user.selectOptions(await screen.findByLabelText('Scope'), 'all')
  await user.selectOptions(screen.getByLabelText('Status'), 'all')
  await user.click(screen.getByText('Keep zero weights unchanged'))
  await user.selectOptions(screen.getByLabelText('Operation'), 'set')
  await user.type(screen.getByLabelText('Value'), '8')
  await user.click(screen.getByRole('button', { name: /^Preview/ }))
  await screen.findByText('Apply changes')
  expect(post.mock.calls[0]).toEqual([
    `${base}/preview`,
    {
      operation: 'set',
      ids: [1, 2, 3, 5],
      revision: 'r1',
      value: '8',
      include_disabled: true,
      include_zero: true,
    },
  ])
})
it('disables confirmation for an empty preview', async () => {
  const { user, post } = setup()
  post.mockResolvedValueOnce({
    data: { success: true, data: { revision: 'r1', changes: [], skipped: [] } },
  })
  await user.click(screen.getByText('Batch weights'))
  await user.click(await screen.findByText('×5'))
  await user.click(screen.getByRole('button', { name: /^Preview/ }))
  await screen.findByText('No changes')
  expect(screen.getByText('Apply changes').hasAttribute('disabled')).toBe(true)
  await user.click(screen.getByText('Back'))
  expect(screen.getByDisplayValue('5')).toBeDefined()
  expect(post).toHaveBeenCalledTimes(1)
})

it.each([
  ['0', 1],
  ['9', 2],
] as const)(
  'keeps owner %s fixed across all pages and filter resets',
  async (owner, id) => {
    const { user, post } = setup(ROLE.SUPER_ADMIN, [], owner)
    await user.click(screen.getByText('Batch weights'))
    await user.selectOptions(await screen.findByLabelText('Scope'), 'all')
    await user.click(screen.getByText('Reset filters'))
    const input = screen.getByLabelText('Owner ID')
    expect(input).toHaveValue(owner)
    expect(input).toBeDisabled()
    expect(screen.queryByText('History')).toBeNull()
    await user.click(screen.getByText('×10'))
    await user.click(screen.getByRole('button', { name: /^Preview/ }))
    await screen.findByText('Apply changes')
    expect(post).toHaveBeenCalledWith(
      `${base}/preview`,
      expect.objectContaining({ ids: [id] })
    )
  }
)

it('rejects a stale checked ID instead of offering to multiply the page', async () => {
  const { user, post } = setup(ROLE.SUPER_ADMIN, [1, 999])
  await user.click(screen.getByText('Batch weights'))
  expect(
    await screen.findByText('Channel weights changed. Refresh and try again.')
  ).toBeVisible()
  expect(screen.queryByLabelText('Scope')).toBeNull()
  expect(post).not.toHaveBeenCalled()
})
