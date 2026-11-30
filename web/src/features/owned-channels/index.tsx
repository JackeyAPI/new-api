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
import { CHANNEL_STATUS } from '@/features/channels/constants'
import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

import { getOwnedChannels, pauseOwnedChannel } from './api'
import { ConsumptionDialog } from './components/consumption-dialog'
import { CreateChannelDialog } from './components/create-channel-dialog'
import { KeyDialog } from './components/key-dialog'
import { ResultsTable } from './components/results-table'
import { OwnedChannelStatus } from './components/status'
import type { OwnedChannel } from './types'

type ActiveDialog =
  | { type: 'create' }
  | { type: 'keys' | 'consumption' | 'pause'; channel: OwnedChannel }

export function OwnedChannels() {
  const { t } = useTranslation()
  const userId = useAuthStore((state) => state.auth.user?.id)
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: 20,
  })
  const [dialog, setDialog] = useState<ActiveDialog | null>(null)
  const queryClient = useQueryClient()
  const query = useQuery({
    queryKey: ['owned-channels', userId, pagination],
    queryFn: () => getOwnedChannels(pagination),
  })
  const pause = useMutation({
    mutationFn: pauseOwnedChannel,
    meta: { errorToast: false },
    onError: (error) => handleServerError(error),
    onSuccess: () => {
      setDialog(null)
      toast.success(t('Channel disabled successfully'))
      void queryClient.invalidateQueries({
        queryKey: ['owned-channels', userId],
      })
    },
  })
  const columns = useMemo<ColumnDef<OwnedChannel>[]>(
    () => [
      { accessorKey: 'name', header: t('Name') },
      {
        id: 'status',
        header: t('Status'),
        cell: ({ row }) => <OwnedChannelStatus status={row.original.status} />,
      },
      {
        id: 'models',
        header: t('Models'),
        cell: ({ row }) => (
          <TruncatedCell className='max-w-56' tabIndex={0}>
            {row.original.models || '—'}
          </TruncatedCell>
        ),
      },
      {
        id: 'actions',
        header: t('Actions'),
        cell: ({ row }) => {
          const channel = row.original
          return (
            <div className='flex min-w-40 flex-wrap items-center gap-1.5'>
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
              {channel.status === CHANNEL_STATUS.ENABLED && (
                <Button
                  size='sm'
                  variant='ghost'
                  onClick={() => setDialog({ type: 'pause', channel })}
                >
                  {t('Pause Channel')}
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

      {dialog?.type === 'create' && (
        <CreateChannelDialog onClose={() => setDialog(null)} />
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
      {dialog?.type === 'pause' && (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open && !pause.isPending) setDialog(null)
          }}
          title={t('Pause Channel')}
          desc={t(
            'Pausing stops new requests to this channel. A platform administrator can enable it again.'
          )}
          confirmText={t('Disable')}
          destructive
          isLoading={pause.isPending}
          handleConfirm={() => pause.mutate(dialog.channel.id)}
        />
      )}
    </>
  )
}
