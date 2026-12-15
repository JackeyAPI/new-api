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
import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

import type {
  WeightPlan,
  WeightRequest,
  WeightSnapshot,
} from '../../lib/channel-weights'

type Response<T> = { success: boolean; data: T }
const endpoint = '/api/channel/weights'

export async function loadWeights() {
  const res = await api.get<Response<WeightSnapshot>>(endpoint, {
    disableDuplicate: true,
  })
  return requireServerSuccess(res.data).data
}

export async function previewWeights(request: WeightRequest) {
  const res = await api.post<Response<WeightPlan>>(
    `${endpoint}/preview`,
    request
  )
  return requireServerSuccess(res.data).data
}

export async function commitWeights(request: WeightRequest, token: string) {
  const res = await api.post<Response<WeightPlan>>(`${endpoint}/apply`, {
    ...request,
    preview_token: token,
  })
  return requireServerSuccess(res.data).data
}
