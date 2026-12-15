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
import { afterEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { AutomationClearDialog } from '../dialogs/automation-clear-dialog'

afterEach(() => vi.restoreAllMocks())

test('clearing a hold requires a one-use proof bound to the latest automation operation', async () => {
  const scope = 'admin.channel_automation.clear'
  const close = vi.fn()
  const user = userEvent.setup()
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        scope,
        methods: [{ method: '2fa', available: true }],
        oauth_providers: [],
        password_encryption_enabled: false,
      },
    },
  })
  const post = vi.spyOn(api, 'post').mockImplementation(async (path) => {
    if (path === '/api/verify') {
      return {
        data: {
          success: true,
          data: {
            proof_token: 'clear-proof',
            method: '2fa',
            scope,
            expires_at: Date.now() / 1000 + 60,
          },
        },
      }
    }
    return { data: { success: true } }
  })
  render(
    <QueryClientProvider client={new QueryClient()}>
      <AutomationClearDialog
        channelId={88}
        operationId='op-exact'
        close={close}
      />
    </QueryClientProvider>
  )
  await user.click(screen.getByRole('button', { name: 'Continue' }))
  await user.type(
    await screen.findByLabelText('Authenticator code or backup code'),
    '123456'
  )
  expect(post).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: 'Verify' }))
  await waitFor(() => expect(close).toHaveBeenCalledOnce())
  expect(post).toHaveBeenCalledWith(
    '/api/verify',
    expect.objectContaining({
      scope,
      context: { channel_id: 88, operation_id: 'op-exact' },
    }),
    expect.anything()
  )
  expect(post).toHaveBeenCalledWith(
    '/api/channel/sku-5648/automation-clear/88',
    { operation_id: 'op-exact' },
    expect.objectContaining({
      singleUseAuthorization: true,
      headers: { 'X-Security-Proof': 'clear-proof' },
    })
  )
})
