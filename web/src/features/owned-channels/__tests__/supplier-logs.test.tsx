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

import { SupplierLogs } from '../components/supplier-logs'
import {
  exportSupplierLogs,
  supplierLogDefaults,
  supplierLogParams,
} from '../lib/supplier-logs'

const path = '/api/owned-channel/log'
const filters = {
  start_timestamp: Date.UTC(2025, 11, 9, 16, 0, 1) / 1000,
  end_timestamp: Date.UTC(2025, 11, 10, 4, 0, 7) / 1000,
  channel: 41,
  type: 2,
  group: 'SKU-5648',
  model_name: 'astra',
}
const row = {
  id: 1,
  created_at: filters.start_timestamp,
  channel: 41,
  type: 2,
  model_name: 'astra-v1',
  is_stream: true,
  use_time: 7,
  prompt_tokens: 50000,
  completion_tokens: 67,
  frt: 12,
  reasoning_tokens: 11,
  cache_read_tokens: 0,
  cache_creation_tokens: null,
  request_id: 'request-1',
  upstream_request_id: 'upstream-1',
  quota: 99999,
  username: 'hidden-name',
  content: 'hidden-text',
  other: 'hidden-metadata',
}
const footer = { success: true, data: { count: 1 } }
function stream(lines: unknown[]) {
  const encoded = new TextEncoder().encode(
    lines.map((line) => JSON.stringify(line)).join('\n')
  )
  return new ReadableStream<Uint8Array>({
    start(controller) {
      for (let i = 0; i < encoded.length; i += 7) {
        controller.enqueue(encoded.slice(i, i + 7))
      }
      controller.close()
    },
  })
}

function fixture(exportEnabled = true) {
  const get = vi.spyOn(api, 'get').mockImplementation(async (url, config) => {
    const params = config?.params as Record<string, unknown>
    let data: unknown
    if (url === '/api/status') {
      data = { log_export_enabled: exportEnabled, log_max_range_days: 7 }
    } else if (url === path) {
      data = {
        total: 21,
        items: [params.p === 2 ? { ...row, model_name: 'other-page' } : row],
      }
    } else if (url === `${path}/stat`) {
      data = {
        total: 21,
        errors: 3,
        prompt_tokens: 126000,
        completion_tokens: 1253,
        rpm: 0,
        tpm: 0,
      }
    } else if (url === `${path}/export`) {
      return { data: stream([{ ...row, model_name: '=试算' }, footer]) }
    } else throw new Error('Wrong scope')
    return { data: { success: true, data } }
  })
  const download = vi.spyOn(csv, 'downloadCsv').mockImplementation(() => {})
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <SupplierLogs />
    </QueryClientProvider>
  )
  return { get, download, user: userEvent.setup() }
}

test('paginated channel logs show plain column headings without sorting menus', async () => {
  const { user } = fixture()
  await user.click(screen.getByRole('button', { name: 'Channel logs' }))
  await screen.findByText('astra-v1')
  expect(screen.getByRole('columnheader', { name: 'Channel ID' })).toBeVisible()
  for (const header of screen.getAllByRole('columnheader')) {
    expect(within(header).queryByRole('button')).toBeNull()
  }
  expect(screen.getByRole('button', { name: 'Go to next page' })).toBeEnabled()
})

test('channel logs stay on demand and a single applied UTC+8 query scopes statistics, pagination and complete CSV', async () => {
  const { get, download, user } = fixture()
  expect(get).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: 'Channel logs' }))
  await screen.findByText('astra-v1')
  expect(await screen.findByText('126,000')).toBeVisible()
  expect(screen.getByText('2025-12-10 00:00:01')).toBeVisible()
  expect(screen.queryByText(/hidden-|99,999/)).toBeNull()
  for (const [name, value] of [
    ['Start Time', '2025-12-10T00:00:01'],
    ['End Time', '2025-12-10T12:00:07'],
    ['Channel ID', '41'],
    ['Group', 'SKU-5648'],
    ['Model', 'astra'],
    ['Type', '2'],
  ]) {
    fireEvent.change(screen.getByLabelText(name), { target: { value } })
  }
  expect(screen.getByRole('button', { name: 'Download CSV' })).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Search' }))
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith(
      `${path}/stat`,
      expect.objectContaining({ params: filters })
    )
  )
  await user.click(
    await screen.findByRole('button', { name: 'Go to next page' })
  )
  await screen.findByText('other-page')
  expect(get).toHaveBeenCalledWith(
    path,
    expect.objectContaining({ params: { ...filters, p: 2, page_size: 20 } })
  )
  await user.click(screen.getByRole('button', { name: 'Download CSV' }))
  await waitFor(() => expect(download).toHaveBeenCalledOnce())
  expect(get).toHaveBeenCalledWith(
    `${path}/export`,
    expect.objectContaining({ params: filters, responseType: 'stream' })
  )
  const [file, chunks] = download.mock.calls[0]
  expect(file).toMatch(/UTC\+8\.csv$/)
  const text = chunks.join('')
  expect(text).toContain('"2025-12-10 00:00:01"')
  expect(text).toContain('"\'=试算"')
  expect(text).toContain('"0",""')
  expect(text).not.toMatch(/hidden-|username|quota|99999/)
})

