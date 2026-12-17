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
import { it, expect } from 'vitest'

import { parseLogOther } from './format'

it('reuses parsed JSON for a row and evicts it when the source changes', () => {
  const row = { other: '{"cache_tokens":123}' }
  const parsed = parseLogOther(row.other, row)
  expect(parsed?.cache_tokens).toBe(123)
  expect(parseLogOther(row.other, row)).toBe(parsed)
  expect(parseLogOther(row.other, { ...row })).not.toBe(parsed)
  row.other = '{"cache_tokens":99}'
  expect(parseLogOther(row.other, row)?.cache_tokens).toBe(99)
})
