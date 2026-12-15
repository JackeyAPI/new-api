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
import { z } from 'zod'

import type { ApiResponse } from '@/features/auth/types'
import type { ChannelSortField } from '@/features/channels/components/channel-priority-controls'
import type { ChannelSortOrder } from '@/features/channels/types'
import { api } from '@/lib/api'
import {
  createServerError,
  requireServerSuccess,
} from '@/lib/server-error-message'

import { isSupplierHostList } from './lib/supplier-route'
import type {
  SupplierGrant,
  SupplierResult,
  ChannelConsumption,
  ChannelStatementPage,
  StatementCursor,
  ConsumptionFilters,
  KeyUpdate,
  OwnedChannel,
  OwnedChannelConfig,
  OwnedChannelPage,
  OwnedKeyList,
} from './types'

const channelPath = '/api/owned-channel'

function body<T>(response: ApiResponse<T>): T {
  const result = requireServerSuccess(response)
  if (result.data === undefined) {
    throw createServerError(response)
  }
  return result.data
}

function pageParams(pagination: PaginationState) {
  return { p: pagination.pageIndex + 1, page_size: pagination.pageSize }
}

export type OwnedChannelFilters = {
  model?: string
  status?: string
  type?: string
  tag?: string
  group?: string
  sort_by?: ChannelSortField
  sort_order?: ChannelSortOrder
}

export async function getOwnedChannels(
  pagination: PaginationState,
  name = '',
  filters?: OwnedChannelFilters,
  signal?: AbortSignal
) {
  const response = await api.get<ApiResponse<OwnedChannelPage<OwnedChannel>>>(
    `${channelPath}/`,
    {
      params: {
        ...pageParams(pagination),
        ...(name ? { name } : {}),
        ...filters,
      },
      ...(signal ? { signal } : {}),
    }
  )
  return body(response.data)
}

export async function createOwnedChannel(values: OwnedChannelConfig) {
  const response = await api.post<ApiResponse<SupplierResult>>(
    `${channelPath}/`,
    values
  )
  return requireServerSuccess(response.data).data
}

export async function getMyGrant(signal: AbortSignal) {
  const res = await api.get<ApiResponse<SupplierGrant>>(
    `${channelPath}/grant`,
    { signal, disableDuplicate: true }
  )
  const grant = body(res.data)
  if (!isSupplierHostList(grant?.hosts)) {
    throw new Error('Invalid parameters')
  }
  return grant
}

// This view intentionally exposes no peer identifiers or other operators' weights.
const percentage = z.number().min(0).max(100)
const sharePreview = z.object({
  shares: z.array(
    z.object({
      group: z.string(),
      model: z.string(),
      before_pct: percentage,
      after_pct: percentage,
      owner_before_pct: percentage,
      owner_after_pct: percentage,
      alert: z.boolean(),
    })
  ),
})
export async function previewSupplierRoute(
  id: number,
  values: { group: string; weight: number; priority: number }
) {
  const res = await api.post<ApiResponse<unknown>>(
    `${channelPath}/${id}/route-preview`,
    values
  )
  return sharePreview.parse(body(res.data)).shares
}

export async function setSupplierRoute(
  id: number,
  values: { group: string; weight: number; priority: number; status: number }
) {
  const res = await api.post<ApiResponse<SupplierResult>>(
    `${channelPath}/${id}/route`,
    values
  )
  return body(res.data)
}

export async function getOwnedChannelConsumption(
  channelId: number,
  pagination: PaginationState,
  filters: ConsumptionFilters,
  signal?: AbortSignal
) {
  const response = await api.get<
    ApiResponse<OwnedChannelPage<ChannelConsumption>>
  >(`${channelPath}/${channelId}/consumption`, {
    params: { ...pageParams(pagination), ...filters },
    ...(signal ? { signal } : {}),
  })
  return body(response.data)
}

export async function getOwnedChannelKeys(channelId: number) {
  const response = await api.get<ApiResponse<OwnedKeyList>>(
    `${channelPath}/${channelId}/keys`
  )
  return body(response.data)
}

export async function updateOwnedChannelKeys(
  channelId: number,
  update: KeyUpdate & { expected_base_url: string; expected_type: number }
) {
  const response = await api.patch<ApiResponse>(
    `${channelPath}/${channelId}/keys`,
    update
  )
  requireServerSuccess(response.data)
}

export async function saveOwnedChannel(
  id: number,
  values: Partial<OwnedChannelConfig>
) {
  const response = await api.patch<ApiResponse<SupplierResult>>(
    `${channelPath}/${id}`,
    values
  )
  return requireServerSuccess(response.data).data
}

