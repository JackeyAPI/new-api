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
import { z } from 'zod'

export interface WeightItem {
  id: number
  name: string
  type: number
  priority: number
  status: number
  group: string
  models: string
  tag: string
  owner_user_id: number
  weight: number
  protected: boolean
  routable: boolean
}

export const operations = [
  'multiply',
  'divide',
  'increase_percent',
  'decrease_percent',
  'add',
  'subtract',
  'set',
  'cap',
  'floor',
  'custom',
] as const
export type Operation = (typeof operations)[number]
export type WeightChange = { id: number; previous: number; weight: number }
export interface WeightRecord {
  event_id: string
  created_at: number
  username: string
  operation: Operation | 'undo'
  value: string
  undo_of?: string
  changes: WeightChange[]
}
export interface WeightSnapshot {
  items: WeightItem[]
  revision: string
  history: WeightRecord[]
  memory_cache: boolean
}
export type WeightRequest = {
  revision: string
  operation: Operation | 'undo'
  ids?: number[]
  custom?: { id: number; weight: number }[]
  value?: string
  undo_of?: string
  include_disabled?: boolean
  include_zero?: boolean
}
export type WeightPlan = {
  revision: string
  changes: WeightChange[]
  skipped: number[]
  preview_token: string
}

const entry = z
  .string()
  .regex(/^\d{1,7}$/)
  .refine((s) => Number(s) >= 1 && Number(s) <= 1_000_000)
const factor = z
  .string()
  .regex(/^\d{1,7}(\.\d{1,4})?$/)
  .refine((s) => Number(s) > 0 && Number(s) <= 1_000_000)
export const weightSchema = z
  .object({
    operation: z.enum(operations),
    value: z.string(),
  })
  .refine(
    ({ operation, value }) => {
      if (operation === 'custom') return true
      if (operation === 'decrease_percent' && Number(value) > 100) return false
      const decimal = [
        'multiply',
        'divide',
        'increase_percent',
        'decrease_percent',
      ].includes(operation)
      return (decimal ? factor : entry).safeParse(value).success
    },
    { path: ['value'] }
  )
export type WeightForm = z.infer<typeof weightSchema>
export const validWeight = (value: string) => entry.safeParse(value).success

export interface WeightFilters {
  status: string
  name: string
  group: string
  model: string
  type: string
  tag: string
  owner: string
  priority: string
  min: string
  max: string
  ids: string
}
export const defaultFilters: WeightFilters = {
  status: 'enabled',
  name: '',
  group: '',
  model: '',
  type: '',
  tag: '',
  owner: '',
  priority: '',
  min: '',
  max: '',
  ids: '',
}
export const names = (csv: string) =>
  csv
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)

function matchesId(id: number, text: string) {
  let found = false
  for (const piece of text.split(/[,，]/)) {
    const match = /^#?(\d+)(?:\s*-\s*#?(\d+))?$/.exec(piece.trim())
    if (!match) return false
    const min = Number(match[1])
    const max = Number(match[2] || match[1])
    if (!min || max < min || !Number.isSafeInteger(max)) return false
    if (id >= min && id <= max) found = true
  }
  return found
}

export function filterWeights(
  items: WeightItem[],
  scope: number[] | null,
  f: WeightFilters
) {
  const selected = scope && new Set(scope)
  const key = f.name.trim().toLowerCase()
  return items.filter((c) => {
    if (selected && !selected.has(c.id)) return false
    if (f.status === 'enabled' && c.status !== 1) return false
    if (f.status === 'disabled' && c.status === 1) return false
    if (
      (f.status === '2' || f.status === '3') &&
      c.status !== Number(f.status)
    ) {
      return false
    }
    if (f.ids.trim() && !matchesId(c.id, f.ids)) return false
    if (key && !c.name.toLowerCase().includes(key) && String(c.id) !== key) {
      return false
    }
    if (f.group && !names(c.group).includes(f.group.trim())) return false
    if (f.model && !names(c.models).includes(f.model.trim())) return false
    if (f.tag && c.tag !== f.tag.trim()) return false
    if (f.type && c.type !== Number(f.type)) return false
    if (f.owner && c.owner_user_id !== Number(f.owner)) return false
    if (f.priority && c.priority !== Number(f.priority)) return false
    if (f.min && !(c.weight >= Number(f.min))) return false
    return !f.max || c.weight <= Number(f.max)
  })
}

// One selected group/model, relative to all routable channels of each priority.
// This is not a traffic forecast: pins, retries and endpoint filters can override it.
export function samePriorityShares(
  items: WeightItem[],
  changes: WeightChange[],
  group: string,
  model: string
) {
  const pending = new Map(changes.map((c) => [c.id, c.weight]))
  const candidates = items.filter(
    (c) =>
      c.routable &&
      names(c.group).includes(group) &&
      names(c.models).includes(model)
  )
  const totals = new Map<
    number,
    { before: number; after: number; count: number }
  >()
  for (const c of candidates) {
    const row = totals.get(c.priority) ?? { before: 0, after: 0, count: 0 }
    row.before += c.weight
    row.after += pending.get(c.id) ?? c.weight
    row.count++
    totals.set(c.priority, row)
  }
  const result = new Map<number, { before: number; after: number }>()
  for (const c of candidates) {
    const sum = totals.get(c.priority)
    if (!sum) continue
    result.set(c.id, {
      before: 100 * (sum.before ? c.weight / sum.before : 1 / sum.count),
      after:
        100 *
        (sum.after
          ? (pending.get(c.id) ?? c.weight) / sum.after
          : 1 / sum.count),
    })
  }
  return result
}