test('invalid channel or too wide an interval cannot broaden a query, and disabled export stays unavailable', async () => {
  const { get, user } = fixture(false)
  await user.click(screen.getByRole('button', { name: 'Channel logs' }))
  await screen.findByText('astra-v1')
  expect(screen.queryByRole('button', { name: 'Download CSV' })).toBeNull()
  get.mockClear()
  fireEvent.change(screen.getByLabelText('Channel ID'), {
    target: { value: '0' },
  })
  await user.click(screen.getByRole('button', { name: 'Search' }))
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Enter a valid channel ID.'
  )
  fireEvent.change(screen.getByLabelText('Channel ID'), {
    target: { value: '41' },
  })
  fireEvent.change(screen.getByLabelText('Start Time'), {
    target: { value: '2020-01-01T00:00:00' },
  })
  await user.click(screen.getByRole('button', { name: 'Search' }))
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'The time range cannot exceed'
  )
  expect(get).not.toHaveBeenCalled()
})

test.each([
  ['missing footer', [row]],
  ['incorrect count', [row, { success: true, data: { count: 2 } }]],
  [
    'failed export',
    [row, { success: false, message: 'Failed to export logs' }],
  ],
  ['trailing data', [row, footer, row]],
  ['unexpected log type', [{ ...row, type: 1 }, footer]],
  ['out-of-order rows', [{ ...row, id: 2 }, footer]],
] as const)(
  'a stream with %s never produces a partial file',
  async (_, lines) => {
    vi.spyOn(api, 'get').mockResolvedValue({ data: stream([...lines]) })
    const download = vi.spyOn(csv, 'downloadCsv').mockImplementation(() => {})
    await expect(
      exportSupplierLogs(filters, new AbortController().signal, () => {})
    ).rejects.toThrow()
    expect(download).not.toHaveBeenCalled()
  }
)

test('a non-2xx response preserves the server message and releases the error stream', async () => {
  const data = stream([{ success: false, message: 'Export limit reached' }])
  const reader = data.getReader()
  const cancel = vi.spyOn(reader, 'cancel')
  vi.spyOn(data, 'getReader').mockReturnValue(reader)
  vi.spyOn(api, 'get').mockRejectedValue({
    isAxiosError: true,
    response: { status: 429, data },
  })
  const download = vi.spyOn(csv, 'downloadCsv').mockImplementation(() => {})
  await expect(
    exportSupplierLogs(filters, new AbortController().signal, () => {})
  ).rejects.toThrow('Export limit reached')
  expect(cancel).toHaveBeenCalledOnce()
  expect(download).not.toHaveBeenCalled()
})

test('aborting a pending non-2xx body cancels the reader without saving a file', async () => {
  const cancel = vi.fn()
  const data = new ReadableStream<Uint8Array>({ cancel })
  vi.spyOn(api, 'get').mockRejectedValue({
    isAxiosError: true,
    response: { status: 503, data },
  })
  const download = vi.spyOn(csv, 'downloadCsv').mockImplementation(() => {})
  const controller = new AbortController()
  const pending = exportSupplierLogs(filters, controller.signal, () => {})
  await waitFor(() => expect(data.locked).toBe(true))
  controller.abort()
  await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
  expect(cancel).toHaveBeenCalledOnce()
  expect(data.locked).toBe(false)
  expect(download).not.toHaveBeenCalled()
})

test('a non-2xx body exceeding 64 KiB is cancelled without waiting for EOF', async () => {
  const cancel = vi.fn()
  const data = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(new Uint8Array(65537))
    },
    cancel,
  })
  const error = Object.assign(new Error('Gateway unavailable'), {
    isAxiosError: true,
    response: { status: 503, data },
  })
  vi.spyOn(api, 'get').mockRejectedValue(error)
  await expect(
    exportSupplierLogs(filters, new AbortController().signal, () => {})
  ).rejects.toBe(error)
  expect(cancel).toHaveBeenCalledOnce()
})

test('closing a dialog during download releases the stream, even before the first complete row', async () => {
  const { get, download, user } = fixture()
  await user.click(screen.getByRole('button', { name: 'Channel logs' }))
  await screen.findByText('astra-v1')
  const cancel = vi.fn()
  get.mockResolvedValueOnce({
    data: new ReadableStream<Uint8Array>({ cancel }),
  })
  await user.click(screen.getByRole('button', { name: 'Download CSV' }))
  await screen.findByRole('button', { name: /Cancel/ })
  await user.keyboard('{Escape}')
  await waitFor(() => expect(cancel).toHaveBeenCalledOnce())
  expect(download).not.toHaveBeenCalled()
})

test('future log end times stop at the current second without accepting a future start', () => {
  vi.spyOn(Date, 'now').mockReturnValue(filters.end_timestamp * 1000 + 999)
  const input = {
    ...supplierLogDefaults(),
    start: '2025-12-10T00:00:01',
    end: '2025-12-10T23:59:59',
  }
  expect(supplierLogParams(input, 7)).toEqual({
    start_timestamp: filters.start_timestamp,
    end_timestamp: filters.end_timestamp,
  })
  expect(() => supplierLogParams({ ...input, start: input.end }, 7)).toThrow()
})

test('one-second queries accept the same endpoints and include both request identifiers', () => {
  const input = {
    ...supplierLogDefaults(),
    start: '2025-12-10T00:00',
    end: '2025-12-10T00:00:00',
    type: '5',
    request_id: 'req1',
    upstream_request_id: 'up2',
  }
  expect(supplierLogParams(input, 7)).toEqual({
    start_timestamp: filters.start_timestamp - 1,
    end_timestamp: filters.start_timestamp - 1,
    type: 5,
    request_id: 'req1',
    upstream_request_id: 'up2',
  })
  for (const update of [
    { start: '2025-12-10T00:00:01' },
    { channel: ' ' },
    { type: '' },
    { start: '2025-02-30T01:02:03' },
    { group: '  ' },
  ]) {
    expect(() => supplierLogParams({ ...input, ...update }, 365)).toThrow()
  }
})