export async function deleteOwnedChannel(id: number) {
  const res = await api.delete<ApiResponse>(`${channelPath}/${id}`)
  requireServerSuccess(res.data)
}

export async function setOwnedChannelStatus(values: {
  id: number
  status: number
}) {
  const response = await api.post<ApiResponse>(
    `${channelPath}/${values.id}/status`,
    { status: values.status }
  )
  requireServerSuccess(response.data)
}

export async function getChannelStatement(
  channelId: number,
  month: string,
  platform: boolean,
  signal: AbortSignal,
  continuation?: StatementCursor
) {
  const prefix = platform ? '/api/channel' : channelPath
  const response = await api.get<ApiResponse<ChannelStatementPage>>(
    `${prefix}/${channelId}/statement`,
    {
      params: { month, ...continuation },
      signal,
      timeout: 25000,
    }
  )
  return body(response.data)
}

export type OwnedProbeResult = {
  model: string
  time: number
  error?: string
  error_code?: string
  skipped_reason?: string
  total?: number
  succeeded?: number
  failed?: number
  skipped?: number
}

export async function testOwnedChannel(id: number, models: string[]) {
  const response = await api.post<ApiResponse<OwnedProbeResult[]>>(
    `${channelPath}/${id}/test`,
    { models },
    { timeout: 50000 }
  )
  return body(response.data)
}

export async function fetchOwnedChannelModels(data: {
  proxy?: string
  header_override?: string
  type: number
  base_url: string
  channel_id?: number
  key?: string
  advanced_custom?: OwnedChannelConfig['advanced_custom']
}) {
  const response = await api.post<ApiResponse<string[]>>(
    `${channelPath}/fetch_models`,
    data,
    { timeout: 15000 }
  )
  return response.data
}

export async function getOwnedChannelDefaultBaseURLs() {
  const response = await api.get<ApiResponse<Record<number, string>>>(
    `${channelPath}/default_base_urls`
  )
  return requireServerSuccess(response.data).data
}

export async function copyOwnedChannel(id: number) {
  const response = await api.post<ApiResponse<{ id: number }>>(
    `${channelPath}/copy/${id}`
  )
  return body(response.data)
}

export async function refreshOwnedBalance(id: number) {
  const { data } = await api.post<ApiResponse & { balance: number }>(
    `${channelPath}/update_balance/${id}`
  )
  requireServerSuccess(data)
  return z.number().finite().parse(data.balance)
}

export async function getOwnedTagMembers(tag: string, signal: AbortSignal) {
  const response = await api.get<ApiResponse<number[]>>(
    `${channelPath}/tag/members`,
    { params: { tag }, signal }
  )
  return z.array(z.number().int().positive()).parse(body(response.data))
}

export type OwnedBatch =
  | { action: 'enable' | 'pause' | 'delete'; ids: number[] }
  | { action: 'tag'; ids: number[]; tag: string | null }
  | { action: 'tagEnable' | 'tagPause'; ids: number[]; tag: string }

const blockedEnable = z.object({
  success: z.literal(false),
  code: z.literal('batch_enable_blocked'),
  data: z.object({
    total: z.number().int().positive(),
    blocked: z
      .array(
        z.object({
          id: z.number().int().positive(),
          reason: z.enum([
            'platform_blocked',
            'route_incomplete',
            'model_or_key_missing',
          ]),
        })
      )
      .min(1)
      .max(20),
  }),
})
export type BlockedEnable = z.infer<typeof blockedEnable>['data']

export function getBlockedEnable(error: Error, request: OwnedBatch) {
  if (request.action !== 'enable' && request.action !== 'tagEnable') return
  // Only trust the business response preserved by requireServerSuccess.
  const parsed = blockedEnable.safeParse(error.cause)
  if (!parsed.success) return
  const { blocked, total } = parsed.data.data
  if (total < blocked.length || total > request.ids.length) return
  if (blocked.some((item) => !request.ids.includes(item.id))) return
  return parsed.data.data
}

export async function applyOwnedBatch(request: OwnedBatch) {
  const { ids, action } = request
  let path: string
  let payload: { ids: number[]; status?: number; tag?: string | null }
  switch (action) {
    case 'enable':
    case 'pause':
      path = '/status/batch'
      payload = { ids, status: action === 'enable' ? 1 : 2 }
      break
    case 'delete':
      path = '/batch'
      payload = { ids }
      break
    case 'tag':
      path = '/batch/tag'
      payload = { ids, tag: request.tag }
      break
    case 'tagEnable':
    case 'tagPause':
      path = action === 'tagEnable' ? '/tag/enabled' : '/tag/disabled'
      payload = { ids, tag: request.tag }
      break
  }
  const response = await api.post<ApiResponse>(channelPath + path, payload)
  requireServerSuccess(response.data)
}
