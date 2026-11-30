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
import type { ColumnDef, PaginationState } from '@tanstack/react-table'
import { FileText, Key, Plus } from 'lucide-react'
import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { TruncatedCell } from '@/components/data-table'
import { SectionPageLayout } from '@/components/layout'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { CHANNEL_STATUS } from '@/features/channels/constants'
import { formatTimestamp } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

import {
  getOwnedChannels,
  setOwnedChannelStatus,
  testOwnedChannel,
} from './api'
import { ConsumptionDialog } from './components/consumption-dialog'
import { CreateChannelDialog } from './components/create-channel-dialog'
import { KeyDialog } from './components/key-dialog'
import { ResultsTable } from './components/results-table'
import { ServiceStatus } from './components/status'
import type { OwnedChannel } from './types'

type ActiveDialog =
  | { type: 'create' }
  | {
      type: 'keys' | 'consumption' | 'pause' | 'enable' | 'edit' | 'test'
      channel: OwnedChannel
    }

export function OwnedChannels() {
  const { t } = useTranslation()
  const userId = useAuthStore((state) => state.auth.user?.id)
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: 20,
  })
  const [dialog, setDialog] = useState<ActiveDialog | null>(null)
  const [search, setSearch] = useState('')
  const [name, setName] = useState('')
  const queryClient = useQueryClient()
  const query = useQuery({
    queryKey: ['owned-channels', userId, pagination, name],
    queryFn: () => getOwnedChannels(pagination, name),
  })
  const pause = useMutation({
    mutationFn: setOwnedChannelStatus,
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: () => {
      setDialog(null)
      toast.success(t('Saved successfully'))
      void queryClient.invalidateQueries({
        queryKey: ['owned-channels', userId],
      })
    },
  })
  const probe = useMutation({
    mutationFn: testOwnedChannel,
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: () => {
      setDialog(null)
      toast.success(t('All enabled keys passed connectivity checks'))
    },
  })
  const columns = useMemo<ColumnDef<OwnedChannel>[]>(
    () => [
      {
        accessorKey: 'name',
        header: t('Name'),
        cell: ({ row }) => (
          <div>
            <span>{row.original.name}</span>
            {row.original.owned_approved_at > 0 && (
              <details className='text-muted-foreground text-xs'>
                <summary className='cursor-pointer'>
                  {t('Approved configuration')}
                </summary>
                <p className='max-w-64 break-all'>{row.original.base_url}</p>
                {row.original.remark && <p>{row.original.remark}</p>}
                <p>{t('Contact the platform to change this configuration.')}</p>
              </details>
            )}
          </div>
        ),
      },
      {
        id: 'status',
        header: t('Status'),
        cell: ({ row }) => <ServiceStatus channel={row.original} />,
      },
      {
        id: 'models',
        header: t('Models'),
        cell: ({ row }) => (
          <div>
            <TruncatedCell className='max-w-56' tabIndex={0}>
              {row.original.models || '—'}
            </TruncatedCell>
            {Object.entries(row.original.model_mapping ?? {}).map(
              ([source, target]) => (
                <div
                  key={source}
                  className='text-muted-foreground max-w-56 text-xs break-all'
                >
                  {source} → {target}
                </div>
              )
            )}
          </div>
        ),
      },
      {
        id: 'lastCall',
        header: t('Last recorded call'),
        cell: ({ row }) => {
          const channel = row.original
          if (!channel.activity_available) return t('Unavailable')
          return channel.last_call_at
            ? formatTimestamp(channel.last_call_at)
            : t('No recorded calls')
        },
      },
      {
        id: 'actions',
        header: t('Actions'),
        cell: ({ row }) => {
          const channel = row.original
          return (
            <div className='flex min-w-40 flex-wrap items-center gap-1.5'>
              {!(channel.owned_approved_at > 0) && (
                <Button
                  size='sm'
                  variant='outline'
                  onClick={() => setDialog({ type: 'edit', channel })}
                >
                  {t('Edit')}
                </Button>
              )}
              <Button
                size='sm'
                variant='outline'
                onClick={() => setDialog({ type: 'test', channel })}
              >
                {t('Test connection')}
              </Button>
              <Button
                size='sm'
                variant='outline'
                onClick={() => setDialog({ type: 'keys', channel })}
              >
                <Key aria-hidden='true' />
                {t('Manage Keys')}
              </Button>
              <Button
                size='sm'
                variant='outline'
                onClick={() => setDialog({ type: 'consumption', channel })}
              >
                <FileText aria-hidden='true' />
                {t('Usage Logs')}
              </Button>
              {channel.status === CHANNEL_STATUS.ENABLED ? (
                <Button
                  size='sm'
                  variant='ghost'
                  onClick={() => setDialog({ type: 'pause', channel })}
                >
                  {t('Pause Channel')}
                </Button>
              ) : (
                <Button
                  size='sm'
                  variant='outline'
                  disabled={channel.platform_blocked}
                  onClick={() => setDialog({ type: 'enable', channel })}
                >
                  {t(
                    channel.platform_blocked ? 'Blocked by platform' : 'Enable'
                  )}
                </Button>
              )}
            </div>
          )
        },
      },
    ],
    [t]
  )

  return (
    <>
      <SectionPageLayout>
        <SectionPageLayout.Title>{t('My Channels')}</SectionPageLayout.Title>
        <SectionPageLayout.Actions>
          <Button onClick={() => setDialog({ type: 'create' })}>
            <Plus aria-hidden='true' />
            {t('Create Channel')}
          </Button>
        </SectionPageLayout.Actions>
        <SectionPageLayout.Content>
          <form
            className='mb-4 flex items-center gap-2'
            onSubmit={(event) => {
              event.preventDefault()
              setName(search.trim())
              setPagination((prev) => ({ ...prev, pageIndex: 0 }))
            }}
          >
            <Input
              className='max-w-xs'
              aria-label={t('Name')}
              placeholder={t('Name')}
              value={search}
              onChange={(event) => setSearch(event.target.value)}
            />
            <Button type='submit' variant='outline'>
              {t('Search')}
            </Button>
          </form>
          <ResultsTable
            columns={columns}
            data={query.data?.items ?? []}
            total={query.data?.total ?? 0}
            pagination={pagination}
            onPaginationChange={setPagination}
            loading={query.isPending}
            failed={query.isError}
            onRetry={() => {
              void query.refetch()
            }}
            emptyTitle={t('No channels found')}
          />
        </SectionPageLayout.Content>
      </SectionPageLayout>

      {(dialog?.type === 'create' || dialog?.type === 'edit') && (
        <CreateChannelDialog
          channel={dialog.type === 'edit' ? dialog.channel : undefined}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.type === 'keys' && (
        <KeyDialog channel={dialog.channel} onClose={() => setDialog(null)} />
      )}
      {dialog?.type === 'consumption' && (
        <ConsumptionDialog
          channel={dialog.channel}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.type === 'test' && (
        <ConfirmDialog
          open
          title={t('Test connection')}
          desc={t(
            'Send a short upstream request for each enabled key and model. Tests are excluded from usage statements.'
          )}
          confirmText={t('Run test')}
          isLoading={probe.isPending}
          onOpenChange={(open) => {
            if (!open && !probe.isPending) setDialog(null)
          }}
          handleConfirm={() => probe.mutate(dialog.channel.id)}
        />
      )}
      {(dialog?.type === 'pause' || dialog?.type === 'enable') && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !pause.isPending) setDialog(null)
          }}
          title={t(
            dialog.type === 'pause' ? 'Pause Channel' : 'Enable Channel'
          )}
          desc={
            dialog.type === 'pause' && dialog.channel.service_state === 'ready'
              ? t(
                  'Pausing removes this channel from routing as gateways synchronize. Active connections may close.'
                )
              : dialog.channel.name
          }
          confirmText={t(dialog.type === 'pause' ? 'Disable' : 'Enable')}
          destructive={dialog.type === 'pause'}
          isLoading={pause.isPending}
          handleConfirm={() =>
            pause.mutate({
              id: dialog.channel.id,
              status: dialog.type === 'pause' ? 2 : 1,
            })
          }
        />
      )}
    </>
  )
}
