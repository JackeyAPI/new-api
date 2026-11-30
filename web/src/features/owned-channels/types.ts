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
export type DisableReason =
  | 'authorization'
  | 'rate_limit'
  | 'billing'
  | 'no_keys'
  | 'upstream'
  | 'unknown'
export type OwnedChannel = {
  owned_approved_at: number
  service_state: 'pending' | 'ready' | 'paused' | 'automatic' | 'blocked'
  status_at?: number
  disable_reason?: DisableReason
  last_call_at: number | null
  activity_available: boolean
  model_mapping?: Record<string, string>
  id: number
  name: string
  type: number
  status: number
  models: string
  base_url: string
  platform_blocked: boolean
  remark: string
}

export type OwnedChannelPage<T> = {
  items: T[]
  total: number
  count_capped?: boolean
  page: number
  page_size: number
}

export type ChannelConsumption = {
  created_at: number
  model_name: string
  prompt_tokens: number
  completion_tokens: number
  cache_read_tokens: number | null
  cache_creation_tokens: number | null
  upstream_request_id: string | null
}

export type ChannelStatementLine = {
  day: string
  model_name: string
  records: string
  prompt_tokens: string
  completion_tokens: string
  cache_read_tokens: string | null
  cache_creation_tokens: string | null
}

export type StatementCursor = {
  cursor: number
  until: number
  batch_size?: number
}
export type ChannelStatementPage = {
  items: ChannelStatementLine[]
  batch_size?: number
  next: number
  until: number
}

export type ConsumptionFilters = {
  upstream_request_id?: string
  start_timestamp?: number
  end_timestamp?: number
  model_name?: string
}

export type OwnedKey = {
  disabled_at?: number
  disable_reason?: DisableReason
  id: string
  hint: string
  status: number
}

export type KeyStrategy = 'random' | 'polling'

export type OwnedKeyList = {
  keys: OwnedKey[]
  multi_key: boolean
  strategy: KeyStrategy
}

export type KeyUpdate =
  | { action: 'append' | 'replace'; keys: string }
  | { action: 'enable' | 'disable' | 'delete'; key_id: string }
  | { action: 'strategy'; strategy: KeyStrategy }

export type OwnedChannelConfig = Pick<
  OwnedChannel,
  'name' | 'type' | 'remark' | 'base_url' | 'models'
> & {
  keys?: string
}
