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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import { it, expect, vi } from 'vitest'

import { api } from '@/lib/api'

import { useUpdateOption } from './use-update-option'

it('refreshes status and settings when two unrelated option writes settle together', async () => {
  const client = new QueryClient()
  const refresh = vi.spyOn(client, 'invalidateQueries')
  vi.spyOn(api, 'put').mockResolvedValue({ data: { success: true } })
  const { result } = renderHook(useUpdateOption, {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  })
  await act(async () => {
    await Promise.all([
      result.current.mutateAsync({ key: 'SystemName', value: 'system' }),
      result.current.mutateAsync({ key: 'Footer', value: 'footer' }),
    ])
  })
  await waitFor(() =>
    expect(refresh).toHaveBeenCalledWith({ queryKey: ['status'] })
  )
  expect(refresh).toHaveBeenCalledWith({ queryKey: ['system-options'] })
})
