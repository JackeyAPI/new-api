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
import type { AdvancedCustomConfig } from '@/features/channels/types'

export type DisableReason =
  | 'authorization'
  | 'rate_limit'
  | 'billing'
  | 'no_keys'
  | 'upstream'
  | 'unknown'
export type SupplierGrant = {
  owner_user_id: number
  enabled: boolean
  groups: string[]
  hosts: string[]
  max_weight: number
  revision: number
}
export type SupplierLaunch = {
  id: number
  state: 'active' | 'failed' | 'paused' | 'unchanged'
  reason?: string
}
export type SupplierResult = {
  id: number
  ids?: number[]
  launches?: SupplierLaunch[]
}
export type AutomationStatus = {
  automation_state?: string
  automation_reason?: string
  protected_until?: number
  cooldown_until?: number
  share_alert_at?: number
}
export type OwnedChannel = AutomationStatus & {
  multi_key?: boolean
  weight?: number
  group?: string
  priority?: number
  balance?: number
  balance_updated_time?: number
  response_time?: number
  test_time?: number
  owned_approved_at: number
  service_state: 'pending' | 'ready' | 'paused' | 'automatic' | 'blocked'
  status_at?: number
  disable_reason?: DisableReason
  last_call_at: number | null
  activity_available: boolean
  tag?: string
  test_model?: string
  model_mapping?: Record<string, string>
  id: number
  name: string
  type: number
  status: number
  models: string
  base_url: string
  platform_blocked: boolean
  can_reuse_key?: boolean
  proxy_display?: string
  header_override_names?: string[]
  param_override?: string
  has_proxy?: boolean
  has_header_override?: boolean
  has_param_override?: boolean
  openai_organization?: string
  status_code_mapping?: string
  auto_ban?: number
  remark: string
  advanced_custom?: AdvancedCustomConfig
  cloud?: OwnedCloudOptions
}

export type OwnedCloudOptions = {
  azure_version?: string
  azure_responses_version?: string
  aws_key_type?: 'ak_sk' | 'api_key'
  aws_api_type?: 'invoke_model' | 'mantle'
  vertex_key_type?: 'json' | 'api_key'
  vertex_api_version?: 'v1' | 'v1beta1'
  vertex_project_id?: string
  vertex_region?: string
}

export type OwnedChannelPage<T> = {
  items: T[]
  total: number
  count_capped?: boolean
  type_counts?: Record<number, number>
  page: number
  page_size: number
}

export type ChannelConsumption = {
  created_at: number
  model_name: string
  prompt_tokens: number
  completion_tokens: number
  is_stream: boolean
  use_time: number
  frt: number | null
  reasoning_tokens: number | null
  cache_read_tokens: number | null
  cache_creation_tokens: number | null
  request_id: string | null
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
  | { action: 'append' | 'replace'; keys: string; strategy?: KeyStrategy }
  | { action: 'enable' | 'disable' | 'delete'; key_id: string }
  | { action: 'strategy'; strategy: KeyStrategy }

export type OwnedChannelConfig = Pick<
  OwnedChannel,
  'name' | 'type' | 'remark' | 'base_url' | 'models'
> & {
  group?: string
  weight?: number
  priority?: number
  status?: number
  model_mapping?: string
  openai_organization?: string
  status_code_mapping?: string
  auto_ban?: number
  proxy?: string
  header_override?: string
  param_override?: string
  tag?: string
  test_model?: string
  keys?: string
  mode?: 'single' | 'batch' | 'multi_to_single'
  key_mode?: 'append' | 'replace'
  key_strategy?: KeyStrategy
  expected_base_url?: string
  expected_type?: number
  advanced_custom?: AdvancedCustomConfig
  cloud?: OwnedCloudOptions
}
