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
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { SupplierJobs } from '../components/supplier-jobs'

const owner = 8
beforeEach(() => {
  useAuthStore
    .getState()
    .auth.setUser({ id: owner, username: 'supplier', role: ROLE.CHANNEL_ADMIN })
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
  sessionStorage.clear()
  useAuthStore.getState().auth.reset()
})

async function openPanel() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const user = userEvent.setup()
  const view = render(
    <QueryClientProvider client={client}>
      <SupplierJobs />
    </QueryClientProvider>
  )
  await user.click(screen.getByRole('button', { name: /Channel tasks/ }))
  return { client, user, unmount: view.unmount }
}

const testPath = '/api/owned-channel/test'
const balancePath = '/api/owned-channel/update_balance'
const taskId = 'systask_1'
function response(data: unknown) {
  return { data: { success: true, data } }
}
function startButton(name: string) {
  return within(screen.getByRole('region', { name })).getByRole('button', {
    name: 'Start',
  })
}
async function confirm(user: ReturnType<typeof userEvent.setup>) {
  const modal = await screen.findByRole('alertdialog')
  await user.click(within(modal).getByRole('button', { name: 'Continue' }))
}

test('opening, canceling and closing the task panel never tests channels or starts a balance update', async () => {
  const post = vi.spyOn(api, 'post')
  const get = vi.spyOn(api, 'get')
  const { user } = await openPanel()
  expect(screen.getByText(/outside the current filters/)).toBeVisible()
  for (const title of ['Test All Channels', 'Update All Balances']) {
    await user.click(startButton(title))
    const modal = await screen.findByRole('alertdialog')
    expect(modal).toHaveTextContent(
      title === 'Test All Channels' ? /charges/ : /Unsupported channels/
    )
    await user.click(within(modal).getByRole('button', { name: 'Cancel' }))
  }
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
  expect(post).not.toHaveBeenCalled()
  expect(get).not.toHaveBeenCalled()
})

