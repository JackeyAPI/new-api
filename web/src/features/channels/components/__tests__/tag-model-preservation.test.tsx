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
import { screen, render, fireEvent, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { test, vi, expect, beforeEach } from 'vitest'

import * as channelAPI from '../../api'
import { EditTagDialog } from '../dialogs/edit-tag-dialog'
import { TagBatchEditDialog } from '../dialogs/tag-batch-edit-dialog'

vi.mock('../channels-provider', () => ({
  useChannels: () => ({ currentTag: 'existing-tag' }),
}))
vi.mock('../../api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api')>()),
  getTagModels: vi.fn(async () => ({ success: true, data: 'astra,sol' })),
  getAllModels: vi.fn(async () => ({ success: true, data: [] })),
  getGroups: vi.fn(async () => ({ success: true, data: [] })),
  editTagChannels: vi.fn(async () => ({ success: true })),
}))
beforeEach(() => {
  vi.clearAllMocks()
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
function show(Modal: typeof EditTagDialog) {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <Modal open onOpenChange={vi.fn()} />
    </QueryClientProvider>
  )
}
test.each([
  { name: 'edit', Modal: EditTagDialog },
  { name: 'batch', Modal: TagBatchEditDialog },
])(
  'renaming a tag in $name never submits untouched example models',
  async ({ Modal }) => {
    show(Modal)
    const name = await screen.findByDisplayValue('existing-tag')
    if (Modal === TagBatchEditDialog) {
      await screen.findByDisplayValue('astra,sol')
    } else await screen.findByText(/sol ×/)
    fireEvent.change(name, { target: { value: 'renamed' } })
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() =>
      expect(channelAPI.editTagChannels).toHaveBeenCalledWith({
        tag: 'existing-tag',
        new_tag: 'renamed',
      })
    )
  }
)
test('batch dialog still submits intentional model changes', async () => {
  show(TagBatchEditDialog)
  const models = await screen.findByDisplayValue('astra,sol')
  fireEvent.change(models, { target: { value: 'astra' } })
  await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
  await waitFor(() =>
    expect(channelAPI.editTagChannels).toHaveBeenCalledWith({
      tag: 'existing-tag',
      models: 'astra',
    })
  )
})

test.each([
  ['single', EditTagDialog],
  ['batch', TagBatchEditDialog],
] as const)(
  'explicitly dissolves a tag without changing models (%s)',
  async (_name, Modal) => {
    show(Modal)
    const name = await screen.findByDisplayValue('existing-tag')
    fireEvent.change(name, { target: { value: '' } })
    await userEvent.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() =>
      expect(channelAPI.editTagChannels).toHaveBeenCalledWith({
        tag: 'existing-tag',
        new_tag: '',
      })
    )
  }
)
