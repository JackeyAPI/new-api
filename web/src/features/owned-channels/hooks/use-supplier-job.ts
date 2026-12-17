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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { isAxiosError } from 'axios'
import { useEffect, useState } from 'react'
import { z } from 'zod'

import type { ApiResponse } from '@/features/auth/types'
import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import {
  createServerError,
  getServerErrorStatus,
  requireServerSuccess,
} from '@/lib/server-error-message'

type JobKind = 'test' | 'update_balance'

const taskId = z.string().regex(/^[a-zA-Z0-9_-]{1,128}$/)
const count = z.number().int().nonnegative()
const outcome = z.object({
  queried: count,
  succeeded: count.optional(),
  failed: count,
  skipped: count.optional(),
  failed_ids: z.array(count).nullish(),
  skipped_ids: z.array(count).nullish(),
  truncated: z.boolean().optional(),
  reasons: z.record(z.string(), count).nullish(),
  checks: z
    .object({ total: count, succeeded: count, failed: count, skipped: count })
    .nullish(),
})
const task = z.object({
  task_id: taskId,
  status: z.enum(['pending', 'running', 'succeeded', 'failed']),
  state: outcome
    .partial()
    .extend({ processed: count, total: count, progress: count.max(100) })
    .nullish(),
  result: outcome.nullish(),
  error: z.string().nullish(),
})

export type JobOutcome = z.infer<typeof outcome>

class InvalidJobProgress extends Error {}

// Remember only an opaque task ID in this tab. The server still verifies the
// owner of every poll. Browsers that prohibit storage can follow jobs in memory.
function resumeJob(key: string) {
  try {
    return taskId.safeParse(sessionStorage.getItem(key)).data
  } catch {
    return undefined
  }
}

function rememberJob(key: string, id: string, finished = false) {
  try {
    if (!finished) sessionStorage.setItem(key, id)
    else if (sessionStorage.getItem(key) === id) sessionStorage.removeItem(key)
  } catch {
    // A blocked or full store must never interrupt an active job.
  }
}

async function startJob(path: string, kind: JobKind) {
  try {
    const response = await api.post<ApiResponse<{ task_id: string }>>(path)
    const parsed = taskId.safeParse(
      requireServerSuccess(response.data).data?.task_id
    )
    if (!parsed.success) throw createServerError(response.data)
    return parsed.data
  } catch (error) {
    // A concurrent test already exists. Follow that task without replaying
    // the POST. Balance updates instead reply with started=false and its ID.
    if (
      kind === 'test' &&
      isAxiosError(error) &&
      error.response?.status === 409
    ) {
      const existing = error.response.data?.data
      const parsed = taskId.safeParse(existing?.task_id)
      if (existing?.type === 'supplier_channel_test' && parsed.success) {
        return parsed.data
      }
    }
    throw error
  }
}

export function useSupplierJob(owner: number, kind: JobKind) {
  const path = `/api/owned-channel/${kind}`
  const client = useQueryClient()
  const storageKey = `owned-channel:task:${owner}:${kind}`
  // A null ID keeps the unavailable notice visible without polling a lost task.
  const [id, setId] = useState<string | undefined | null>(() =>
    resumeJob(storageKey)
  )
  const start = useMutation({
    mutationFn: () => startJob(path, kind),
    retry: false,
    onSuccess: (nextId) => {
      rememberJob(storageKey, nextId)
      setId(nextId)
    },
    onError: (error) => handleServerError(error),
  })
  const progress = useQuery({
    queryKey: ['supplier-job', owner, kind, id],
    enabled: !!id,
    queryFn: async ({ signal }) => {
      const { data } = await api.get<ApiResponse<unknown>>(
        `${path}/task/${id}`,
        { signal }
      )
      const parsed = task.safeParse(requireServerSuccess(data)?.data)
      if (!parsed.success || parsed.data.task_id !== id) {
        throw new InvalidJobProgress()
      }
      return parsed.data
    },
    refetchInterval: (query) => {
      if (query.state.error) return false
      const status = query.state.data?.status
      return status === 'pending' || status === 'running' ? 2000 : false
    },
    staleTime: Infinity,
    gcTime: 0,
    refetchOnMount: 'always',
    retry: false,
    meta: { errorToast: false },
  })
  const status = progress.data?.status
  const done = status === 'succeeded' || status === 'failed'
  const errorStatus = getServerErrorStatus(progress.error)
  const unavailable =
    progress.error instanceof InvalidJobProgress ||
    errorStatus === 400 ||
    errorStatus === 403 ||
    errorStatus === 404
  useEffect(() => {
    if (id && (done || unavailable)) rememberJob(storageKey, id, true)
    if (id && unavailable) setId(null)
    if (done) {
      void client.invalidateQueries({ queryKey: ['owned-channels', owner] })
    }
  }, [client, owner, done, id, unavailable, storageKey])
  return {
    kind,
    start,
    progress,
    missing: id === null || unavailable,
    ignore: () => {
      if (id) rememberJob(storageKey, id, true)
      setId(undefined)
    },
    busy: start.isPending || (!!id && !done && !unavailable),
  }
}
