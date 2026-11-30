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
import { zodResolver } from '@hookform/resolvers/zod'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { z } from 'zod'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import {
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
} from '@/components/ui/field'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Textarea } from '@/components/ui/textarea'
import { CHANNEL_STATUS } from '@/features/channels/constants'
import { handleServerError } from '@/lib/handle-server-error'
import { getServerErrorMessage } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { getOwnedChannelKeys, updateOwnedChannelKeys } from '../api'
import type { KeyStrategy, KeyUpdate, OwnedChannel } from '../types'
import { DisableDetails, OwnedChannelStatus } from './status'

type KeyDialogProps = {
  channel: OwnedChannel
  onClose: () => void
}

type PendingKeyUpdate =
  | { action: 'replace'; keys: string }
  | {
      action: 'delete' | 'disable'
      key_id: string
      hint: string
      last: boolean
    }

const schema = z.object({ keys: z.string().trim().min(1) })

export function KeyDialog(props: KeyDialogProps) {
  const { t } = useTranslation()
  const id = useId()
  const userId = useAuthStore((state) => state.auth.user?.id)
  const queryClient = useQueryClient()
  const channelId = props.channel.id
  const queryKey = ['owned-channel-keys', userId, channelId]
  const keysQuery = useQuery({
    queryKey,
    queryFn: () => getOwnedChannelKeys(channelId),
  })
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { keys: '' },
  })
  const [updateMode, setUpdateMode] = useState<'append' | 'replace'>('append')
  const [pending, setPending] = useState<PendingKeyUpdate | null>(null)
  const update = useMutation({
    mutationFn: (operation: KeyUpdate) =>
      updateOwnedChannelKeys(channelId, {
        ...operation,
        expected_base_url: props.channel.base_url,
        expected_type: props.channel.type,
      }),
    gcTime: 0,
    meta: { errorToast: false },
    onError: (error, operation) => {
      if (operation.action === 'append' || operation.action === 'replace') {
        form.setError('keys', {
          type: 'verification',
          message: getServerErrorMessage(error),
        })
      } else {
        handleServerError(error)
      }
    },
    onSuccess: async () => {
      toast.success(t('API Key updated successfully'))
      await Promise.all([
        queryClient.invalidateQueries({ queryKey }),
        queryClient.invalidateQueries({ queryKey: ['owned-channels', userId] }),
      ])
    },
    onSettled: (_result, error, operation) => {
      setPending(null)
      if (operation.action === 'append' || operation.action === 'replace') {
        if (!error) form.reset()
        update.reset()
      }
    },
  })

  const keyList = keysQuery.data
  const enabledCount = keyList?.keys.filter(
    (key) => key.status === CHANNEL_STATUS.ENABLED
  ).length

  function confirmPending() {
    if (pending?.action === 'replace') {
      update.mutate({ action: 'replace', keys: pending.keys })
    } else if (pending) {
      update.mutate({ action: pending.action, key_id: pending.key_id })
    }
  }

  function describeConfirmation(operation: PendingKeyUpdate) {
    if (operation.action !== 'replace') {
      return operation.last
        ? t(
            'This is the last enabled key. Continuing removes this channel from service.'
          )
        : operation.hint
    }
    return (
      <div className='space-y-2'>
        {props.channel.service_state === 'ready' && (
          <p className='text-destructive'>
            {t(
              'After verification, new requests on this live channel will use the replacement keys.'
            )}
          </p>
        )}
        <p>
          {t(
            'All new keys must pass verification before replacing the current keys. A failed test keeps the current keys in service.'
          )}
        </p>
      </div>
    )
  }

  return (
    <>
      <Dialog
        open
        onOpenChange={(open) => {
          if (!open && !update.isPending) props.onClose()
        }}
        title={t('Manage Keys')}
        description={props.channel.name}
      >
        {keysQuery.isPending && <LoadingState />}
        {keysQuery.isError && (
          <ErrorState
            description={getServerErrorMessage(keysQuery.error)}
            onRetry={() => {
              void keysQuery.refetch()
            }}
          />
        )}
        {keyList && (
          <div className='space-y-4'>
            {keyList.keys.length === 0 ? (
              <p className='text-muted-foreground text-sm'>
                {t('No keys found')}
              </p>
            ) : (
              <ul className='divide-y rounded-lg border'>
                {keyList.keys.map((key) => {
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
                        variant='outline'
                        size='sm'
                        disabled={update.isPending}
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
                        variant='ghost'
                        size='sm'
                        disabled={update.isPending || keyList.keys.length === 1}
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

            {keyList.multi_key && (
              <Field>
                <FieldLabel htmlFor={`${id}-strategy`}>
                  {t('Multi-Key Strategy')}
                </FieldLabel>
                <NativeSelect
                  id={`${id}-strategy`}
                  value={keyList.strategy}
                  disabled={update.isPending}
                  onChange={(event) =>
                    update.mutate({
                      action: 'strategy',
                      strategy: event.target.value as KeyStrategy,
                    })
                  }
                >
                  <NativeSelectOption value='random'>
                    {t('Random')}
                  </NativeSelectOption>
                  <NativeSelectOption value='polling'>
                    {t('Polling')}
                  </NativeSelectOption>
                </NativeSelect>
              </Field>
            )}

            <form
              className='space-y-4 border-t pt-4'
              onSubmit={form.handleSubmit((values) => {
                if (updateMode === 'replace') {
                  setPending({ action: 'replace', keys: values.keys })
                } else {
                  update.mutate({ action: 'append', keys: values.keys })
                }
              })}
            >
              <Field>
                <FieldLabel htmlFor={`${id}-key-mode`}>
                  {t('Key Update Mode')}
                </FieldLabel>
                <NativeSelect
                  id={`${id}-key-mode`}
                  value={updateMode}
                  disabled={update.isPending}
                  onChange={(event) =>
                    setUpdateMode(
                      event.target.value === 'replace' ? 'replace' : 'append'
                    )
                  }
                >
                  <NativeSelectOption value='append'>
                    {t('Append')}
                  </NativeSelectOption>
                  <NativeSelectOption value='replace'>
                    {t('Replace all existing keys')}
                  </NativeSelectOption>
                </NativeSelect>
              </Field>
              <Field data-invalid={Boolean(form.formState.errors.keys)}>
                <FieldLabel htmlFor={`${id}-keys`}>{t('API Key')}</FieldLabel>
                <Textarea
                  id={`${id}-keys`}
                  {...form.register('keys')}
                  autoComplete='off'
                  autoCapitalize='off'
                  spellCheck={false}
                  aria-invalid={Boolean(form.formState.errors.keys)}
                  aria-describedby={`${id}-key-hint`}
                  disabled={update.isPending}
                  required
                />
                <FieldDescription id={`${id}-key-hint`}>
                  {t('One API key per line')}
                </FieldDescription>
                {form.formState.errors.keys && (
                  <FieldError>
                    {form.formState.errors.keys.type === 'verification'
                      ? form.formState.errors.keys.message
                      : t('API key is required')}
                  </FieldError>
                )}
              </Field>
              <Button type='submit' disabled={update.isPending}>
                {updateMode === 'replace'
                  ? t('Verify and replace')
                  : t('Verify and append')}
              </Button>
            </form>
          </div>
        )}
      </Dialog>

      {pending && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !update.isPending) setPending(null)
          }}
          title={t(
            {
              replace: 'Replace all existing keys',
              delete: 'Delete this key?',
              disable: 'Disable',
            }[pending.action]
          )}
          desc={describeConfirmation(pending)}
          destructive
          isLoading={update.isPending}
          confirmText={t(
            {
              replace: 'Verify and replace',
              delete: 'Delete',
              disable: 'Disable',
            }[pending.action]
          )}
          handleConfirm={confirmPending}
        />
      )}
    </>
  )
}
