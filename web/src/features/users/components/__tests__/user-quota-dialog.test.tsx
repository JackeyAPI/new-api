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
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { UserQuotaDialog } from '../user-quota-dialog'

function openDialog() {
  const onSuccess = vi.fn()
  render(
    <UserQuotaDialog
      open
      userId={7}
      currentQuota={500000}
      onOpenChange={vi.fn()}
      onSuccess={onSuccess}
    />
  )
  return { input: screen.getByRole('spinbutton'), onSuccess }
}

it('requires an explicit zero to clear the balance in override mode', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  const { input, onSuccess } = openDialog()
  await userEvent.click(screen.getByRole('button', { name: 'Override' }))
  const confirm = screen.getByRole('button', { name: 'Confirm' })
  expect(confirm).toBeDisabled()
  fireEvent.keyDown(input, { key: 'Enter' })
  expect(post).not.toHaveBeenCalled()

  await userEvent.type(input, '0')
  await userEvent.click(confirm)
  expect(post).toHaveBeenCalledWith('/api/user/manage', {
    id: 7,
    action: 'add_quota',
    mode: 'override',
    value: 0,
  })
  expect(onSuccess).toHaveBeenCalledOnce()
})

it('blocks overrides that round to zero or overflow the quota amount', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  const { input } = openDialog()
  await userEvent.click(screen.getByRole('button', { name: 'Override' }))
  for (const value of ['-0.000001', '1e308']) {
    fireEvent.change(input, { target: { value } })
    expect(screen.getByRole('button', { name: 'Confirm' })).toBeDisabled()
    fireEvent.keyDown(input, { key: 'Enter' })
  }
  expect(post).not.toHaveBeenCalled()
})

it('blocks repeated Enter and clicks while adding quota and allows retry after failure', async () => {
  let fail!: () => void
  const pending = new Promise<void>((resolve) => {
    fail = resolve
  })
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  post.mockImplementationOnce(async () => {
    await pending
    return { data: { success: false, message: 'Failed' } }
  })
  const { input, onSuccess } = openDialog()
  await userEvent.type(input, '1{Enter}{Enter}')
  const confirm = screen.getByRole('button', { name: 'Processing...' })
  expect(confirm).toBeDisabled()
  await userEvent.click(confirm)
  expect(post).toHaveBeenCalledOnce()
  expect(post).toHaveBeenCalledWith('/api/user/manage', {
    id: 7,
    action: 'add_quota',
    mode: 'add',
    value: 500000,
  })

  fail()
  await waitFor(() => expect(confirm).toBeEnabled())
  expect(onSuccess).not.toHaveBeenCalled()
  await userEvent.click(confirm)
  expect(post).toHaveBeenCalledTimes(2)
  expect(onSuccess).toHaveBeenCalledOnce()
})
