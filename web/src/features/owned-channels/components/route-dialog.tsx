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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useForm } from 'react-hook-form'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import { formatPercent } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'

import { previewSupplierRoute, setSupplierRoute } from '../api'
import {
  isPlatformDisabled,
  launchNotice,
  routeSchema,
} from '../lib/supplier-route'
import type { OwnedChannel, SupplierGrant } from '../types'
import { RouteControls } from './route-controls'

export function SupplierRouteDialog(props: {
  grant: SupplierGrant
  channel: OwnedChannel
  close: () => void
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const approved = props.channel.owned_approved_at > 0
  const cap = props.grant.max_weight
  const held = isPlatformDisabled(props.channel)
  const [requestedEnabled, setEnabled] = useState(
    !approved || props.channel.status === 1
  )
  const enabled = !held && requestedEnabled
  const initialGroups =
    props.grant.groups.length === 1 ? props.grant.groups : []
  const schema = routeSchema(cap, props.grant.groups)
  const form = useForm({
    resolver: zodResolver(schema),
    defaultValues: {
      groups: props.channel.group
        ? props.channel.group.split(',')
        : initialGroups,
      priority: props.channel.priority ?? 1,
      weight: props.channel.weight ?? 0,
    },
  })
  const mutation = useMutation({
    mutationFn: (route: {
      group: string
      weight: number
      priority: number
      status: number
    }) => setSupplierRoute(props.channel.id, route),
    retry: false,
    onError: (error) => handleServerError(error),
    onSuccess: (result) => {
      const notice = launchNotice(result)
      if (notice) toast.warning(t(notice))
      else toast.success(t('Saved successfully'))
      props.close()
    },
    onSettled: () =>
      void client.invalidateQueries({
        queryKey: ['owned-channels', props.grant.owner_user_id],
      }),
  })
  const pending = mutation.isPending
  const errors = form.formState.errors
  const weight = form.watch('weight')
  const groups = form.watch('groups')
  const priority = form.watch('priority') ?? 1
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !pending) props.close()
      }}
      title={approved || held ? t('Adjust weight') : t('Launch channel')}
      description={`#${props.channel.id} · ${props.channel.name}`}
      contentClassName='sm:max-w-md'
      showCloseButton={!pending}
    >
      <form
        noValidate
        className='space-y-4'
        onSubmit={form.handleSubmit((data) =>
          mutation.mutate({
            group: data.groups.join(','),
            weight: data.weight,
            priority: data.priority ?? 1,
            status: enabled ? 1 : 2,
          })
        )}
      >
        <RouteControls
          grant={props.grant}
          max={cap}
          priority={priority}
          onPriority={(value) =>
            form.setValue('priority', value, { shouldValidate: true })
          }
          enabled={enabled}
          platformDisabled={held}
          toggle={setEnabled}
          disabled={pending}
          selected={groups}
          weight={weight}
          errors={{
            groups: !!errors.groups,
            weight: !!errors.weight,
            priority: !!errors.priority,
          }}
          onGroups={(value) =>
            form.setValue('groups', value, { shouldValidate: true })
          }
          onWeight={(value) =>
            form.setValue('weight', value, { shouldValidate: true })
          }
        />
        <SharePreview
          key={JSON.stringify([
            props.channel.id,
            groups,
            weight,
            priority,
            enabled,
          ])}
          id={props.channel.id}
          group={groups.join(',')}
          weight={weight}
          priority={priority}
          disabled={
            !enabled ||
            pending ||
            !schema.safeParse({ groups, weight, priority }).success
          }
        />
        <div className='flex justify-end gap-2'>
          <Button
            variant='outline'
            type='button'
            onClick={props.close}
            disabled={pending}
          >
            {t('Cancel')}
          </Button>
          <Button type='submit' disabled={pending} aria-busy={pending}>
            {approved || !enabled ? t('Save changes') : t('Launch channel')}
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

// Remount on every target edit. A late preview cannot overwrite the new target.
function SharePreview(props: {
  id: number
  group: string
  weight: number
  priority: number
  disabled: boolean
}) {
  const { t } = useTranslation()
  const preview = useMutation({
    mutationFn: () =>
      previewSupplierRoute(props.id, {
        group: props.group,
        weight: props.weight,
        priority: props.priority,
      }),
    retry: false,
    gcTime: 0,
    meta: { errorToast: false },
  })
  return (
    <div className='space-y-2 text-sm'>
      <Button
        type='button'
        variant='outline'
        size='sm'
        disabled={props.disabled || preview.isPending}
        aria-busy={preview.isPending}
        onClick={() => preview.mutate()}
      >
        {t('Preview traffic shares')}
      </Button>
      <div aria-live='polite' className='space-y-2'>
        {preview.isError && <p>{t('Preview unavailable')}</p>}
        {preview.isSuccess &&
          (preview.data.length === 0 ? (
            <p>{t('No data')}</p>
          ) : (
            <>
              <p className='text-muted-foreground text-xs'>
                {t('Same-priority share')}
              </p>
              {preview.data.some((row) => row.alert) && (
                <p className='text-warning text-xs'>
                  {t(
                    'A rise of at least 10 percentage points in 5 minutes triggers a warning only.'
                  )}
                </p>
              )}
              <ul className='max-h-48 space-y-2 overflow-y-auto'>
                {preview.data.map((row) => (
                  <li
                    key={JSON.stringify([row.group, row.model])}
                    className='space-y-1 rounded-md border p-2 text-xs'
                  >
                    <p className='font-medium break-all'>
                      {row.group} · {row.model}
                    </p>
                    <dl className='grid grid-cols-[1fr_auto] gap-x-2 tabular-nums'>
                      <dt>{t('Selected channel')}</dt>
                      <dd>
                        {formatPercent(row.before_pct)} →{' '}
                        {formatPercent(row.after_pct)}
                      </dd>
                      <dt>{t('All my channels')}</dt>
                      <dd>
                        {formatPercent(row.owner_before_pct)} →{' '}
                        {formatPercent(row.owner_after_pct)}
                      </dd>
                    </dl>
                  </li>
                ))}
              </ul>
            </>
          ))}
      </div>
    </div>
  )
}
