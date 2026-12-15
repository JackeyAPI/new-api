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
import type { Table } from '@tanstack/react-table'
import { Power, PowerOff, Tag, Trash2 } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { DataTableBulkActions } from '@/components/data-table'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import {
  handleServerError,
  markServerErrorHandled,
} from '@/lib/handle-server-error'
import { getServerErrorStatus } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import {
  applyOwnedBatch,
  getBlockedEnable,
  getOwnedTagMembers,
  type BlockedEnable,
  type OwnedBatch,
} from '../api'
import { isPlatformDisabled } from '../lib/supplier-route'
import type { OwnedChannel } from '../types'

type Selection =
  | { action: 'enable' | 'pause' | 'delete' | 'tag'; ids: number[] }
  | { action: 'tagEnable' | 'tagPause'; tag: string }

function useActionNames() {
  const { t } = useTranslation()
  return {
    enable: t('Enable selected channels'),
    pause: t('Disable selected channels'),
    delete: t('Delete selected channels'),
    tag: t('Set tag for selected channels'),
    tagEnable: t('Enable by tag'),
    tagPause: t('Disable by tag'),
  }
}

type Props = { table: Table<OwnedChannel> }

export function OwnedBulkActions({ table }: Props) {
  const { t } = useTranslation()
  const titles = useActionNames()
  const [pending, setPending] = useState<Selection | null>(null)
  const selected = table.getState().rowSelection
  const ids = Object.keys(selected)
    .filter((id) => selected[id])
    .map(Number)
  return (
    <>
      <DataTableBulkActions
        table={table}
        entityName={t('Channel')}
        placement='inline'
        selectedCount={ids.length}
      >
        {(
          [
            ['enable', Power, t('Enable')],
            ['pause', PowerOff, t('Disable')],
            ['tag', Tag, t('Tag')],
            ['delete', Trash2, t('Delete')],
          ] as const
        ).map(([action, Icon, label]) => (
          <Button
            key={action}
            size='sm'
            className='max-sm:size-7 max-sm:p-0'
            variant={action === 'delete' ? 'destructive' : 'ghost'}
            aria-label={titles[action]}
            title={titles[action]}
            onClick={() => setPending({ action, ids })}
          >
            <Icon aria-hidden />
            <span className='hidden sm:inline'>{label}</span>
          </Button>
        ))}
      </DataTableBulkActions>
      {pending && (
        <BulkConfirm
          table={table}
          pending={pending}
          close={() => setPending(null)}
        />
      )}
    </>
  )
}

export function OwnedTagActions({ table, tag }: Props & { tag: string }) {
  const titles = useActionNames()
  const [pending, setPending] = useState<Selection | null>(null)
  return (
    <>
      {(['tagEnable', 'tagPause'] as const).map((action) => (
        <Button
          key={action}
          size='sm'
          variant='outline'
          onClick={() => setPending({ action, tag })}
        >
          {titles[action]}
        </Button>
      ))}
      {pending && (
        <BulkConfirm
          table={table}
          pending={pending}
          close={() => setPending(null)}
        />
      )}
    </>
  )
}

