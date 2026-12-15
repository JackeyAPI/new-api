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
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { type SupplierLog, supplierLogTime } from '../lib/supplier-logs'

export function useLogColumns() {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  return useMemo<ColumnDef<SupplierLog>[]>(() => {
    const text = (value: string | null) => (
      <TruncatedCell className='max-w-56' tabIndex={0}>
        {value || '—'}
      </TruncatedCell>
    )
    const requestId = (value: string | null) =>
      value ? (
        <div className='flex items-center gap-1'>
          {text(value)}
          <CopyButton value={value} size='icon' className='size-6' />
        </div>
      ) : (
        '—'
      )
    return [
      {
        id: 'time',
        header: `${t('Time')} (UTC+8)`,
        accessorFn: (r) => supplierLogTime(r.created_at).replace('T', ' '),
      },
      {
        id: 'channel',
        header: t('Channel ID'),
        accessorFn: (r) => `#${r.channel}`,
      },
      {
        id: 'type',
        header: t('Type'),
        accessorFn: (r) => (r.type === 2 ? t('Consume') : t('Error')),
      },
      {
        id: 'model_name',
        header: t('Model'),
        cell: ({ row }) => text(row.original.model_name),
      },
      {
        id: 'input',
        header: t('Input Tokens'),
        accessorFn: (r) => formatNumber(r.prompt_tokens, locale),
      },
      {
        id: 'output',
        header: t('Output Tokens'),
        accessorFn: (r) => formatNumber(r.completion_tokens, locale),
      },
      {
        id: 'read',
        header: t('Cache Read Tokens'),
        accessorFn: (r) => formatNumber(r.cache_read_tokens, locale),
      },
      {
        id: 'write',
        header: t('Cache Creation Tokens'),
        accessorFn: (r) => formatNumber(r.cache_creation_tokens, locale),
      },
      {
        id: 'reasoning',
        header: t('Reasoning Tokens'),
        accessorFn: (r) => formatNumber(r.reasoning_tokens, locale),
      },
      {
        id: 'stream',
        header: t('Stream'),
        accessorFn: (r) => (r.is_stream ? t('Yes') : t('No')),
      },
      {
        id: 'duration',
        header: `${t('Duration')} (s)`,
        accessorKey: 'use_time',
      },
      {
        id: 'frt',
        header: `${t('First token latency')} (ms)`,
        accessorFn: (r) => formatNumber(r.frt, locale),
      },
      {
        id: 'request',
        header: t('Request ID'),
        cell: ({ row }) => requestId(row.original.request_id),
      },
      {
        id: 'upstream',
        header: t('Upstream Request ID'),
        cell: ({ row }) => requestId(row.original.upstream_request_id),
      },
    ]
  }, [t, locale])
}
