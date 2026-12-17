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
import type { PaginationState } from '@tanstack/react-table'
import { isAxiosError } from 'axios'
import { t } from 'i18next'
import { z } from 'zod'

import { downloadCsv, toCsvLine } from '@/features/usage-logs/lib/export'
import { api } from '@/lib/api'
import {
  createServerError,
  requireServerSuccess,
} from '@/lib/server-error-message'

const path = '/api/owned-channel/log'
const counter = z.number().int().nonnegative()
const supplierLog = z.object({
  id: z.number().int().positive(),
  channel: z.number().int().positive(),
  type: z.union([z.literal(2), z.literal(5)]),
  created_at: counter,
  model_name: z.string(),
  is_stream: z.boolean(),
  use_time: z.number().int(),
  frt: counter.nullable(),
  prompt_tokens: z.number().int(),
  completion_tokens: z.number().int(),
  reasoning_tokens: counter.nullable(),
  cache_read_tokens: counter.nullable(),
  cache_creation_tokens: counter.nullable(),
  request_id: z.string().nullable(),
  upstream_request_id: z.string().nullable(),
})
const pageSchema = z.object({ items: z.array(supplierLog), total: counter })
const statsSchema = z.object({
  total: counter,
  errors: counter,
  prompt_tokens: counter,
  completion_tokens: counter,
})

export type SupplierLog = z.infer<typeof supplierLog>
export type SupplierLogFilters = {
  start_timestamp: number
  end_timestamp: number
  channel?: number
  type?: number
  group?: string
  model_name?: string
  request_id?: string
  upstream_request_id?: string
}

// Filters, visible rows and CSV must agree regardless of browser time zone.
export function supplierLogTime(seconds: number): string {
  return new Date((seconds + 8 * 3600) * 1000).toISOString().slice(0, 19)
}

export function supplierLogDefaults() {
  const end = supplierLogTime(Math.floor(Date.now() / 1000))
  return {
    start: `${end.slice(0, 11)}00:00:00`,
    end,
    channel: '',
    type: '0',
    group: '',
    model_name: '',
    request_id: '',
    upstream_request_id: '',
  }
}

function parseLocalTime(value: string) {
  // A native datetime-local input may omit seconds when they are exactly zero.
  const canonical =
    value.length === 16 ? `${value}:00` : value.replace(/\.0{1,3}$/, '')
  const seconds = Date.parse(`${canonical}+08:00`) / 1000
  if (
    !Number.isSafeInteger(seconds) ||
    seconds <= 0 ||
    supplierLogTime(seconds) !== canonical
  ) {
    throw new Error(t('Invalid parameters'))
  }
  return seconds
}

export function supplierLogParams(
  input: ReturnType<typeof supplierLogDefaults>,
  maxDays: number
) {
  const start = parseLocalTime(input.start)
  const end = Math.min(parseLocalTime(input.end), Math.floor(Date.now() / 1000))
  if (!['0', '2', '5'].includes(input.type)) {
    throw new Error(t('Invalid parameters'))
  }
  if (start > end) throw new Error(t('End time must be after start time'))
  if (end - start > maxDays * 86400) {
    throw new Error(
      t('The time range cannot exceed {{days}} days', { days: maxDays })
    )
  }
  const id = input.channel.trim()
  if (
    input.channel &&
    (!/^[1-9]\d*$/.test(id) || !Number.isSafeInteger(Number(id)))
  ) {
    throw new Error(t('Enter a valid channel ID.'))
  }
  const filters: SupplierLogFilters = {
    start_timestamp: start,
    end_timestamp: end,
  }
  if (id) filters.channel = Number(id)
  if (input.type !== '0') filters.type = Number(input.type)
  for (const key of [
    'group',
    'model_name',
    'request_id',
    'upstream_request_id',
  ] as const) {
    const value = input[key].trim()
    if (input[key] && !value) throw new Error(t('Invalid parameters'))
    if (value) filters[key] = value
  }
  return filters
}

export async function supplierLogPage(
  filters: SupplierLogFilters,
  pagination: PaginationState,
  signal: AbortSignal
) {
  const result = await api.get(path, {
    params: {
      ...filters,
      p: pagination.pageIndex + 1,
      page_size: pagination.pageSize,
    },
    signal,
    disableDuplicate: true,
  })
  return pageSchema.parse(requireServerSuccess(result.data).data)
}

