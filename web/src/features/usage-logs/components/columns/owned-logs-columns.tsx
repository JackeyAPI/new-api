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
import type { ColumnDef } from '@tanstack/react-table'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { TruncatedCell } from '@/components/data-table'
import type { ChannelConsumption } from '@/features/owned-channels/types'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { OwnedLogDetails } from '../dialogs/owned-log-details-dialog'
import { ModelBadge } from '../model-badge'
import { StreamTpsCell, TimingMetricsCell } from '../timing-metrics-cell'
import { createTimestampColumn } from './column-helpers'

export function useOwnedLogColumns(): ColumnDef<ChannelConsumption>[] {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  return useMemo(() => {
    const tokenColumns = [
      { field: 'prompt_tokens', label: t('Input Tokens') },
      { field: 'completion_tokens', label: t('Output Tokens') },
      { field: 'reasoning_tokens', label: t('Reasoning Tokens') },
      { field: 'cache_read_tokens', label: t('Cache Read Tokens') },
      { field: 'cache_creation_tokens', label: t('Cache Creation Tokens') },
    ] as const
    return [
      createTimestampColumn({
        accessorKey: 'created_at',
        title: t('Time'),
        unit: 'seconds',
      }),
      {
        accessorKey: 'model_name',
        header: t('Model'),
        meta: { label: t('Model'), mobileTitle: true },
        cell: ({ row }) => (
          <ModelBadge modelName={row.original.model_name} wrapText />
        ),
      },
      {
        accessorKey: 'is_stream',
        header: t('Stream'),
        meta: { label: t('Stream') },
        cell: ({ row: { original: log } }) => (
          <StreamTpsCell
            isStream={log.is_stream}
            tokensPerSecond={
              log.use_time > 0 && log.completion_tokens > 0
                ? log.completion_tokens / log.use_time
                : null
            }
          />
        ),
      },
      {
        accessorKey: 'use_time',
        header: t('Timing'),
        meta: { label: t('Timing') },
        cell: ({ row: { original: log } }) => (
          <TimingMetricsCell
            useTimeSec={log.use_time}
            completionTokens={log.completion_tokens}
            frtMs={log.frt ?? undefined}
            isStream={log.is_stream}
          />
        ),
      },
      ...tokenColumns.map<ColumnDef<ChannelConsumption>>(
        ({ field, label }) => ({
          accessorKey: field,
          header: label,
          meta: { label },
          cell: ({ row }) => {
            const value = row.original[field]
            return (
              <span className='font-mono tabular-nums'>
                {value == null ? '—' : formatNumber(value, locale)}
              </span>
            )
          },
        })
      ),
      {
        accessorKey: 'upstream_request_id',
        header: t('Upstream Request ID'),
        meta: { label: t('Upstream Request ID') },
        cell: ({ row }) => {
          const requestId = row.original.upstream_request_id
          if (!requestId) return '—'
          return (
            <div className='flex min-w-0 items-center gap-1'>
              <TruncatedCell className='max-w-56 min-w-0 font-mono text-xs'>
                {requestId}
              </TruncatedCell>
              <CopyButton value={requestId} className='size-6' />
            </div>
          )
        },
      },
      {
        id: 'details',
        header: t('Details'),
        meta: { label: t('Details'), mobileAction: true },
        enableHiding: false,
        cell: ({ row }) => <OwnedLogDetails log={row.original} />,
      },
    ]
  }, [locale, t])
}
