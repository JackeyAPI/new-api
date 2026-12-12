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
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { afterEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { SettingsPageProvider } from '../../components/settings-page-context'
import { SystemBehaviorSection } from '../system-behavior-section'

function Fixture(props: { mode: 'exact' | 'fast' | 'off' }) {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  return (
    <>
      <div ref={setContainer} />
      <SettingsPageProvider actionsContainer={container}>
        <SystemBehaviorSection
          defaultValues={{
            DefaultCollapseSidebar: false,
            DemoSiteEnabled: true,
            SelfUseModeEnabled: false,
            GPTTokenEstimationMode: props.mode,
          }}
        />
      </SettingsPageProvider>
    </>
  )
}

afterEach(() => {
  vi.restoreAllMocks()
})

test.each([
  ['exact', 'fast'],
  ['fast', 'off'],
  ['off', 'exact'],
] as const)(
  'switching from %s to %s saves only the GPT mode after explicit confirmation',
  async (mode, next) => {
    const user = userEvent.setup()
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    render(
      <QueryClientProvider client={new QueryClient()}>
        <Fixture mode={mode} />
      </QueryClientProvider>
    )
    const select = screen.getByRole('combobox', {
      name: 'GPT input token estimation',
    })
    expect(select).toHaveValue(mode)
    await user.selectOptions(select, next)
    expect(select).toHaveFocus()
    expect(select).toHaveValue(next)
    if (next === 'off') {
      expect(select).toHaveAccessibleDescription(/may go unbilled/)
    } else {
      expect(select).not.toHaveAccessibleDescription(/may go unbilled/)
    }
    expect(put).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: 'Save Changes' }))
    await waitFor(() =>
      expect(put).toHaveBeenCalledExactlyOnceWith('/api/option/', {
        key: 'GPTTokenEstimationMode',
        value: next,
      })
    )
  }
)