function BulkConfirm({
  table,
  pending,
  close,
}: Props & { pending: Selection; close: () => void }) {
  const userId = useAuthStore((state) => state.auth.user?.id)
  const { t } = useTranslation()
  const titles = useActionNames()
  const client = useQueryClient()
  const { action } = pending
  const [value, setValue] = useState('')
  const [clear, setClear] = useState(false)
  const [blocked, setBlocked] = useState<BlockedEnable>()
  const tag = 'tag' in pending ? pending.tag : ''
  // Freeze the exact list shown to the user. The server verifies membership again under lock.
  const preview = useQuery({
    queryKey: ['owned-tag-preview', userId, tag],
    enabled: !!tag,
    queryFn: ({ signal }) => getOwnedTagMembers(tag, signal),
    retry: false,
    staleTime: Infinity,
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })
  const ids = 'ids' in pending ? pending.ids : (preview.data ?? [])
  const change = useMutation({
    mutationFn: applyOwnedBatch,
    retry: false,
    meta: { errorToast: false },
    onSuccess: () => {
      table.resetRowSelection()
      close()
      toast.success(t('Saved successfully'))
      void client.invalidateQueries({ queryKey: ['owned-channels', userId] })
    },
    onError: (error, request) => {
      if (tag && getServerErrorStatus(error) === 409) {
        toast.warning(t('The tag changed. Review the channels again.'))
        close()
        void client.invalidateQueries({ queryKey: ['owned-channels', userId] })
        return
      }
      const details = getBlockedEnable(error, request)
      if (details) {
        markServerErrorHandled(error)
        setBlocked(details)
        return
      }
      handleServerError(error)
    },
  })
  // For cross-page and tag selections, only the server sees the full snapshot.
  let report = blocked
  if (action === 'enable' && !report) {
    const selected = table.getSelectedRowModel().rows
    if (selected.length === ids.length) {
      const held = selected
        .filter((row) => isPlatformDisabled(row.original))
        .map((row) => ({
          id: row.original.id,
          reason: 'platform_blocked' as const,
        }))
        .sort((a, b) => a.id - b.id)
      if (held.length) {
        report = { blocked: held.slice(0, 20), total: held.length }
      }
    }
  }
  const disabled =
    !!report ||
    !ids.length ||
    (!!tag && !preview.isSuccess) ||
    (action === 'delete' && value !== String(ids.length)) ||
    (action === 'tag' && !clear && !value.trim())
  function confirm() {
    if (disabled || change.isPending) return
    let request: OwnedBatch
    if (action === 'tag') {
      request = { action, ids, tag: clear ? null : value.trim() }
    } else if (action === 'tagEnable' || action === 'tagPause') {
      request = { action, ids, tag }
    } else request = { action, ids }
    change.mutate(request)
  }
  return (
    <ConfirmDialog
      open
      onOpenChange={(open) => {
        if (!open && !change.isPending) close()
      }}
      title={titles[action]}
      desc={
        <div className='space-y-2'>
          {tag && (
            <p className='break-all'>
              {t(
                'Confirm all channels tagged “{{tag}}”, including those outside the current filters.',
                { tag }
              )}
            </p>
          )}
          {tag && preview.isPending && <p role='status'>{t('Loading...')}</p>}
          {tag && preview.isError && <p role='alert'>{t('Unavailable')}</p>}
          {tag && preview.isSuccess && !ids.length && (
            <p>{t('No Channels Found')}</p>
          )}
          {!!ids.length && (
            <>
              <p>
                {t('Channel IDs')} · {ids.length}
              </p>
              <p className='max-h-32 overflow-y-auto break-words tabular-nums'>
                {ids.map((id) => `#${id}`).join(', ')}
              </p>
            </>
          )}
          {action === 'delete' && (
            <p>
              {t(
                'After deletion you can no longer see the selected channels’ past usage in the supplier portal. Export your logs first.'
              )}
            </p>
          )}
          {(action === 'pause' || action === 'tagPause') && (
            <p>
              {t(
                'Pausing removes this channel from routing as gateways synchronize. Active connections may close.'
              )}
            </p>
          )}
        </div>
      }
      isLoading={change.isPending}
      disabled={disabled}
      destructive={
        action === 'delete' || action === 'pause' || action === 'tagPause'
      }
      handleConfirm={confirm}
    >
      {report && <BlockedChannels report={report} />}
      {action === 'tag' && (
        <>
          <Input
            aria-label={t('Tag')}
            placeholder={t('Tag')}
            maxLength={255}
            disabled={clear || change.isPending}
            value={value}
            onChange={(event) => setValue(event.target.value)}
          />
          <Label>
            <Checkbox
              checked={clear}
              onCheckedChange={setClear}
              disabled={change.isPending}
            />
            {t('Clear tag')}
          </Label>
        </>
      )}
      {action === 'delete' && (
        <div className='space-y-2'>
          <Label htmlFor='owned-delete-count'>
            {t('Enter {{count}} to confirm deletion.', { count: ids.length })}
          </Label>
          <Input
            id='owned-delete-count'
            inputMode='numeric'
            autoComplete='off'
            disabled={change.isPending}
            value={value}
            onChange={(event) => setValue(event.target.value)}
          />
        </div>
      )}
    </ConfirmDialog>
  )
}

const reasons = {
  platform_blocked: 'Disabled by platform',
  route_incomplete: 'Incomplete routing configuration',
  model_or_key_missing: 'Missing model or enabled key',
}

function BlockedChannels(props: { report: BlockedEnable }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { blocked, total } = props.report
  return (
    <Alert variant='destructive'>
      <AlertTitle>
        {t('Unable to enable this batch. No changes were made.')}
      </AlertTitle>
      <AlertDescription>
        {total > blocked.length && (
          <p>
            {t('Showing the first {{shown}} of {{total}} blocked channels.', {
              shown: formatNumber(blocked.length, locale),
              total: formatNumber(total, locale),
            })}
          </p>
        )}
        <ul className='grid max-h-48 gap-1 overflow-y-auto' tabIndex={0}>
          {blocked.map((item) => (
            <li key={item.id}>
              #{item.id} · {t(reasons[item.reason])}
            </li>
          ))}
        </ul>
      </AlertDescription>
    </Alert>
  )
}
