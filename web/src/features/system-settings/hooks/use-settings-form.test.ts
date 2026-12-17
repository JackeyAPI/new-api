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
import { act, renderHook } from '@testing-library/react'
import { it, expect, vi } from 'vitest'

import { useSettingsForm } from './use-settings-form'

it('saves whole arrays, preserves edits through a partial refresh and in-flight save', async () => {
  let finish = () => {}
  const onSubmit = vi.fn(
    () =>
      new Promise<void>((resolve) => {
        finish = resolve
      })
  )
  const initialProps = { name: 'a', list: ['x', 'y'] }
  const { result, rerender } = renderHook(
    (defaultValues: typeof initialProps) =>
      useSettingsForm({ defaultValues, onSubmit }),
    { initialProps }
  )
  act(() => {
    result.current.form.setValue('list.0', 'z', { shouldDirty: true })
    result.current.form.setValue('name', 'b', { shouldDirty: true })
  })
  let save: Promise<void>
  await act(async () => {
    save = result.current.handleSubmit()
    await Promise.resolve()
  })
  expect(onSubmit).toHaveBeenCalledWith(
    { name: 'b', list: ['z', 'y'] },
    { name: 'b', list: ['z', 'y'] }
  )
  rerender({ name: 'b', list: ['x', 'y'] })
  expect(result.current.form.getValues('list')).toEqual(['z', 'y'])
  act(() => result.current.form.setValue('name', 'c', { shouldDirty: true }))
  await act(async () => {
    finish()
    await save
  })
  expect(result.current.form.getValues('name')).toBe('c')
  expect(result.current.isDirty).toBe(true)
})
