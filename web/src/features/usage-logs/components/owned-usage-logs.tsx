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
import { skipToken, useQuery } from '@tanstack/react-query'
import { getRouteApi } from '@tanstack/react-router'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { DataTablePage, useDataTable } from '@/components/data-table'
import { SectionPageLayout } from '@/components/layout'
import { Button } from '@/components/ui/button'
import {
  getOwnedChannelConsumption,
  getOwnedChannels,
} from '@/features/owned-channels/api'
import { StatementDialog } from '@/features/owned-channels/components/statement-dialog'
import { SupplierLogs } from '@/features/owned-channels/components/supplier-logs'
import type { ChannelConsumption } from '@/features/owned-channels/types'
import { useTableUrlState } from '@/hooks/use-table-url-state'

import { useOwnedLogColumns } from './columns/owned-logs-columns'
import {
  OwnedLogsFilterBar,
  type ChannelOption,
  type OwnedLogSearch,
} from './owned-logs-filter-bar'

const route = getRouteApi('/_authenticated/usage-logs/$section')
const channelPageSize = 100
const emptyRows: ChannelConsumption[] = []
const emptyChannels: ChannelOption[] = []

async function getChannelOptions(
  signal: AbortSignal
): Promise<ChannelOption[]> {
  const first = await getOwnedChannels(
    { pageIndex: 0, pageSize: channelPageSize },
    '',
    undefined,
    signal
  )
  const channels = new Map(first.items.map((item) => [item.id, item.name]))
  for (
    let pageIndex = 1;
    pageIndex * channelPageSize < first.total;
    pageIndex++
  ) {
    const page = await getOwnedChannels(
      { pageIndex, pageSize: channelPageSize },
      '',
      undefined,
      signal
    )
    if (!page.items.length) break
    for (const item of page.items) channels.set(item.id, item.name)
  }
  return [...channels].map(([id, name]) => ({ id, name }))
}

function seconds(time?: number) {
  return time == null ? undefined : Math.floor(time / 1000)
}

export function OwnedUsageLogs(props: { userId: number }) {
  const { t } = useTranslation()
  const search = route.useSearch()
  const navigate = route.useNavigate()
  const {
    pagination: requestedPagination,
    onPaginationChange,
    ensurePageInRange,
  } = useTableUrlState({ search, navigate, globalFilter: { enabled: false } })
  const pagination = {
    pageIndex: requestedPagination.pageIndex,
    pageSize: Math.min(channelPageSize, requestedPagination.pageSize),
  }
  const [statementChannelId, setStatementChannelId] = useState<number>()
  const channelQuery = useQuery({
    queryKey: ['owned-channels', props.userId, 'usage-options'],
    queryFn: ({ signal }) => getChannelOptions(signal),
  })
  const channels = channelQuery.data ?? emptyChannels
  const selectedChannel =
    search.channel == null || search.channel === ''
      ? channels[0]
      : channels.find(
          (channel) => String(channel.id) === String(search.channel)
        )
  const filters: OwnedLogSearch = {
    startTime: search.startTime,
    endTime: search.endTime,
    model: search.model || undefined,
    upstreamRequestId: search.upstreamRequestId || undefined,
  }
  const consumption = useQuery({
    queryKey: [
      'owned-channel-consumption',
      props.userId,
      selectedChannel?.id,
      pagination,
      filters,
    ],
    queryFn: selectedChannel
      ? ({ signal }) =>
          getOwnedChannelConsumption(
            selectedChannel.id,
            pagination,
            {
              start_timestamp: seconds(filters.startTime),
              end_timestamp: seconds(filters.endTime),
              model_name: filters.model,
              upstream_request_id: filters.upstreamRequestId,
            },
            signal
          )
      : skipToken,
  })
  const columns = useOwnedLogColumns()
  const table = useDataTable({
    columns,
    data: consumption.data?.items ?? emptyRows,
    totalCount: consumption.data?.total ?? 0,
    pagination,
    onPaginationChange,
    ensurePageInRange,
    manualPagination: true,
    manualFiltering: true,
    enableRowSelection: false,
    columnVisibilityStorageKey:
      'usage-logs:common:channel-admin:column-visibility',
  }).table
  const loadError = channelQuery.error ?? consumption.error
  let emptyTitle = t('No Logs Found')
  if (loadError) emptyTitle = t('Failed to load logs')
  else if (channels.length === 0) emptyTitle = t('No channels found')
  else if (!selectedChannel) emptyTitle = t('Channel does not exist')

  return (
    <SectionPageLayout fixedContent>
      <SectionPageLayout.Title>{t('Common Logs')}</SectionPageLayout.Title>
      <SectionPageLayout.Actions>
        <SupplierLogs />
        <Button
          type='button'
          variant='outline'
          disabled={!selectedChannel}
          onClick={() => setStatementChannelId(selectedChannel?.id)}
        >
          {t('Monthly usage statement')}
        </Button>
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
        <div className='flex h-full min-h-0 flex-col gap-4'>
          {consumption.data?.count_capped && (
            <p role='status' className='text-muted-foreground text-sm'>
              {t(
                'Showing the first 10,000 records. Narrow the time range to see more.'
              )}
            </p>
          )}
          <div className='min-h-0 flex-1'>
            <DataTablePage
              table={table}
              columns={columns}
              applyHeaderSize
              compactPagination
              isLoading={channelQuery.isPending || consumption.isLoading}
              isFetching={consumption.isFetching}
              emptyTitle={emptyTitle}
              emptyAction={
                loadError ? (
                  <Button
                    variant='outline'
                    onClick={() => {
                      if (channelQuery.isError) void channelQuery.refetch()
                      else void consumption.refetch()
                    }}
                  >
                    {t('Retry')}
                  </Button>
                ) : undefined
              }
              toolbar={
                <OwnedLogsFilterBar
                  key={JSON.stringify([selectedChannel?.id, filters])}
                  table={table}
                  channels={channels}
                  selectedChannel={selectedChannel}
                  applied={filters}
                  isFetching={consumption.isFetching}
                  onChannelChange={(channel) => {
                    setStatementChannelId(undefined)
                    void navigate({
                      search: {
                        channel: Number(channel),
                        pageSize: search.pageSize,
                      },
                    })
                  }}
                  onApply={(next) => {
                    if (
                      pagination.pageIndex === 0 &&
                      JSON.stringify(next) === JSON.stringify(filters)
                    ) {
                      void consumption.refetch()
                      return
                    }
                    void navigate({
                      search: {
                        ...next,
                        channel: search.channel
                          ? selectedChannel?.id
                          : undefined,
                        pageSize: search.pageSize,
                      },
                    })
                  }}
                />
              }
            />
          </div>
        </div>
        {selectedChannel && statementChannelId === selectedChannel.id && (
          <StatementDialog
            key={selectedChannel.id}
            channel={selectedChannel}
            onClose={() => setStatementChannelId(undefined)}
          />
        )}
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
