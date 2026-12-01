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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { CHANNEL_STATUS } from '@/features/channels/constants'
import { handleServerError } from '@/lib/handle-server-error'
import { getServerErrorMessage } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { updateOwnedChannelKeys } from '../api'
import type { KeyUpdate, OwnedChannel, OwnedKeyList } from '../types'
import { DisableDetails, OwnedChannelStatus } from './status'

type PendingKeyUpdate = {
  action: 'delete' | 'disable'
  key_id: string
  hint: string
  last: boolean
}

export function OwnedKeyListPanel({
  channel,
  list,
  isLoading,
  error,
  retry,
  disabled,
}: {
  channel: OwnedChannel
  list?: OwnedKeyList
  isLoading: boolean
  error: Error | null
  retry: () => void
  disabled: boolean
}) {
  const { t } = useTranslation()
  const userId = useAuthStore((state) => state.auth.user?.id)
  const queryClient = useQueryClient()
  const [pending, setPending] = useState<PendingKeyUpdate | null>(null)
  const update = useMutation({
    mutationFn: (operation: KeyUpdate) =>
      updateOwnedChannelKeys(channel.id, {
        ...operation,
        expected_base_url: channel.base_url,
        expected_type: channel.type,
      }),
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: async () => {
      toast.success(t('API Key updated successfully'))
      await Promise.all([
        queryClient.invalidateQueries({
          queryKey: ['owned-channel-keys', userId, channel.id],
        }),
        queryClient.invalidateQueries({ queryKey: ['owned-channels', userId] }),
      ])
    },
    onSettled: () => setPending(null),
  })

  const enabledCount = list?.keys.filter(
    (key) => key.status === CHANNEL_STATUS.ENABLED
  ).length

  if (isLoading) return <LoadingState />
  if (error) {
    return (
      <ErrorState description={getServerErrorMessage(error)} onRetry={retry} />
    )
  }
  if (!list) return null

  return (
    <>
      {list.keys.length === 0 ? (
        <p className='text-muted-foreground text-sm'>{t('No keys found')}</p>
      ) : (
        <ul
          aria-label={t('Manage Keys')}
          className='divide-y rounded-lg border'
        >
          {list.keys.map((key) => {
            const isEnabled = key.status === CHANNEL_STATUS.ENABLED
            const toggleAction = isEnabled ? 'disable' : 'enable'
            const toggleLabel = isEnabled ? t('Disable') : t('Enable')

            return (
              <li
                key={key.id}
                className='flex flex-wrap items-center gap-2 px-3 py-2'
              >
                <code className='min-w-0 grow break-all'>{key.hint}</code>
                <OwnedChannelStatus status={key.status} />
                <DisableDetails
                  reason={key.disable_reason}
                  at={key.disabled_at}
                />
                <Button
                  type='button'
                  variant='outline'
                  size='sm'
                  disabled={disabled || update.isPending}
                  aria-label={`${toggleLabel} ${key.hint}`}
                  onClick={() =>
                    isEnabled && enabledCount === 1
                      ? setPending({
                          action: 'disable',
                          key_id: key.id,
                          hint: key.hint,
                          last: true,
                        })
                      : update.mutate({
                          action: toggleAction,
                          key_id: key.id,
                        })
                  }
                >
                  {toggleLabel}
                </Button>
                <Button
                  type='button'
                  variant='ghost'
                  size='sm'
                  disabled={
                    disabled || update.isPending || list.keys.length === 1
                  }
                  aria-label={`${t('Delete')} ${key.hint}`}
                  onClick={() =>
                    setPending({
                      action: 'delete',
                      key_id: key.id,
                      hint: key.hint,
                      last: isEnabled && enabledCount === 1,
                    })
                  }
                >
                  {t('Delete')}
                </Button>
              </li>
            )
          })}
        </ul>
      )}

      {pending && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !update.isPending) setPending(null)
          }}
          title={
            pending.action === 'delete' ? t('Delete this key?') : t('Disable')
          }
          desc={
            pending.last
              ? t(
                  'This is the last enabled key. Continuing removes this channel from service.'
                )
              : pending.hint
          }
          destructive
          isLoading={update.isPending}
          confirmText={pending.action === 'delete' ? t('Delete') : t('Disable')}
          handleConfirm={() =>
            update.mutate({
              action: pending.action,
              key_id: pending.key_id,
            })
          }
        />
      )}
    </>
  )
}
