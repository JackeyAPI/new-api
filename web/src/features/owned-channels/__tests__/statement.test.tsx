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
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, test, vi } from 'vitest'

import * as csv from '@/features/usage-logs/lib/export'
import { api } from '@/lib/api'

import { StatementDialog } from '../components/statement-dialog'

test.each([false, true])(
  'complete UTC statement and CSV (platform=%s)',
  async (platform) => {
    const user = userEvent.setup()
    const lines = Array.from({ length: 22 }, (_, i) => ({
      day: '2024-02-01',
      model_name: i === 21 ? '=formula' : `model-${i}`,
      records: '10001',
      prompt_tokens: '9007199254740999',
      completion_tokens: '4',
      cache_read_tokens: '0',
      cache_creation_tokens: i === 0 ? null : '3',
    }))
    const get = vi
      .spyOn(api, 'get')
      .mockImplementation(async (_url, options) => ({
        data: {
          success: true,
          data: (options?.params as { cursor?: number } | undefined)?.cursor
            ? {
                items: [
                  {
                    ...lines[0],
                    prompt_tokens: '1',
                    cache_creation_tokens: '0',
                  },
                ],
                next: 0,
                until: 42,
              }
            : { items: lines, next: 41, until: 42 },
        },
      }))
    const download = vi.spyOn(csv, 'downloadCsv').mockImplementation(() => {})
    render(
      <QueryClientProvider client={new QueryClient()}>
        <StatementDialog
          channel={{ id: 7, name: 'Supplier' }}
          platform={platform}
          onClose={() => {}}
        />
      </QueryClientProvider>
    )
    fireEvent.change(screen.getByLabelText('Usage month (UTC)'), {
      target: { value: '2024-02' },
    })
    await screen.findByText('model-0')
    if (!platform) {
      for (const header of screen.getAllByRole('columnheader')) {
        expect(within(header).queryByRole('button')).toBeNull()
      }
    }
    expect(screen.queryByText('=formula')).toBeNull()
    await user.click(screen.getByRole('button', { name: 'Download CSV' }))
    await waitFor(() =>
      expect(get).toHaveBeenCalledWith(
        `/api/${platform ? 'channel' : 'owned-channel'}/7/statement`,
        expect.objectContaining({ params: { month: '2024-02' } })
      )
    )
    expect(download).toHaveBeenCalledOnce()
    const [filename, csvLines] = download.mock.calls[0]
    expect(filename).toBe('channel-7-2024-02-UTC.csv')
    expect(csvLines).toHaveLength(23)
    expect(csvLines[0]).not.toContain('quota')
    expect(csvLines[1]).toContain('"9007199254741000","8","0",""')
    expect(csvLines[22]).toContain('"\'=formula"')
  }
)

test('an interrupted statement resumes the failed page, waits for rate limiting and keeps CSV locked until complete', async () => {
  const user = userEvent.setup()
  const line = {
    day: '2024-02-01',
    model_name: 'm',
    records: '10001',
    prompt_tokens: '5',
    completion_tokens: '4',
    cache_read_tokens: '0',
    cache_creation_tokens: null,
  }
  const calls: unknown[] = []
  let attempts = 0
  const until = Date.UTC(2024, 2, 1) / 1000
  const cursor = Date.UTC(2024, 1, 2) / 1000
  vi.spyOn(api, 'get').mockImplementation(async (_url, options) => {
    const params = options?.params as { cursor?: number }
    calls.push(params)
    if (!params.cursor) {
      return {
        data: {
          success: true,
          data: { items: [line], next: cursor, until, batch_size: 1000 },
        },
      }
    }
    attempts++
    if (attempts === 1) throw new Error('temporary log-store failure')
    if (attempts === 2) {
      throw {
        isAxiosError: true,
        response: { status: 429, headers: { 'retry-after': '1' } },
      }
    }
    return { data: { success: true, data: { items: [line], next: 0, until } } }
  })
  const download = vi.spyOn(csv, 'downloadCsv').mockImplementation(() => {})
  render(
    <QueryClientProvider client={new QueryClient()}>
      <StatementDialog channel={{ id: 8, name: 'Live' }} onClose={() => {}} />
    </QueryClientProvider>
  )
  const retry = await screen.findByRole('button', { name: 'Retry' })
  expect(screen.getByRole('button', { name: 'Download CSV' })).toBeDisabled()
  await user.click(retry)
  await waitFor(
    () =>
      expect(
        screen.getByRole('button', { name: 'Download CSV' })
      ).toBeEnabled(),
    { timeout: 4000 }
  )
  await user.click(screen.getByRole('button', { name: 'Download CSV' }))
  expect(calls).toHaveLength(4)
  for (const params of calls.slice(1)) {
    expect(params).toMatchObject({ cursor, until, batch_size: 1000 })
  }
  expect(download.mock.calls[0][1]).toHaveLength(2)
  expect(download.mock.calls[0][1][1]).toContain('"20002","10","8","0",""')
})
