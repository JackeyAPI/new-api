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

import type { ApiResponse } from '@/features/auth/types'
import { api } from '@/lib/api'
import {
  createServerError,
  requireServerSuccess,
} from '@/lib/server-error-message'

import type {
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

export async function getOwnedChannels(
  pagination: PaginationState,
  name = '',
  filters?: { model?: string; status?: string; type?: string },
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
  const response = await api.post<ApiResponse>(`${channelPath}/`, values)
  requireServerSuccess(response.data)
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
  const response = await api.patch<ApiResponse>(`${channelPath}/${id}`, values)
  requireServerSuccess(response.data)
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

export async function testOwnedChannel(id: number, models: string[]) {
  const response = await api.post<
    ApiResponse<{ model: string; time: number; error?: string }[]>
  >(`${channelPath}/${id}/test`, { models }, { timeout: 50000 })
  return body(response.data)
}

export async function fetchOwnedChannelModels(data: {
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
