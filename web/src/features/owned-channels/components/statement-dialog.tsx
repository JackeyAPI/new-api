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
import { type InfiniteData, useInfiniteQuery } from '@tanstack/react-query'
import type { ColumnDef, PaginationState } from '@tanstack/react-table'
import { isAxiosError } from 'axios'
import { useEffect, useId, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { downloadCsv, toCsvLine } from '@/features/usage-logs/lib/export'
import { toIntlLocale } from '@/i18n/languages'
import { useAuthStore } from '@/stores/auth-store'

import { getChannelStatement } from '../api'
import type {
  ChannelStatementLine,
  ChannelStatementPage,
  StatementCursor,
} from '../types'
import { ResultsTable } from './results-table'

const counters = [
  ['records', 'Usage records'],
  ['prompt_tokens', 'Input Tokens'],
  ['completion_tokens', 'Output Tokens'],
  ['cache_read_tokens', 'Cache Read Tokens'],
  ['cache_creation_tokens', 'Cache Creation Tokens'],
] as const

function addReportedTokens(a: string | null, b: string | null) {
  return a == null || b == null ? null : String(BigInt(a) + BigInt(b))
}

export function StatementDialog(props: {
  channel: { id: number; name: string }
  platform?: boolean
  onBack?: () => void
  onClose: () => void
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const number = useMemo(() => new Intl.NumberFormat(locale), [locale])
  const userId = useAuthStore((state) => state.auth.user?.id)
  const inputId = useId()
  const currentMonth = new Date().toISOString().slice(0, 7)
  const [month, setMonth] = useState(currentMonth)
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: 20,
  })
  const validMonth =
    /^\d{4}-(0[1-9]|1[0-2])$/.test(month) &&
    month >= '1970-01' &&
    month <= currentMonth
  const query = useInfiniteQuery<
    ChannelStatementPage,
    Error,
    InfiniteData<ChannelStatementPage>,
    readonly unknown[],
    StatementCursor | undefined
  >({
    queryKey: [
      'channel-usage-statement',
      userId,
      !!props.platform,
      props.channel.id,
      month,
    ],
    enabled: validMonth,
    initialPageParam: undefined,
    getNextPageParam: (page) =>
      page.next || page.batch_size
        ? { cursor: page.next, until: page.until, batch_size: page.batch_size }
        : undefined,
    queryFn: ({ signal, pageParam }) =>
      getChannelStatement(
        props.channel.id,
        month,
        !!props.platform,
        signal,
        pageParam
      ),
    retry: (attempt, error) =>
      attempt < 3 && isAxiosError(error) && error.response?.status === 429,
    retryDelay: (_attempt, error) => {
      const seconds = isAxiosError(error)
        ? Number(error.response?.headers['retry-after'])
        : 0
      return Math.min(60, Math.max(1, seconds || 5)) * 1000
    },
    refetchOnWindowFocus: false,
  })
  const { hasNextPage, isFetching, isError, fetchNextPage } = query
  useEffect(() => {
    if (hasNextPage && !isFetching && !isError) void fetchNextPage()
  }, [hasNextPage, isFetching, isError, fetchNextPage])

  // A busy UTC day can span multiple database work units. Publish totals
  // only after the server has finished the entire selected month.
  const complete = query.isSuccess && !query.hasNextPage
  const statement = useMemo(() => {
    if (!complete || !query.data) return null
    const grouped = new Map<string, ChannelStatementLine>()
    for (const page of query.data.pages) {
      for (const line of page.items) {
        const key = line.day + line.model_name
        const sum = grouped.get(key)
        if (!sum) grouped.set(key, { ...line })
        else {
          sum.records = String(BigInt(sum.records) + BigInt(line.records))
          sum.prompt_tokens = String(
            BigInt(sum.prompt_tokens) + BigInt(line.prompt_tokens)
          )
          sum.completion_tokens = String(
            BigInt(sum.completion_tokens) + BigInt(line.completion_tokens)
          )
          sum.cache_read_tokens = addReportedTokens(
            sum.cache_read_tokens,
            line.cache_read_tokens
          )
          sum.cache_creation_tokens = addReportedTokens(
            sum.cache_creation_tokens,
            line.cache_creation_tokens
          )
        }
      }
    }
    return [...grouped.values()]
  }, [complete, query.data])
  const columns = useMemo<ColumnDef<ChannelStatementLine>[]>(
    () => [
      { accessorKey: 'day', header: t('Day') },
      { accessorKey: 'model_name', header: t('Model') },
      ...counters.map(([key, label]) => ({
        id: key,
        header: t(label),
        accessorFn: (line: ChannelStatementLine) => {
          const value = line[key]
          return value == null ? '—' : number.format(BigInt(value))
        },
      })),
    ],
    [number, t]
  )
  const totals = useMemo(
    () =>
      counters.map(([key]) => {
        let total = 0n
        for (const line of statement ?? []) {
          const value = line[key]
          if (value == null) return null
          total += BigInt(value)
        }
        return total
      }),
    [statement]
  )

  function save() {
    if (!statement) return
    const header = [
      'channel_id',
      'day_utc',
      'model_name',
      ...counters.map(([key]) => key),
    ]
    const lines = statement.map((line) =>
      toCsvLine([
        String(props.channel.id),
        line.day,
        line.model_name,
        ...counters.map(([key]) => line[key] ?? ''),
      ])
    )
    downloadCsv(`channel-${props.channel.id}-${month}-UTC.csv`, [
      toCsvLine(header),
      ...lines,
    ])
  }

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
      title={t('Monthly usage statement')}
      description={props.channel.name}
      contentClassName='sm:max-w-4xl'
    >
      <div className='flex flex-wrap items-end gap-3'>
        <Field className='w-auto'>
          <FieldLabel htmlFor={inputId}>{t('Usage month (UTC)')}</FieldLabel>
          <Input
            id={inputId}
            type='month'
            min='1970-01'
            max={currentMonth}
            value={month}
            onChange={(event) => {
              setMonth(event.target.value)
              setPagination((previous) => ({ ...previous, pageIndex: 0 }))
            }}
          />
        </Field>
        <Button
          type='button'
          variant='outline'
          disabled={!statement?.length}
          onClick={save}
        >
          {t('Download CSV')}
        </Button>
        {props.onBack && (
          <Button type='button' variant='ghost' onClick={props.onBack}>
            {t('Usage Logs')}
          </Button>
        )}
      </div>
      <p className='text-muted-foreground text-sm'>
        {t(
          'UTC calendar month, grouped by day and model. Totals cover retained consumption logs. Channel tests, failed attempts and refund entries are excluded. Each recorded consumption entry counts once. An unknown cache total is shown as a dash and exported as an empty cell. Late-arriving logs can change the totals when the statement is regenerated.'
        )}
      </p>
      {statement && (
        <dl className='grid grid-cols-2 gap-3 sm:grid-cols-5'>
          {counters.map(([key, label], i) => (
            <div key={key}>
              <dt className='text-muted-foreground text-xs'>{t(label)}</dt>
              <dd className='font-semibold tabular-nums'>
                {totals[i] == null ? '—' : number.format(totals[i])}
              </dd>
            </div>
          ))}
        </dl>
      )}
      {query.hasNextPage && !query.isError && (
        <p role='status' className='text-muted-foreground text-sm'>
          {t('Preparing statement through {{date}} UTC', {
            date: new Date((query.data?.pages.at(-1)?.next ?? 0) * 1000)
              .toISOString()
              .slice(0, 16)
              .replace('T', ' '),
          })}
        </p>
      )}
      {validMonth && (
        <ResultsTable
          columns={columns}
          enableSorting={props.platform}
          data={
            statement?.slice(
              pagination.pageIndex * pagination.pageSize,
              (pagination.pageIndex + 1) * pagination.pageSize
            ) ?? []
          }
          total={statement?.length ?? 0}
          pagination={pagination}
          onPaginationChange={setPagination}
          loading={!statement && !query.isError}
          failed={query.isError}
          onRetry={() => {
            if (query.isFetchNextPageError) void fetchNextPage()
            else void query.refetch()
          }}
          emptyTitle={t('No data available')}
        />
      )}
    </Dialog>
  )
}
