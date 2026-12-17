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
import { toast } from 'sonner'
import { vi, expect, it } from 'vitest'

import { handleCopyChannel } from '@/features/channels/lib/channel-actions'
import {
  createUserSubscription,
  resetPlanSubscriptions,
  resetUserSubscriptionsByPlan,
  deleteUserSubscription,
  invalidateUserSubscription,
} from '@/features/subscriptions/api'
import { listWaffoPancakeCatalog } from '@/features/system-settings/integrations/waffo-pancake-api'
import { completeOrder } from '@/features/wallet/api'
import { api } from '@/lib/api'

it('binds all six financial mutations to a single-use header', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  const del = vi
    .spyOn(api, 'delete')
    .mockResolvedValue({ data: { success: true } })
  await completeOrder({ trade_no: 'trade' }, 'proof')
  await createUserSubscription(3, { plan_id: 2 }, 'proof')
  await invalidateUserSubscription(2, 'proof')
  await deleteUserSubscription(2, 'proof')
  await resetPlanSubscriptions(2, { advance_reset_time: false }, 'proof')
  await resetUserSubscriptionsByPlan(
    3,
    { plan_id: 2, advance_reset_time: true },
    'proof'
  )
  const config = {
    headers: { 'X-Security-Proof': 'proof' },
    singleUseAuthorization: true,
  }
  expect(post.mock.calls).toEqual([
    ['/api/user/topup/complete', { trade_no: 'trade' }, config],
    ['/api/subscription/admin/users/3/subscriptions', { plan_id: 2 }, config],
    [
      '/api/subscription/admin/user_subscriptions/2/invalidate',
      undefined,
      config,
    ],
    [
      '/api/subscription/admin/plans/2/subscriptions/reset',
      { advance_reset_time: false },
      config,
    ],
    [
      '/api/subscription/admin/users/3/subscriptions/reset',
      { plan_id: 2, advance_reset_time: true },
      config,
    ],
  ])
  expect(del).toHaveBeenCalledWith(
    '/api/subscription/admin/user_subscriptions/2',
    config
  )
})
it('posts catalog credentials in the body', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({ data: {} })
  await listWaffoPancakeCatalog('merchant', 'test key')
  expect(post).toHaveBeenCalledWith('/api/option/waffo-pancake/catalog', {
    merchant_id: 'merchant',
    private_key: 'test key',
  })
})
it('indicates disabled credentials-free clones', async () => {
  vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: true, data: { id: 4, requires_credentials: true } },
  })
  const success = vi.spyOn(toast, 'success')
  await handleCopyChannel(3, {})
  expect(success).toHaveBeenCalledWith(
    'Channel copied as disabled. Add credentials before enabling it.'
  )
})
