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
import {
  api,
  getFreshAuthHeaders,
  refreshAuthentication,
  type ApiRequestConfig,
} from '@/lib/api'
import { requireOwnerFilter } from '@/lib/channel-owner'
import { createServerError } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import type { UsageLog } from './data/schema'
import { buildQueryParams } from './lib/query-params'
import { parseTaskArtifactsResponse } from './lib/task-artifacts'
import type {
  GetLogsParams,
  GetLogsResponse,
  GetLogStatsParams,
  GetLogStatsResponse,
  GetMidjourneyLogsParams,
  GetTaskLogsParams,
  TaskArtifactsResponse,
  UserInfo,
} from './types'

// ============================================================================
// Generic API Helpers
// ============================================================================

function buildApiPath(endpoint: string, isAdmin: boolean): string {
  return isAdmin ? endpoint : `${endpoint}/self`
}

export { ChannelOwnerFilterError } from '@/lib/channel-owner'

async function fetchLogs<T>(
  endpoint: string,
  params: T,
  isAdmin: boolean
): Promise<GetLogsResponse> {
  const paramRecord = params as unknown as Record<string, unknown>
  const queryParams = buildQueryParams({
    p: paramRecord.p || 1,
    page_size: paramRecord.page_size || 20,
    ...params,
  })
  const path = buildApiPath(endpoint, isAdmin)
  const res = await api.get(`${path}?${queryParams}`)
  requireOwnerFilter(queryParams.get('owner_user_id'), res.headers)
  return res.data
}

async function fetchLogStats<T>(
  endpoint: string,
  params: T,
  isAdmin: boolean
): Promise<GetLogStatsResponse> {
  const queryParams = buildQueryParams(
    params as unknown as Record<string, unknown>
  )
  const path = buildApiPath(endpoint, isAdmin)
  const res = await api.get(`${path}/stat?${queryParams}`)
  requireOwnerFilter(queryParams.get('owner_user_id'), res.headers)
  return res.data
}

// ============================================================================
// Common Log APIs
// ============================================================================

export const getAllLogs = (params: GetLogsParams = {}) =>
  fetchLogs('/api/log', params, true)

export const getUserLogs = (
  params: Omit<GetLogsParams, 'username' | 'channel' | 'owner_user_id'> = {}
) => fetchLogs('/api/log', params, false)

export const getLogStats = (params: GetLogStatsParams = {}) =>
  fetchLogStats('/api/log', params, true)

export const getUserLogStats = (
  params: Omit<GetLogStatsParams, 'username' | 'channel' | 'owner_user_id'> = {}
) => fetchLogStats('/api/log', params, false)

/**
 * Stream the logs matching params, newest first. The server sends one JSON
 * log per line and ends with an API response object; a stream that ends
 * without a successful one is a failed export. Resolves with the log count.
 */
export async function exportLogs(
  params: GetLogsParams,
  isAdmin: boolean,
  options: { signal: AbortSignal; onLog: (log: UsageLog) => void }
): Promise<number> {
  const queryParams = buildQueryParams(
    params as unknown as Record<string, unknown>
  )
  const sid = useAuthStore.getState().auth.session?.sid
  const request = async () => {
    const headers = await getFreshAuthHeaders()
    options.signal.throwIfAborted()
    if (sid && sid !== useAuthStore.getState().auth.session?.sid) {
      throw createServerError(null)
    }
    return fetch(`${buildApiPath('/api/log', isAdmin)}/export?${queryParams}`, {
      credentials: 'include',
      headers,
      signal: options.signal,
    })
  }
  let response = await request()
  if (
    response.status === 401 &&
    !options.signal.aborted &&
    sid &&
    sid === useAuthStore.getState().auth.session?.sid
  ) {
    await response.body?.cancel().catch(() => undefined)
    const outcome = await refreshAuthentication()
    if (outcome.kind !== 'authenticated') {
      throw createServerError({ status: 401 })
    }
    response = await request()
  }
  if (!response.ok || !response.body) {
    const body: unknown = await response.json().catch(() => null)
    throw createServerError(body ?? { status: response.status })
  }

  requireOwnerFilter(
    queryParams.get('owner_user_id'),
    response.headers,
    response.body
  )
  const reader = response.body.getReader()
  const decoder = new TextDecoder('utf-8', { fatal: true })
  let count = 0
  let complete = false
  let buffer = ''
  const cancel = () => void reader.cancel().catch(() => undefined)
  const { signal } = options
  signal.addEventListener('abort', cancel, { once: true })
  try {
    signal.throwIfAborted()
    for (;;) {
      const { done, value } = await reader.read()
      signal.throwIfAborted()
      buffer += done
        ? decoder.decode()
        : decoder.decode(value, { stream: true })
      const lines = buffer.split('\n')
      buffer = done ? '' : (lines.pop() ?? '')
      for (const line of lines) {
        if (!line.trim()) continue
        if (complete) throw createServerError(null)
        let parsed
        try {
          parsed = JSON.parse(line)
        } catch {
          throw createServerError(null)
        }
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          throw createServerError(null)
        }
        if ('success' in parsed) {
          if (parsed.success !== true || parsed.data?.count !== count) {
            throw createServerError(parsed)
          }
          complete = true
        } else {
          options.onLog(parsed as UsageLog)
          count++
        }
      }
      if (done) break
    }
    if (!complete) throw createServerError(null)
    return count
  } finally {
    signal.removeEventListener('abort', cancel)
    cancel()
    reader.releaseLock()
  }
}

export async function getUserInfo(
  userId: number
): Promise<{ success: boolean; message?: string; data?: UserInfo }> {
  const res = await api.get(`/api/user/${userId}`)
  return res.data
}

// ============================================================================
// MjProxy (Drawing) Logs API
// ============================================================================

export const getAllMidjourneyLogs = (params: GetMidjourneyLogsParams) =>
  fetchLogs('/api/mj', params, true)

export const getUserMidjourneyLogs = (params: GetMidjourneyLogsParams) =>
  fetchLogs('/api/mj', params, false)

// ============================================================================
// Task Logs API
// ============================================================================

export const getAllTaskLogs = (params: GetTaskLogsParams) =>
  fetchLogs('/api/task', params, true)

export const getUserTaskLogs = (params: GetTaskLogsParams) =>
  fetchLogs('/api/task', params, false)

const taskArtifactRequestConfig = {
  skipBusinessError: true,
  skipErrorHandler: true,
} satisfies ApiRequestConfig

export async function getTaskArtifacts(taskId: string) {
  const response = await api.get<TaskArtifactsResponse>(
    `/api/task/${encodeURIComponent(taskId)}/artifacts`,
    taskArtifactRequestConfig
  )
  return parseTaskArtifactsResponse(response.data)
}