export async function supplierLogStats(
  filters: SupplierLogFilters,
  signal: AbortSignal
) {
  const result = await api.get(`${path}/stat`, {
    params: filters,
    signal,
    disableDuplicate: true,
  })
  return statsSchema.parse(requireServerSuccess(result.data).data)
}

const exportColumns = [
  'channel',
  'type',
  'model_name',
  'prompt_tokens',
  'completion_tokens',
  'reasoning_tokens',
  'cache_read_tokens',
  'cache_creation_tokens',
  'is_stream',
  'use_time',
  'frt',
  'request_id',
  'upstream_request_id',
] as const

// The fetch adapter also returns a stream for rejected HTTP responses.
async function exportError(
  error: unknown,
  signal: AbortSignal
): Promise<never> {
  if (
    !isAxiosError<ReadableStream<Uint8Array>>(error) ||
    !(error.response?.data instanceof ReadableStream)
  ) {
    throw error
  }
  const reader = error.response.data.getReader()
  const cancel = () => void reader.cancel().catch(() => undefined)
  signal.addEventListener('abort', cancel, { once: true })
  const bytes = new Uint8Array(64 * 1024)
  let length = 0
  let payload: unknown
  try {
    signal.throwIfAborted()
    while (length < bytes.length) {
      const { done, value } = await reader.read()
      signal.throwIfAborted()
      if (done) break
      if (value.byteLength > bytes.length - length) throw error
      bytes.set(value, length)
      length += value.length
    }
    payload = JSON.parse(new TextDecoder().decode(bytes.subarray(0, length)))
  } catch {
    signal.throwIfAborted()
    throw error
  } finally {
    signal.removeEventListener('abort', cancel)
    cancel()
    reader.releaseLock()
  }
  throw createServerError(
    {
      response: { data: payload, status: error.response.status },
      cause: error,
    },
    t('Failed to export logs')
  )
}

export async function exportSupplierLogs(
  filters: SupplierLogFilters,
  signal: AbortSignal,
  onProgress: (count: number) => void
) {
  const { data } = await api
    .get<ReadableStream<Uint8Array>>(`${path}/export`, {
      params: filters,
      signal,
      disableDuplicate: true,
      adapter: 'fetch',
      responseType: 'stream',
    })
    .catch((error: unknown) => exportError(error, signal))
  const reader = data.getReader()
  const decoder = new TextDecoder('utf-8', { fatal: true })
  const chunks = [toCsvLine(['time_utc+8', ...exportColumns])]
  const incomplete = t('Incomplete log export. No file was saved.')
  let pending = ''
  let count = 0
  let complete = false
  const cancel = () => void reader.cancel().catch(() => undefined)
  signal.addEventListener('abort', cancel, { once: true })
  try {
    signal.throwIfAborted()
    for (;;) {
      const { done, value } = await reader.read()
      signal.throwIfAborted()
      const lines = (
        pending +
        (done ? decoder.decode() : decoder.decode(value, { stream: true }))
      ).split('\n')
      pending = done ? '' : (lines.pop() ?? '')
      const block: string[] = []
      for (const line of lines) {
        if (!line.trim()) continue
        if (complete) throw new Error(incomplete)
        let parsed
        try {
          parsed = JSON.parse(line)
        } catch {
          throw new Error(incomplete)
        }
        if (typeof parsed?.success === 'boolean') {
          if (!parsed.success) {
            throw createServerError(parsed, t('Failed to export logs'))
          }
          if (parsed.data?.count !== count) throw new Error(incomplete)
          complete = true
          continue
        }
        const row = supplierLog.safeParse(parsed)
        if (!row.success || row.data.id !== count + 1) {
          throw new Error(incomplete)
        }
        const log = row.data
        block.push(
          toCsvLine([
            supplierLogTime(log.created_at).replace('T', ' '),
            ...exportColumns.map((key) => String(log[key] ?? '')),
          ])
        )
        count++
        if (count % 500 === 0) onProgress(count)
      }
      if (block.length) chunks.push(block.join(''))
      if (done) break
    }
    if (!complete) throw new Error(incomplete)
  } finally {
    signal.removeEventListener('abort', cancel)
    cancel()
    reader.releaseLock()
  }
  signal.throwIfAborted()
  downloadCsv(
    `channel-logs-${filters.start_timestamp}-${filters.end_timestamp}-UTC+8.csv`,
    chunks
  )
  return count
}
