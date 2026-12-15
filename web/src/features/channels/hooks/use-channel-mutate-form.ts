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
import { useMutation } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import {
  createOwnedChannel,
  saveOwnedChannel,
} from '@/features/owned-channels/api'
import {
  isPlatformDisabled,
  launchNotice,
} from '@/features/owned-channels/lib/supplier-route'
import type { OwnedChannel } from '@/features/owned-channels/types'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { handleServerError } from '@/lib/handle-server-error'
import { createServerError } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { createChannel, updateChannel } from '../api'
import { ERROR_MESSAGES, SUCCESS_MESSAGES } from '../constants'
import {
  supplierChannelPatch,
  transformFormDataToCreatePayload,
  transformFormDataToUpdatePayload,
  type ChannelFormValues,
} from '../lib'
import { transformOwnedChannelFormToPayload } from '../lib/channel-form'
import type { Channel } from '../types'

type UseChannelMutateFormParams = {
  currentRow?: Channel | null
  owned?: { row?: OwnedChannel | null; routeEnabled?: boolean }
  getInitialForm: () => ChannelFormValues | undefined
  isEditing: boolean
  isMultiKeyChannel: boolean
  multiKeyStrategyChanged: boolean
  onSuccess: () => void
}

const SENSITIVE_UPDATE_FIELDS = [
  'type',
  'key',
  'base_url',
  'openai_organization',
  'param_override',
  'header_override',
  'setting',
  'settings',
  'other',
] satisfies (keyof Channel)[]

export function useChannelMutateForm(props: UseChannelMutateFormParams) {
  const { t } = useTranslation()
  const currentUser = useAuthStore((s) => s.auth.user)
  const canEditSensitive = hasPermission(
    currentUser,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.SENSITIVE_WRITE
  )

  return useMutation({
    gcTime: props.owned ? 0 : undefined,
    mutationFn: async (
      data: ChannelFormValues
    ): Promise<{ messageKey: string; channelId?: number; notice?: string }> => {
      if (props.owned) {
        const row = props.owned.row ?? undefined
        const payload = transformOwnedChannelFormToPayload(
          data,
          row,
          props.multiKeyStrategyChanged
        )
        const configureRoute = props.owned.routeEnabled
        if (row) {
          if (configureRoute) {
            if (data.priority !== (row.priority ?? 1)) {
              payload.priority = data.priority
            }
            if (data.group.join(',') !== (row.group ?? '')) {
              payload.group = data.group.join(',')
            }
            if (data.weight !== (row.weight ?? 0)) payload.weight = data.weight
            // A draft's first positive allocation would otherwise mean 'enable'.
            // Omit status on subsequent configuration-only edits.
            if (!row.owned_approved_at && (payload.weight ?? 0) > 0) {
              payload.status =
                !isPlatformDisabled(row) && data.status === 1 ? 1 : 2
            } else if (!isPlatformDisabled(row) && data.status !== row.status) {
              payload.status = data.status
            }
          }
          const result = await saveOwnedChannel(row.id, payload)
          if (result?.launches) {
            return {
              messageKey: SUCCESS_MESSAGES.UPDATED,
              notice: launchNotice(result),
            }
          }
        } else {
          const active = configureRoute && data.status === 1
          const routed = configureRoute && (active || (data.weight ?? 0) > 0)
          const response = await createOwnedChannel({
            ...payload,
            status: active ? 1 : 2,
            priority: configureRoute ? (data.priority ?? 1) : 1,
            ...(routed
              ? { group: data.group.join(','), weight: data.weight }
              : { weight: 0 }),
          })
          if (routed) {
            return {
              messageKey: SUCCESS_MESSAGES.CREATED,
              notice: launchNotice(response),
            }
          }
        }
        return {
          messageKey: row ? SUCCESS_MESSAGES.UPDATED : SUCCESS_MESSAGES.CREATED,
        }
      }
      if (props.isEditing && props.currentRow) {
        const initial = props.getInitialForm()
        const payload = initial?.owner_user_id
          ? supplierChannelPatch(data, initial, props.currentRow.id)
          : transformFormDataToUpdatePayload(data, props.currentRow.id)
        if (!data.key?.trim()) {
          delete payload.key
        }
        if (!canEditSensitive) {
          for (const field of SENSITIVE_UPDATE_FIELDS) {
            delete payload[field]
          }
        }
        const payloadWithKeyMode =
          canEditSensitive &&
          props.isMultiKeyChannel &&
          data.key?.trim() &&
          data.key_mode
            ? {
                ...payload,
                key_mode: data.key_mode,
              }
            : payload

        const sendKeyStrategy =
          canEditSensitive &&
          props.isMultiKeyChannel &&
          (!props.currentRow.owner_user_id || props.multiKeyStrategyChanged)
        const response = await updateChannel(props.currentRow.id, {
          ...payloadWithKeyMode,
          ...(sendKeyStrategy ? { multi_key_mode: data.multi_key_type } : {}),
        })
        if (!response.success) {
          throw createServerError(response, t(ERROR_MESSAGES.UPDATE_FAILED))
        }
        return { messageKey: SUCCESS_MESSAGES.UPDATED }
      }

      const payload = transformFormDataToCreatePayload(data)
      const response = await createChannel(payload)
      if (!response.success) {
        throw createServerError(response, t(ERROR_MESSAGES.CREATE_FAILED))
      }
      // A login plugin opens its login dialog on the new channel.
      return {
        messageKey: SUCCESS_MESSAGES.CREATED,
        channelId: response.data?.ids?.[0],
      }
    },
    onSuccess: (result) => {
      if (result.notice) toast.warning(t(result.notice))
      else toast.success(t(result.messageKey))
      props.onSuccess()
    },
    onError: (error: unknown) => {
      handleServerError(error, t(ERROR_MESSAGES.CREATE_FAILED))
    },
  })
}
