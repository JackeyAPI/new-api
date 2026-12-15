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
import { expect, it } from 'vitest'

import {
  defaultFilters,
  filterWeights,
  samePriorityShares,
  validWeight,
  weightSchema,
  type WeightItem,
} from '../channel-weights'

const item: WeightItem = {
  id: 91,
  name: 'Az-A',
  status: 1,
  priority: 1,
  group: 'A,B',
  models: 'M,N',
  type: 3,
  tag: 'partner',
  owner_user_id: 42,
  protected: false,
  routable: true,
  weight: 3,
}
const channels = [
  item,
  { ...item, id: 92, group: 'A', weight: 2 },
  { ...item, id: 93, priority: 2 },
  { ...item, id: 94, routable: false, status: 3 },
  { ...item, id: 95, group: 'AB', models: 'MN' },
]
it('combines checked or page IDs with exact group, model, type, tag, supplier and priority filters', () => {
  const filter = {
    ...defaultFilters,
    group: 'A',
    model: 'M',
    priority: '1',
    owner: '42',
    tag: 'partner',
    type: '3',
    name: 'az-a',
    min: '2',
    max: '3',
    ids: '91, 92-95',
  }
  expect(filterWeights(channels, null, filter)).toEqual(channels.slice(0, 2))
  expect(filterWeights(channels, [91, 94], filter)).toEqual([item])
  expect(filterWeights(channels, [], filter)).toEqual([])
  expect(filterWeights(channels, null, { ...filter, status: '3' })).toEqual([
    channels[3],
  ])
  expect(
    filterWeights(channels, null, { ...filter, ids: '91, 93-92' })
  ).toEqual([])
  expect(filterWeights(channels, null, { ...filter, owner: '7' })).toEqual([])
})

it('uses all routable peers on the same priority and excludes other groups and models', () => {
  const changes = [{ id: 91, previous: 3, weight: 30 }]
  const shares = samePriorityShares(channels, changes, 'A', 'M')
  expect(shares.size).toBe(3)
  expect(shares.get(91)).toEqual({ before: 60, after: 93.75 })
  expect(shares.get(92)).toEqual({ before: 40, after: 6.25 })
  expect(shares.get(93)).toEqual({ before: 100, after: 100 })
  expect(samePriorityShares(channels, changes, 'B', 'N').get(91)).toEqual({
    before: 100,
    after: 100,
  })
})
it('preserves relative shares across a uniform tenfold increase', () => {
  const changes = channels.map((c) => ({
    id: c.id,
    previous: c.weight,
    weight: c.weight * 10,
  }))
  expect(samePriorityShares(channels, changes, 'A', 'M').get(91)).toEqual({
    before: 60,
    after: 60,
  })
})

it.each([
  ['multiply', '0.0001', true],
  ['multiply', '-1', false],
  ['divide', '0', false],
  ['divide', '1.00001', false],
  ['increase_percent', '10.5', true],
  ['decrease_percent', '100', true],
  ['decrease_percent', '100.1', false],
  ['add', '2.5', false],
  ['subtract', '1', true],
  ['set', '1e3', false],
  ['cap', '1000001', false],
  ['floor', '1000000', true],
  ['custom', '', true],
])('validates %s (%s)', (operation, value, expected) => {
  expect(weightSchema.safeParse({ operation, value }).success).toBe(expected)
})
it('rejects invalid weights in individual edits', () => {
  for (const value of ['0', '', '-1', '1.5', '1e5', '1000001', '00000001']) {
    expect(validWeight(value)).toBe(false)
  }
  expect(validWeight('1000000')).toBe(true)
})