test('a test job keeps its progress when the dialog is closed, then refreshes only the current owner list', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue(response({ task_id: taskId, status: 'pending' }))
  const state = {
    total: 10,
    processed: 3,
    progress: 30,
    succeeded: 2,
    failed: 1,
    skipped: 0,
    queried: 3,
  }
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue(response({ task_id: taskId, status: 'running', state }))
  const { client, user } = await openPanel()
  client.setQueryData(['owned-channels', owner], {})
  client.setQueryData(['owned-channels', 99], {})
  await user.click(startButton('Test All Channels'))
  await confirm(user)
  expect(
    await screen.findByRole('progressbar', { name: 'Test All Channels' })
  ).toHaveAttribute('aria-valuenow', '30')
  expect(startButton('Test All Channels')).toBeDisabled()
  expect(screen.getByText('2 succeeded, 1 failed, 0 skipped')).toBeVisible()
  expect(post.mock.calls[0][0]).toBe(testPath)
  expect(get.mock.calls[0][0]).toBe(`${testPath}/task/${taskId}`)
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )
  get.mockResolvedValue(
    response({
      task_id: taskId,
      status: 'succeeded',
      state: { total: 10, processed: 10, progress: 100 },
      result: {
        succeeded: 7,
        queried: 8,
        failed: 1,
        skipped: 2,
        failed_ids: [73],
        skipped_ids: [44, 45],
        truncated: true,
        reasons: { rate_limit: 1, budget_exhausted: 1, deleted: 1 },
        checks: { total: 14, succeeded: 9, failed: 2, skipped: 3 },
      },
    })
  )
  await act(async () => {
    await vi.advanceTimersByTimeAsync(2000)
  })
  await waitFor(() =>
    expect(client.getQueryState(['owned-channels', owner])?.isInvalidated).toBe(
      true
    )
  )
  expect(client.getQueryState(['owned-channels', 99])?.isInvalidated).toBe(
    false
  )
  await user.click(screen.getByRole('button', { name: /Channel tasks/ }))
  expect(screen.getByText('7 succeeded, 1 failed, 2 skipped')).toBeVisible()
  expect(
    screen.getByText(/Requests · 9 succeeded, 2 failed, 3 skipped/)
  ).toBeVisible()
  expect(screen.getByText(/#73/)).toBeVisible()
  expect(screen.getByText(/#44, #45/)).toBeVisible()
  expect(screen.getByText(/Upstream rate limit/)).toBeVisible()
  expect(screen.getByText('Channel deleted · 1')).toBeVisible()
  expect(
    screen.getByText(/Connectivity test request limit reached/)
  ).toBeVisible()
  expect(screen.getByText(/first 256/)).toBeVisible()
  expect(startButton('Test All Channels')).toBeEnabled()
  await act(async () => {
    await vi.advanceTimersByTimeAsync(6000)
  })
  expect(get).toHaveBeenCalledTimes(2)
  expect(post).toHaveBeenCalledTimes(1)
})

test('a 409 with an existing test id follows its progress and reports a failed task without another POST', async () => {
  const post = vi.spyOn(api, 'post').mockRejectedValue({
    isAxiosError: true,
    response: {
      status: 409,
      data: {
        success: false,
        data: {
          task_id: taskId,
          status: 'running',
          type: 'supplier_channel_test',
        },
      },
    },
  })
  const get = vi.spyOn(api, 'get').mockResolvedValue(
    response({
      task_id: taskId,
      status: 'failed',
      error: 'Failed to update channel',
    })
  )
  const { user } = await openPanel()
  await user.click(startButton('Test All Channels'))
  await confirm(user)
  expect(await screen.findByText('Failed to update channel')).toBeVisible()
  expect(get.mock.calls[0][0]).toBe(`${testPath}/task/${taskId}`)
  expect(post).toHaveBeenCalledTimes(1)
  expect(startButton('Test All Channels')).toBeEnabled()
  expect(sessionStorage.getItem(`owned-channel:task:${owner}:test`)).toBeNull()
})

test('balance progress retry follows the existing task and supports a legacy result without succeeded or skipped counts', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue(
      response({ started: false, task_id: taskId, status: 'running' })
    )
  const get = vi
    .spyOn(api, 'get')
    .mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValue(
      response({
        task_id: taskId,
        status: 'succeeded',
        result: {
          queried: 5,
          failed: 2,
          failed_ids: [7, 24],
          truncated: false,
        },
      })
    )
  const { user } = await openPanel()
  await user.click(startButton('Update All Balances'))
  await confirm(user)
  expect(await screen.findByText(/Progress unavailable/)).toBeVisible()
  expect(startButton('Update All Balances')).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Retry' }))
  expect(
    await screen.findByText('3 succeeded, 2 failed, 0 skipped')
  ).toBeVisible()
  expect(screen.getByText(/#7, #24/)).toBeVisible()
  expect(post.mock.calls[0][0]).toBe(balancePath)
  expect(post).toHaveBeenCalledTimes(1)
  expect(get.mock.calls.map((row) => row[0])).toEqual([
    `${balancePath}/task/${taskId}`,
    `${balancePath}/task/${taskId}`,
  ])
})

test('a different signed-in owner cannot see the previous progress or trigger its polling', async () => {
  vi.spyOn(api, 'post').mockResolvedValue(
    response({ task_id: taskId, status: 'pending' })
  )
  const get = vi.spyOn(api, 'get').mockResolvedValue(
    response({
      task_id: taskId,
      status: 'running',
      state: { progress: 50, processed: 1, total: 2 },
    })
  )
  const { client, user } = await openPanel()
  await user.click(startButton('Update All Balances'))
  await confirm(user)
  expect(await screen.findByRole('progressbar')).toHaveAttribute(
    'aria-valuenow',
    '50'
  )
  act(() =>
    useAuthStore
      .getState()
      .auth.setUser({ id: 77, username: 'different', role: ROLE.CHANNEL_ADMIN })
  )
  await user.click(screen.getByRole('button', { name: /Channel tasks/ }))
  await act(async () => {
    await client.refetchQueries({ type: 'active' })
  })
  expect(screen.queryByRole('progressbar')).not.toBeInTheDocument()
  expect(startButton('Update All Balances')).toBeEnabled()
  expect(get).toHaveBeenCalledTimes(1)
})

test('a completed browser balance task distinguishes unsupported channels from failed queries', async () => {
  vi.spyOn(api, 'post').mockResolvedValue(
    response({ started: true, task_id: taskId, status: 'pending' })
  )
  vi.spyOn(api, 'get').mockResolvedValue(
    response({
      task_id: taskId,
      status: 'succeeded',
      result: {
        queried: 0,
        failed: 0,
        succeeded: 0,
        skipped: 2,
        skipped_ids: [9, 12],
        reasons: { unsupported: 2 },
      },
    })
  )
  const { user } = await openPanel()
  await user.click(startButton('Update All Balances'))
  await confirm(user)
  expect(
    await screen.findByText('0 succeeded, 0 failed, 2 skipped')
  ).toBeVisible()
  expect(screen.getByText(/Unsupported operation/)).toBeVisible()
  expect(screen.getByText(/#9, #12/)).toBeVisible()
  expect(startButton('Update All Balances')).toBeEnabled()
})

test('a mismatched task response never displays the other task results or retries the launch', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue(response({ task_id: taskId, status: 'pending' }))
  vi.spyOn(api, 'get').mockResolvedValue(
    response({
      task_id: 'wrong',
      status: 'succeeded',
      result: {
        queried: 1,
        failed: 1,
        failed_ids: [4738],
      },
    })
  )
  const { user } = await openPanel()
  await user.click(startButton('Test All Channels'))
  await confirm(user)
  expect(await screen.findByText('Unavailable')).toBeVisible()
  expect(startButton('Test All Channels')).toBeEnabled()
  expect(sessionStorage.getItem(`owned-channel:task:${owner}:test`)).toBeNull()
  expect(screen.queryByText(/#4738/)).not.toBeInTheDocument()
  expect(post).toHaveBeenCalledTimes(1)
})

test.each([400, 403])(
  'a %s poll clears the invalid task without a duplicate launch',
  async (status) => {
    const key = `owned-channel:task:${owner}:test`
    sessionStorage.setItem(key, taskId)
    vi.spyOn(api, 'get').mockRejectedValue({ response: { status } })
    const post = vi.spyOn(api, 'post')
    await openPanel()
    expect(await screen.findByText('Unavailable')).toBeVisible()
    expect(startButton('Test All Channels')).toBeEnabled()
    expect(sessionStorage.getItem(key)).toBeNull()
    expect(post).not.toHaveBeenCalled()
  }
)

test('ignoring a transient poll failure forgets only that task without a POST', async () => {
  const key = `owned-channel:task:${owner}:test`
  const other = `owned-channel:task:${owner}:update_balance`
  sessionStorage.setItem(key, taskId)
  sessionStorage.setItem(other, 'second')
  vi.spyOn(api, 'get').mockRejectedValue({ response: { status: 503 } })
  const post = vi.spyOn(api, 'post')
  const { user } = await openPanel()
  const card = within(screen.getByRole('region', { name: 'Test All Channels' }))
  expect(startButton('Test All Channels')).toBeDisabled()
  await user.click(await card.findByRole('button', { name: 'Ignore' }))
  expect(startButton('Test All Channels')).toBeEnabled()
  expect(sessionStorage.getItem(key)).toBeNull()
  expect(sessionStorage.getItem(other)).toBe('second')
  expect(post).not.toHaveBeenCalled()
})

test('reloading the page resumes only pending task IDs with GET and clears each one independently', async () => {
  const testKey = `owned-channel:task:${owner}:test`
  const balanceKey = `owned-channel:task:${owner}:update_balance`
  const balanceId = 'systask_2'
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValueOnce(response({ task_id: taskId, status: 'pending' }))
    .mockResolvedValueOnce(response({ task_id: balanceId, status: 'running' }))
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) =>
    response({
      task_id: url.endsWith(taskId) ? taskId : balanceId,
      status: 'running',
      state: { total: 5, processed: 2, progress: 40 },
    })
  )
  const first = await openPanel()
  for (const name of ['Test All Channels', 'Update All Balances']) {
    await first.user.click(startButton(name))
    await confirm(first.user)
    expect(await screen.findByRole('progressbar', { name })).toBeVisible()
  }
  expect(sessionStorage.getItem(testKey)).toBe(taskId)
  expect(sessionStorage.getItem(balanceKey)).toBe(balanceId)
  first.unmount()
  get.mockClear().mockImplementation(async (url) =>
    response(
      url.endsWith(taskId)
        ? {
            task_id: taskId,
            status: 'succeeded',
            result: { queried: 5, failed: 0 },
          }
        : {
            task_id: balanceId,
            status: 'running',
            state: { total: 5, processed: 4, progress: 80 },
          }
    )
  )
  await openPanel()
  expect(
    await screen.findByText('5 succeeded, 0 failed, 0 skipped')
  ).toBeVisible()
  expect(
    await screen.findByRole('progressbar', { name: 'Update All Balances' })
  ).toHaveAttribute('aria-valuenow', '80')
  expect(get.mock.calls.map(([url]) => url)).toEqual([
    `${testPath}/task/${taskId}`,
    `${balancePath}/task/${balanceId}`,
  ])
  expect(post).toHaveBeenCalledTimes(2)
  expect(sessionStorage.getItem(testKey)).toBeNull()
  expect(sessionStorage.getItem(balanceKey)).toBe(balanceId)
})

test('a missing task is forgotten and malformed or unrelated task IDs never trigger requests', async () => {
  const key = `owned-channel:task:${owner}:test`
  sessionStorage.setItem(key, taskId)
  sessionStorage.setItem(
    `owned-channel:task:${owner}:update_balance`,
    '../../other'
  )
  sessionStorage.setItem('owned-channel:task:99:test', 'systask_99')
  const post = vi.spyOn(api, 'post')
  const get = vi
    .spyOn(api, 'get')
    .mockRejectedValue({ response: { status: 404 } })
  const first = await openPanel()
  await waitFor(() => expect(sessionStorage.getItem(key)).toBeNull())
  expect(startButton('Test All Channels')).toBeEnabled()
  first.unmount()
  await openPanel()
  expect(get.mock.calls.map(([url]) => url)).toEqual([
    `${testPath}/task/${taskId}`,
  ])
  expect(sessionStorage.getItem('owned-channel:task:99:test')).toBe(
    'systask_99'
  )
  expect(post).not.toHaveBeenCalled()
})

test('blocked tab storage falls back to in-memory task tracking', async () => {
  const denied = () => {
    throw new Error('storage denied')
  }
  vi.stubGlobal('sessionStorage', {
    getItem: denied,
    setItem: denied,
    removeItem: denied,
  })
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue(response({ task_id: taskId, status: 'pending' }))
  vi.spyOn(api, 'get').mockResolvedValue(
    response({
      task_id: taskId,
      status: 'succeeded',
      result: { queried: 5, failed: 0 },
    })
  )
  const { user } = await openPanel()
  await user.click(startButton('Test All Channels'))
  await confirm(user)
  expect(
    await screen.findByText('5 succeeded, 0 failed, 0 skipped')
  ).toBeVisible()
  expect(post).toHaveBeenCalledTimes(1)
})
