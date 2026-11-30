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
export type OwnedChannel = {
  id: number
  name: string
  type: number
  status: number
  models: string
  remark: string
}

export type OwnedChannelPage<T> = {
  items: T[]
  total: number
  page: number
  page_size: number
}

export type ChannelConsumption = {
  created_at: number
  model_name: string
  prompt_tokens: number
  completion_tokens: number
  quota: number
}

export type ConsumptionFilters = {
  start_timestamp?: number
  end_timestamp?: number
  model_name?: string
}

export type OwnedKey = {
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
